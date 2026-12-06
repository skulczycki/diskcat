package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"

	"github.com/zeebo/xxh3"
)

// hashFile streams path through the named algorithm and returns a hex digest.
// buf (at least 64 KiB) is reused as the copy buffer.
func hashFile(algo, path string, buf []byte) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	switch algo {
	case "xxh3":
		h := xxh3.New()
		if _, err := io.CopyBuffer(h, f, buf); err != nil {
			return "", err
		}
		u := h.Sum128()
		return fmt.Sprintf("%016x%016x", u.Hi, u.Lo), nil
	case "sha256":
		h := sha256.New()
		if _, err := io.CopyBuffer(h, f, buf); err != nil {
			return "", err
		}
		return hex.EncodeToString(h.Sum(nil)), nil
	default:
		return "", fmt.Errorf("unknown hash algorithm %q", algo)
	}
}
