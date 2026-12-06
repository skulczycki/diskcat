package main

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/schollz/progressbar/v3"
)

type importCmd struct {
	Sources []string `arg:"" required:"" predictor:"path" help:"Diskcat database(s) whose files are imported into --db."`
}

// importBatchSize is how many file rows are inserted per transaction.
const importBatchSize = 4096

func (im *importCmd) Run(g *Globals) error {
	targetAbs, err := filepath.Abs(g.DB)
	if err != nil {
		return err
	}
	db, err := openSQLite(g.DB)
	if err != nil {
		return err
	}
	defer db.Close()

	for _, src := range im.Sources {
		if err := importDatabase(db, targetAbs, src); err != nil {
			return fmt.Errorf("%s: %w", src, err)
		}
	}
	return nil
}

// importDatabase copies the scans and files of one source diskcat database
// into the open target. Paths already present in the target win: conflicting
// rows are skipped, and the source's scans are recreated so every imported
// file keeps its hostname, root and scan provenance.
func importDatabase(db *sql.DB, targetAbs, src string) error {
	srcAbs, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	if srcAbs == targetAbs {
		return errors.New("is the target database")
	}
	fi, err := os.Stat(srcAbs)
	if err != nil {
		return err
	}
	if fi.IsDir() {
		return errors.New("is a directory, not a database")
	}

	sdb, err := sql.Open("sqlite", srcAbs)
	if err != nil {
		return err
	}
	defer sdb.Close()
	for _, pragma := range []string{
		"PRAGMA query_only=ON",
		"PRAGMA busy_timeout=10000",
	} {
		if _, err := sdb.Exec(pragma); err != nil {
			return err
		}
	}
	if err := checkDiskcatSchema(sdb); err != nil {
		return err
	}

	tgtLens, err := hashLengths(db)
	if err != nil {
		return err
	}
	srcLens, err := hashLengths(sdb)
	if err != nil {
		return err
	}
	if hashAlgorithmsConflict(tgtLens, srcLens) {
		fmt.Fprintf(os.Stderr,
			"warning: %s: hash algorithms differ (target hashes are %d chars, source %d); identical files hashed with different algorithms will not be reported as duplicates\n",
			src, tgtLens[0], srcLens[0])
	}

	var beforeFiles, beforeBytes int64
	if err := db.QueryRow(
		"SELECT COUNT(*), COALESCE(SUM(size), 0) FROM files",
	).Scan(&beforeFiles, &beforeBytes); err != nil {
		return err
	}

	var total int64
	if err := sdb.QueryRow("SELECT COUNT(*) FROM files").Scan(&total); err != nil {
		return err
	}
	var bar *progressbar.ProgressBar
	if isTerminal(os.Stdout) && total > 0 {
		bar = progressbar.NewOptions64(total,
			progressbar.OptionSetDescription("importing"),
			progressbar.OptionSetWidth(30),
			progressbar.OptionSetPredictTime(true),
			progressbar.OptionThrottle(300*time.Millisecond),
		)
	}

	scanIDs, err := copyScans(db, sdb)
	if err != nil {
		return err
	}

	processed, err := copyFiles(db, sdb, scanIDs, bar)
	if err != nil {
		return err
	}
	if bar != nil {
		_ = bar.Finish()
	}

	var afterFiles, afterBytes int64
	if err := db.QueryRow(
		"SELECT COUNT(*), COALESCE(SUM(size), 0) FROM files",
	).Scan(&afterFiles, &afterBytes); err != nil {
		return err
	}
	imported := afterFiles - beforeFiles
	skipped := processed - imported

	fmt.Printf("imported %d %s (%s) from %s",
		imported, plural(imported, "file", "files"),
		humanBytes(afterBytes-beforeBytes), src)
	if skipped > 0 {
		fmt.Printf(", %d %s already present", skipped, plural(skipped, "path", "paths"))
	}
	fmt.Println()
	return nil
}

// checkDiskcatSchema verifies that db looks like a diskcat database: both
// tables exist and carry the columns the import needs.
func checkDiskcatSchema(db *sql.DB) error {
	var tables int
	if err := db.QueryRow(
		"SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('files', 'scans')",
	).Scan(&tables); err != nil {
		return fmt.Errorf("not a readable database: %w", err)
	}
	if tables < 2 {
		return errors.New("not a diskcat database (missing files or scans table)")
	}
	rows, err := db.Query("SELECT scan_id, hostname, path, size, mode, uid, gid, uname, gname, mtime, mtime_ns, btime, hash FROM files LIMIT 0")
	if err != nil {
		return fmt.Errorf("not a diskcat database (files table): %w", err)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	rows, err = db.Query("SELECT id, hostname, root, started_at, finished_at FROM scans LIMIT 0")
	if err != nil {
		return fmt.Errorf("not a diskcat database (scans table): %w", err)
	}
	return rows.Close()
}

// copyScans recreates the source's scan rows in the target and returns a map
// from source scan id to target scan id.
func copyScans(db *sql.DB, sdb *sql.DB) (map[int64]int64, error) {
	rows, err := sdb.Query("SELECT id, hostname, root, started_at, finished_at FROM scans")
	if err != nil {
		return nil, err
	}
	type srcScan struct {
		id                      int64
		hostname, root, started string
		finished                sql.NullString
	}
	var scans []srcScan
	for rows.Next() {
		var s srcScan
		if err := rows.Scan(&s.id, &s.hostname, &s.root, &s.started, &s.finished); err != nil {
			_ = rows.Close()
			return nil, err
		}
		scans = append(scans, s)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	ids := make(map[int64]int64, len(scans))
	for _, s := range scans {
		var finished any
		if s.finished.Valid {
			finished = s.finished.String
		}
		res, err := tx.Exec(
			"INSERT INTO scans (hostname, root, started_at, finished_at) VALUES (?, ?, ?, ?)",
			s.hostname, s.root, s.started, finished,
		)
		if err != nil {
			return nil, err
		}
		newID, err := res.LastInsertId()
		if err != nil {
			return nil, err
		}
		ids[s.id] = newID
	}
	committed = true
	return ids, tx.Commit()
}

// copyFiles streams the source's file rows into the target, remapping scan
// ids. Rows whose path already exists in the target are skipped. Commits
// happen every importBatchSize rows so the write-ahead log stays bounded.
// It returns the number of source rows processed.
func copyFiles(db *sql.DB, sdb *sql.DB, scanIDs map[int64]int64, bar *progressbar.ProgressBar) (int64, error) {
	const selectSQL = `SELECT scan_id, hostname, path, size, mode, uid, gid, uname, gname, mtime, mtime_ns, btime, hash FROM files`
	const insertSQL = `INSERT INTO files (scan_id, hostname, path, size, mode, uid, gid, uname, gname, mtime, mtime_ns, btime, hash)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(path) DO NOTHING`

	rows, err := sdb.Query(selectSQL)
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	var (
		tx   *sql.Tx
		stmt *sql.Stmt
	)
	commit := func() error {
		if tx == nil {
			return nil
		}
		_ = stmt.Close()
		err := tx.Commit()
		tx, stmt = nil, nil
		return err
	}
	defer func() {
		if tx != nil {
			_ = stmt.Close()
			_ = tx.Rollback()
		}
	}()

	var processed int64
	for rows.Next() {
		if tx == nil {
			if tx, err = db.Begin(); err != nil {
				return processed, err
			}
			if stmt, err = tx.Prepare(insertSQL); err != nil {
				_ = tx.Rollback()
				tx = nil
				return processed, err
			}
		}
		var (
			scanID         int64
			hostname, path string
			size           int64
			mode, uid, gid uint32
			uname, gname   string
			mtime          string
			mtimeNS        int64
			btime, hash    sql.NullString
		)
		if err := rows.Scan(&scanID, &hostname, &path, &size, &mode, &uid, &gid,
			&uname, &gname, &mtime, &mtimeNS, &btime, &hash); err != nil {
			return processed, err
		}
		newScanID, ok := scanIDs[scanID]
		if !ok {
			return processed, fmt.Errorf("file %q references scan %d, which the source database does not have", path, scanID)
		}
		var btimeArg, hashArg any
		if btime.Valid {
			btimeArg = btime.String
		}
		if hash.Valid {
			hashArg = hash.String
		}
		if _, err := stmt.Exec(newScanID, hostname, path, size, mode, uid, gid,
			uname, gname, mtime, mtimeNS, btimeArg, hashArg); err != nil {
			return processed, fmt.Errorf("import %s: %w", path, err)
		}
		processed++
		if bar != nil {
			_ = bar.Add64(1)
		}
		if processed%importBatchSize == 0 {
			if err := commit(); err != nil {
				return processed, err
			}
		}
	}
	if err := rows.Err(); err != nil {
		return processed, err
	}
	return processed, commit()
}

// hashLengths returns the distinct hash lengths stored in the database.
func hashLengths(db *sql.DB) ([]int, error) {
	rows, err := db.Query("SELECT DISTINCT length(hash) FROM files WHERE hash IS NOT NULL")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var lens []int
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		lens = append(lens, n)
	}
	return lens, rows.Err()
}

// hashAlgorithmsConflict reports whether two databases store hashes of
// disjoint lengths, i.e. were hashed with different algorithms.
func hashAlgorithmsConflict(a, b []int) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return false
			}
		}
	}
	return true
}
