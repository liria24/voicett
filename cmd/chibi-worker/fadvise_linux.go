//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func evictFilePageCache(path string) {
	p := strings.TrimSpace(path)
	if p == "" {
		return
	}
	f, err := os.Open(p)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 {
		return
	}
	_ = unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_DONTNEED)
}

func evictChibiPageCache(ttsPath, yomiPath, wordsPath string) {
	for _, p := range []string{ttsPath, yomiPath, wordsPath} {
		if p != "" {
			evictFilePageCache(filepath.Clean(p))
		}
	}
}
