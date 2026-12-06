package main

import (
	"database/sql"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

const schemaSQL = `
CREATE TABLE IF NOT EXISTS scans (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	hostname    TEXT NOT NULL,
	root        TEXT NOT NULL,
	started_at  TEXT NOT NULL,
	finished_at TEXT
);
CREATE TABLE IF NOT EXISTS files (
	id       INTEGER PRIMARY KEY AUTOINCREMENT,
	scan_id  INTEGER NOT NULL REFERENCES scans(id) ON DELETE CASCADE,
	hostname TEXT NOT NULL,
	path     TEXT NOT NULL UNIQUE,
	size     INTEGER NOT NULL,
	mode     INTEGER NOT NULL,
	uid      INTEGER NOT NULL,
	gid      INTEGER NOT NULL,
	uname    TEXT NOT NULL DEFAULT '',
	gname    TEXT NOT NULL DEFAULT '',
	mtime    TEXT NOT NULL,
	mtime_ns INTEGER NOT NULL,
	btime    TEXT,
	hash     TEXT
);
CREATE INDEX IF NOT EXISTS idx_files_hash ON files(hash);
CREATE INDEX IF NOT EXISTS idx_files_scan ON files(scan_id);
`

// upsertSQL inserts or refreshes a catalogued file. A previously stored hash
// is kept only while size and mtime are unchanged; any other modification
// clears it so the file is re-hashed. btime is preserved when the new value
// is unknown.
const upsertSQL = `
INSERT INTO files (scan_id, hostname, path, size, mode, uid, gid, uname, gname, mtime, mtime_ns, btime, hash)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)
ON CONFLICT(path) DO UPDATE SET
	scan_id  = excluded.scan_id,
	hostname = excluded.hostname,
	size     = excluded.size,
	mode     = excluded.mode,
	uid      = excluded.uid,
	gid      = excluded.gid,
	uname    = excluded.uname,
	gname    = excluded.gname,
	mtime    = excluded.mtime,
	mtime_ns = excluded.mtime_ns,
	btime    = COALESCE(excluded.btime, files.btime),
	hash     = CASE WHEN files.size = excluded.size AND files.mtime_ns = excluded.mtime_ns
	               THEN files.hash
	               ELSE NULL END`

// fileRecord is one catalogued file.
type fileRecord struct {
	scanID   int64
	hostname string
	path     string
	size     int64
	mode     uint32
	uid      uint32
	gid      uint32
	uname    string
	gname    string
	mtime    time.Time
	mtimeNS  int64
	btime    time.Time
}

// openSQLite opens (and initializes) a database connection. Two separate
// handles are used during a scan: one writer and one reader. WAL mode lets
// them coexist without blocking each other.
func openSQLite(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	// SQLite serializes writes anyway; one connection keeps the WAL small.
	db.SetMaxOpenConns(1)
	for _, pragma := range []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA synchronous=NORMAL",
		"PRAGMA busy_timeout=10000",
		"PRAGMA foreign_keys=ON",
	} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("%s: %w", pragma, err)
		}
	}
	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func startScan(db *sql.DB, hostname, root string, started time.Time) (int64, error) {
	res, err := db.Exec(
		"INSERT INTO scans (hostname, root, started_at) VALUES (?, ?, ?)",
		hostname, root, started.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func finishScan(db *sql.DB, scanID int64, finished time.Time) {
	_, _ = db.Exec(
		"UPDATE scans SET finished_at = ? WHERE id = ?",
		finished.UTC().Format(time.RFC3339Nano), scanID,
	)
}
