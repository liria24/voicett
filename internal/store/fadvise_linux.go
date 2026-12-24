//go:build linux

package store

import (
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// evictFilePageCache advises Linux to drop clean page-cache pages for path.
// When syncFirst is true, fdatasync flushes dirty WAL/DB pages first because
// POSIX_FADV_DONTNEED ignores dirty pages and sync_file_range is a no-op on OverlayFS.
func evictFilePageCache(path string, syncFirst bool) {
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
	if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
		return
	}
	fd := int(f.Fd())
	if syncFirst {
		_ = unix.Fdatasync(fd)
	}
	_ = unix.Fadvise(fd, 0, 0, unix.FADV_DONTNEED)
}
