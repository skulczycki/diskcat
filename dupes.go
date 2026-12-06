package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
)

type dupesCmd struct {
	MinSize  int64 `default:"1" help:"Only consider files at least this many bytes."`
	MinCount int   `default:"2" help:"Only report groups with at least this many copies."`
	Limit    int   `default:"20" help:"Maximum number of duplicate groups to show."`
	JSON     bool  `help:"Print JSON instead of a table."`
}

type dupeGroup struct {
	Hash  string   `json:"hash"`
	Size  int64    `json:"size"`
	Paths []string `json:"paths"`
}

func (d *dupesCmd) Run(g *Globals) error {
	db, err := openSQLite(g.DB)
	if err != nil {
		return err
	}
	defer db.Close()

	// Groups are ordered by recoverable space: size * (copies - 1).
	rows, err := db.Query(`
		SELECT hash, size
		FROM files
		WHERE hash IS NOT NULL AND size >= ?
		GROUP BY hash, size
		HAVING COUNT(*) >= ?
		ORDER BY size * (COUNT(*) - 1) DESC, size DESC
		LIMIT ?`, d.MinSize, d.MinCount, d.Limit)
	if err != nil {
		return err
	}
	defer rows.Close()

	// Collect the group keys first: fetching paths below runs fresh queries,
	// which would block forever on the single-connection pool while these
	// rows are still open.
	type groupKey struct {
		hash string
		size int64
	}
	var keys []groupKey
	for rows.Next() {
		var k groupKey
		if err := rows.Scan(&k.hash, &k.size); err != nil {
			return err
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()

	groups := []dupeGroup{}
	for _, k := range keys {
		paths, err := groupPaths(db, k.hash, k.size)
		if err != nil {
			return err
		}
		groups = append(groups, dupeGroup{Hash: k.hash, Size: k.size, Paths: paths})
	}

	if d.JSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(groups)
	}

	total := 0
	for _, gr := range groups {
		total += len(gr.Paths)
		fmt.Printf("%s  %d copies × %s\n", gr.Hash, len(gr.Paths), humanBytes(gr.Size))
		for _, p := range gr.Paths {
			fmt.Printf("  %s\n", p)
		}
	}
	if len(groups) == 0 {
		fmt.Println("no duplicates found")
	} else {
		fmt.Printf("\n%d group(s), %d file(s)\n", len(groups), total)
	}
	return nil
}

func groupPaths(db *sql.DB, hash string, size int64) ([]string, error) {
	rows, err := db.Query(
		"SELECT path FROM files WHERE hash = ? AND size = ? ORDER BY path", hash, size)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var paths []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		paths = append(paths, p)
	}
	return paths, rows.Err()
}
