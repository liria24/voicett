//go:build linux

package main

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func evictFilePageCache(path string) {
	if path == "" {
		return
	}
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	_ = unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_DONTNEED)
}

func evictChibiPageCache(ttsPath, yomiPath, wordsPath string) {
	for _, p := range []string{ttsPath, yomiPath, wordsPath} {
		if p != "" {
			evictFilePageCache(filepath.Clean(p))
		}
	}
}
