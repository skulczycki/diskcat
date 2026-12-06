package main

import (
	"database/sql"
	"fmt"
	"os"
)

type statsCmd struct{}

func (s *statsCmd) Run(g *Globals) error {
	db, err := openSQLite(g.DB)
	if err != nil {
		return err
	}
	defer db.Close()

	var scans int
	if err := db.QueryRow("SELECT COUNT(*) FROM scans").Scan(&scans); err != nil {
		return err
	}

	var files, bytes, pending int64
	err = db.QueryRow(
		"SELECT COUNT(*), COALESCE(SUM(size), 0), COALESCE(SUM(hash IS NULL), 0) FROM files",
	).Scan(&files, &bytes, &pending)
	if err != nil {
		return err
	}

	var dupGroups, dupFiles, wasted int64
	err = db.QueryRow(`
		SELECT COUNT(*), COALESCE(SUM(n), 0), COALESCE(SUM(size * (n - 1)), 0)
		FROM (SELECT size, COUNT(*) AS n
		      FROM files
		      WHERE hash IS NOT NULL
		      GROUP BY hash, size
		      HAVING COUNT(*) > 1)`).Scan(&dupGroups, &dupFiles, &wasted)
	if err != nil {
		return err
	}

	fmt.Printf("database:   %s", g.DB)
	if fi, err := os.Stat(g.DB); err == nil {
		fmt.Printf(" (%s)", humanBytes(fi.Size()))
	}
	fmt.Println()

	var lastID int64
	var lastHost, lastRoot, lastStarted string
	var lastFinished sql.NullString
	if err := db.QueryRow(
		"SELECT id, hostname, root, started_at, finished_at FROM scans ORDER BY id DESC LIMIT 1",
	).Scan(&lastID, &lastHost, &lastRoot, &lastStarted, &lastFinished); err == nil {
		finished := "still running"
		if lastFinished.Valid {
			finished = prettyTime(lastFinished.String)
		}
		fmt.Printf("scans:      %d (latest #%d on %s, root %s, started %s, finished %s)\n",
			scans, lastID, lastHost, lastRoot, prettyTime(lastStarted), finished)
	} else {
		fmt.Printf("scans:      %d\n", scans)
	}

	fmt.Printf("files:      %d (%s)\n", files, humanBytes(bytes))
	fmt.Printf("hashed:     %d, pending: %d\n", files-pending, pending)
	fmt.Printf("duplicates: %d group(s), %d file(s), %s recoverable\n",
		dupGroups, dupFiles, humanBytes(wasted))

	if files > 0 {
		rows, err := db.Query(
			"SELECT hostname, COUNT(*), COALESCE(SUM(size), 0) FROM files GROUP BY hostname ORDER BY COUNT(*) DESC")
		if err != nil {
			return err
		}
		defer rows.Close()
		fmt.Println("hosts:")
		for rows.Next() {
			var host string
			var n, b int64
			if err := rows.Scan(&host, &n, &b); err != nil {
				return err
			}
			fmt.Printf("  %-24s %10d files %10s\n", host, n, humanBytes(b))
		}
		return rows.Err()
	}
	return nil
}
