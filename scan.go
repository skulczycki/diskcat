package main

import (
	"database/sql"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/schollz/progressbar/v3"
)

type scanCmd struct {
	Paths   []string `arg:"" required:"" predictor:"path" help:"Files or directories to scan."`
	Workers int      `help:"Parallel hashing workers (default: GOMAXPROCS)."`
	Hash    string   `enum:"xxh3,sha256" default:"xxh3" help:"Hash algorithm for file contents."`
	Exclude []string `short:"x" help:"Skip files or dirs whose name or full path matches this glob; repeatable."`
	Quiet   bool     `short:"q" help:"Suppress progress output."`
}

func (s *scanCmd) Run(g *Globals) error {
	roots, err := absPaths(s.Paths)
	if err != nil {
		return err
	}

	wdb, err := openSQLite(g.DB)
	if err != nil {
		return err
	}
	defer wdb.Close()
	rdb, err := openSQLite(g.DB)
	if err != nil {
		return err
	}
	defer rdb.Close()

	hostname, err := os.Hostname()
	if err != nil {
		hostname = "unknown"
	}

	scanID, err := startScan(wdb, hostname, strings.Join(roots, ","), time.Now())
	if err != nil {
		return err
	}

	dbPath, _ := filepath.Abs(g.DB)
	// Phase 1: walk and catalogue metadata (hash stays NULL).
	w := &walker{
		db:       wdb,
		scanID:   scanID,
		hostname: hostname,
		dbPath:   dbPath,
		excludes: s.Exclude,
		prog:     newLineProgress(!s.Quiet),
	}
	nfiles, nbytes, walkErr := w.walk(roots)
	w.prog.finishWalk(nfiles, nbytes)
	if walkErr != nil {
		finishScan(wdb, scanID, time.Now())
		return walkErr
	}

	// Drop catalogued rows under the scanned roots that no longer exist.
	for _, root := range roots {
		if _, err := wdb.Exec(
			"DELETE FROM files WHERE scan_id <> ? AND substr(path, 1, ?) = ?",
			scanID, len(root)+1, root+string(filepath.Separator),
		); err != nil {
			fmt.Fprintf(os.Stderr, "warning: prune under %s: %v\n", root, err)
		}
	}

	// Phase 2: hash everything without a hash yet.
	workers := s.Workers
	if workers <= 0 {
		workers = runtime.GOMAXPROCS(0)
	}
	hashErr := hashPending(rdb, wdb, s.Hash, workers, !s.Quiet)

	finishScan(wdb, scanID, time.Now())
	return hashErr
}

// upsertBatchSize is how many rows accumulate before a write transaction commits.
const upsertBatchSize = 4096

type walker struct {
	db       *sql.DB
	scanID   int64
	hostname string
	dbPath   string
	excludes []string
	prog     *lineProgress

	tx    *sql.Tx
	stmt  *sql.Stmt
	batch int
}

func (w *walker) walk(roots []string) (nfiles, nbytes int64, err error) {
	for _, root := range roots {
		werr := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if p == root {
					return err
				}
				fmt.Fprintf(os.Stderr, "warning: %v\n", err)
				return nil
			}
			if p == w.dbPath || strings.HasPrefix(p, w.dbPath+"-") {
				return nil
			}
			if w.excluded(p) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				fmt.Fprintf(os.Stderr, "warning: %s: %v\n", p, err)
				return nil
			}
			rec := fileRecord{
				scanID:   w.scanID,
				hostname: w.hostname,
				path:     p,
				size:     fi.Size(),
				mode:     uint32(fi.Mode()),
				mtime:    fi.ModTime(),
			}
			rec.mtimeNS = rec.mtime.UnixNano()
			rec.uid, rec.gid = fileIDs(fi)
			rec.btime = birthTime(p)
			rec.uname = userName(rec.uid)
			rec.gname = groupName(rec.gid)
			if err := w.insert(&rec); err != nil {
				return err
			}
			nfiles++
			nbytes += rec.size
			w.prog.update(p, rec.size)
			return nil
		})
		if werr != nil {
			return nfiles, nbytes, werr
		}
	}
	return nfiles, nbytes, w.commit()
}

// excluded reports whether path or its base name matches any --exclude glob.
func (w *walker) excluded(p string) bool {
	base := filepath.Base(p)
	for _, pat := range w.excludes {
		if m, err := filepath.Match(pat, p); err == nil && m {
			return true
		}
		if m, err := filepath.Match(pat, base); err == nil && m {
			return true
		}
	}
	return false
}

func (w *walker) insert(r *fileRecord) error {
	if w.tx == nil {
		tx, err := w.db.Begin()
		if err != nil {
			return err
		}
		stmt, err := tx.Prepare(upsertSQL)
		if err != nil {
			_ = tx.Rollback()
			return err
		}
		w.tx, w.stmt, w.batch = tx, stmt, 0
	}
	var btime any
	if !r.btime.IsZero() {
		btime = r.btime.UTC().Format(time.RFC3339Nano)
	}
	_, err := w.stmt.Exec(
		r.scanID, r.hostname, r.path, r.size, r.mode, r.uid, r.gid,
		r.uname, r.gname,
		r.mtime.UTC().Format(time.RFC3339Nano), r.mtimeNS, btime,
	)
	if err != nil {
		return fmt.Errorf("catalogue %s: %w", r.path, err)
	}
	w.batch++
	if w.batch >= upsertBatchSize {
		return w.commit()
	}
	return nil
}

func (w *walker) commit() error {
	if w.tx == nil {
		return nil
	}
	_ = w.stmt.Close()
	err := w.tx.Commit()
	w.tx, w.stmt = nil, nil
	return err
}

// lineProgress is the phase-1 single-line status display. It renders only on
// a terminal and at most every 150 ms; counters are always kept.
type lineProgress struct {
	enabled bool
	tty     bool
	mu      sync.Mutex
	files   int64
	bytes   int64
	start   time.Time
	last    time.Time
}

func newLineProgress(enabled bool) *lineProgress {
	return &lineProgress{enabled: enabled, tty: isTerminal(os.Stdout), start: time.Now()}
}

func (p *lineProgress) update(path string, size int64) {
	if !p.enabled {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.files++
	p.bytes += size
	if !p.tty {
		return
	}
	now := time.Now()
	if !p.last.IsZero() && now.Sub(p.last) < 150*time.Millisecond {
		return
	}
	p.last = now
	name := path
	const maxName = 48
	if len(name) > maxName {
		name = "…" + name[len(name)-maxName+1:]
	}
	elapsed := now.Sub(p.start).Seconds()
	rate := 0.0
	if elapsed > 0 {
		rate = float64(p.bytes) / elapsed / (1 << 20)
	}
	fmt.Fprintf(os.Stdout, "\r\033[Kscanning: %d files, %s, %.1f MiB/s  %s",
		p.files, humanBytes(p.bytes), rate, name)
}

func (p *lineProgress) finishWalk(nfiles, nbytes int64) {
	if !p.enabled {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tty {
		fmt.Print("\r\033[K")
	}
	elapsed := time.Since(p.start).Seconds()
	rate := 0.0
	if elapsed > 0 {
		rate = float64(nbytes) / elapsed / (1 << 20)
	}
	fmt.Printf("walked %d %s (%s) in %.1fs, %.1f MiB/s\n",
		nfiles, plural(nfiles, "file", "files"), humanBytes(nbytes), elapsed, rate)
}

type hashJob struct {
	id   int64
	path string
	size int64
}

type hashResult struct {
	id   int64
	hash string
}

// hashPending streams every file with hash IS NULL into a worker pool and
// stores the digests. Files that cannot be read are warned about and left
// unhashed so the next scan retries them.
func hashPending(rdb, wdb *sql.DB, algo string, workers int, verbose bool) error {
	var pending, totalBytes int64
	err := rdb.QueryRow(
		"SELECT COUNT(*), COALESCE(SUM(size), 0) FROM files WHERE hash IS NULL",
	).Scan(&pending, &totalBytes)
	if err != nil {
		return err
	}
	if pending == 0 {
		if verbose {
			fmt.Println("all catalogued files are already hashed")
		}
		return nil
	}

	jobs := make(chan hashJob, workers*2)
	results := make(chan hashResult, workers*2)

	var bar *progressbar.ProgressBar
	if verbose && isTerminal(os.Stdout) && totalBytes > 0 {
		bar = progressbar.NewOptions64(totalBytes,
			progressbar.OptionSetDescription("hashing"),
			progressbar.OptionShowBytes(true),
			progressbar.OptionSetWidth(30),
			progressbar.OptionSetPredictTime(true),
			progressbar.OptionThrottle(300*time.Millisecond),
		)
	}
	rater := &rateBar{bar: bar}

	writerDone := make(chan error, 1)
	go func() { writerDone <- updateHashes(wdb, results) }()

	var (
		wg          sync.WaitGroup
		hashedFiles atomic.Int64
		hashedBytes atomic.Int64
		start       = time.Now()
	)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 1<<20)
			for j := range jobs {
				h, err := hashFile(algo, j.path, buf)
				if err != nil {
					fmt.Fprintf(os.Stderr, "warning: %s: %v\n", j.path, err)
					continue
				}
				results <- hashResult{id: j.id, hash: h}
				hashedFiles.Add(1)
				hashedBytes.Add(j.size)
				if bar != nil {
					_ = bar.Add64(j.size)
					rater.add(j.size)
				}
			}
		}()
	}

	rows, err := rdb.Query(
		"SELECT id, path, size FROM files WHERE hash IS NULL ORDER BY size DESC",
	)
	if err != nil {
		close(jobs)
		wg.Wait()
		close(results)
		<-writerDone
		return err
	}
	for rows.Next() {
		var j hashJob
		if err := rows.Scan(&j.id, &j.path, &j.size); err != nil {
			fmt.Fprintf(os.Stderr, "warning: %v\n", err)
			continue
		}
		jobs <- j
	}
	rowsErr := rows.Err()
	_ = rows.Close()
	close(jobs)
	wg.Wait()
	close(results)
	if writeErr := <-writerDone; writeErr != nil {
		fmt.Fprintf(os.Stderr, "warning: storing hashes: %v\n", writeErr)
	}
	if bar != nil {
		_ = bar.Finish()
	}

	if verbose {
		elapsed := time.Since(start).Seconds()
		rate := 0.0
		if elapsed > 0 {
			rate = float64(hashedBytes.Load()) / elapsed / (1 << 20)
		}
		fmt.Printf("hashed %d %s (%s) in %.1fs, %.1f MiB/s\n",
			hashedFiles.Load(), plural(hashedFiles.Load(), "file", "files"), humanBytes(hashedBytes.Load()), elapsed, rate)
	}
	return rowsErr
}

// rateBar periodically rewrites the progress bar description with the recent
// throughput in MiB/s.
type rateBar struct {
	mu    sync.Mutex
	bar   *progressbar.ProgressBar
	bytes int64
	last  time.Time
}

func (r *rateBar) add(n int64) {
	if r.bar == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bytes += n
	now := time.Now()
	if r.last.IsZero() {
		r.last = now
		return
	}
	if d := now.Sub(r.last); d >= 500*time.Millisecond {
		r.bar.Describe(fmt.Sprintf("hashing %6.1f MiB/s", float64(r.bytes)/d.Seconds()/(1<<20)))
		r.bytes = 0
		r.last = now
	}
}

// updateHashes consumes hash results and stores them in batched transactions.
// On any failure it drains the channel so workers cannot block forever.
func updateHashes(db *sql.DB, results <-chan hashResult) error {
	const updateSQL = "UPDATE files SET hash = ? WHERE id = ?"

	fail := func(err error) error {
		for range results {
		}
		return err
	}

	tx, err := db.Begin()
	if err != nil {
		return fail(err)
	}
	stmt, err := tx.Prepare(updateSQL)
	if err != nil {
		_ = tx.Rollback()
		return fail(err)
	}

	n := 0
	reopen := func() error {
		_ = stmt.Close()
		if err := tx.Commit(); err != nil {
			return err
		}
		if tx, err = db.Begin(); err != nil {
			return err
		}
		if stmt, err = tx.Prepare(updateSQL); err != nil {
			_ = tx.Rollback()
			return err
		}
		n = 0
		return nil
	}

	for r := range results {
		if _, err := stmt.Exec(r.hash, r.id); err != nil {
			_ = stmt.Close()
			_ = tx.Rollback()
			return fail(err)
		}
		n++
		if n >= 512 {
			if err := reopen(); err != nil {
				return fail(err)
			}
		}
	}
	_ = stmt.Close()
	return tx.Commit()
}
