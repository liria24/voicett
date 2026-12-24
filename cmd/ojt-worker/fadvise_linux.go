//go:build linux

package main

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

var openJTalkDictFiles = []string{"sys.dic", "matrix.bin", "char.bin", "unk.dic"}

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

func evictOJTPageCache(dicDir string, voicePaths []string) {
	for _, vp := range voicePaths {
		evictFilePageCache(vp)
	}
	if dicDir != "" {
		for _, name := range openJTalkDictFiles {
			evictFilePageCache(filepath.Join(dicDir, name))
		}
	}
}
