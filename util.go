package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// humanBytes renders a byte count with binary units.
func humanBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}

// isTerminal reports whether f is a character device (i.e. a tty).
func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

// absPaths resolves every path to an absolute, cleaned form so catalogued
// paths are stable regardless of the caller's working directory.
func absPaths(paths []string) ([]string, error) {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, err
		}
		out = append(out, abs)
	}
	return out, nil
}

// prettyTime re-renders a stored RFC3339Nano timestamp for display.
func prettyTime(s string) string {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.Format("2006-01-02 15:04:05")
	}
	return s
}

// plural picks the singular or plural noun form for a count.
func plural(n int64, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
