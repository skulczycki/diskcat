//go:build !linux

package main

import (
	"io/fs"
	"time"
)

// fileIDs extracts uid/gid from FileInfo. Not supported off Linux.
func fileIDs(_ fs.FileInfo) (uid, gid uint32) {
	return 0, 0
}

// birthTime returns the file creation time. Not supported off Linux.
func birthTime(_ string) time.Time {
	return time.Time{}
}
