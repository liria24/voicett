//go:build linux

package pagecache

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func isSkippableBaseName(base string) bool {
	return strings.HasPrefix(base, ".") || strings.HasSuffix(base, ".part") || strings.HasSuffix(base, ".tmp")
}

var evictFD = func(fd int, syncFirst bool) {
	if syncFirst {
		_ = unix.Fdatasync(fd)
	}
	_ = unix.Fadvise(fd, 0, 0, unix.FADV_DONTNEED)
}

// EvictFile advises Linux to drop clean page-cache pages for path.
// Non-regular, empty, hidden, and temporary (.part/.tmp) files are ignored.
// When syncFirst is true (for writable files such as SQLite DB/WAL or lazy-downloaded VVMs),
// fdatasync is called first because POSIX_FADV_DONTNEED ignores dirty pages and
// sync_file_range is a no-op on Linux 6.x OverlayFS.
func EvictFile(path string, syncFirst bool) {
	p := strings.TrimSpace(path)
	if p == "" {
		return
	}
	if isSkippableBaseName(filepath.Base(p)) {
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
	evictFD(int(f.Fd()), syncFirst)
}

// EvictFiles cleans and evicts clean page-cache pages for each non-empty path in paths.
func EvictFiles(paths []string, syncFirst bool) {
	for _, p := range paths {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		EvictFile(filepath.Clean(trimmed), syncFirst)
	}
}

// EvictDir walks dir recursively and evicts page cache for regular non-hidden files
// whose extension matches exts (case-insensitive; empty exts matches all files).
func EvictDir(dir string, exts []string, syncFirst bool) {
	root := strings.TrimSpace(dir)
	if root == "" {
		return
	}
	var lowerExts []string
	if len(exts) > 0 {
		lowerExts = make([]string, len(exts))
		for i, ext := range exts {
			lowerExts[i] = strings.ToLower(ext)
		}
	}
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		name := d.Name()
		if isSkippableBaseName(name) {
			return nil
		}
		if len(lowerExts) > 0 {
			matched := false
			ext := strings.ToLower(filepath.Ext(name))
			for _, want := range lowerExts {
				if ext == want {
					matched = true
					break
				}
			}
			if !matched {
				return nil
			}
		}
		EvictFile(p, syncFirst)
		return nil
	})
}

// EvictGlob expands glob patterns (e.g. /usr/local/lib/libvoicevox_onnxruntime.so*)
// and evicts clean page cache for all matching regular files.
func EvictGlob(patterns ...string) {
	for _, pat := range patterns {
		matches, err := filepath.Glob(pat)
		if err != nil {
			continue
		}
		for _, m := range matches {
			EvictFile(m, false)
		}
	}
}
