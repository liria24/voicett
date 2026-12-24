//go:build linux

package speech

import (
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

var (
	naistJdicEvictMu   sync.Mutex
	openJTalkDictFiles = []string{"sys.dic", "matrix.bin", "char.bin", "unk.dic"}
)

// EvictFilePageCache advises Linux to drop clean page-cache pages for path.
// When syncFirst is true (for writable cache files such as lazy-downloaded VVMs),
// fdatasync is called first because POSIX_FADV_DONTNEED silently ignores dirty pages
// and sync_file_range is a no-op on Linux 6.x OverlayFS.
func EvictFilePageCache(path string, syncFirst bool) {
	p := strings.TrimSpace(path)
	if p == "" {
		return
	}
	base := filepath.Base(p)
	if strings.HasPrefix(base, ".") || strings.HasSuffix(base, ".part") || strings.HasSuffix(base, ".tmp") {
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

// EvictDirPageCache walks dir (recursively) and evicts page cache for regular non-hidden
// files whose extension matches exts (case-insensitive; empty exts matches all files).
func EvictDirPageCache(dir string, exts []string, syncFirst bool) {
	root := strings.TrimSpace(dir)
	if root == "" {
		return
	}
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".part") || strings.HasSuffix(name, ".tmp") {
			return nil
		}
		if len(exts) > 0 {
			matched := false
			ext := strings.ToLower(filepath.Ext(name))
			for _, want := range exts {
				if ext == want {
					matched = true
					break
				}
			}
			if !matched {
				return nil
			}
		}
		EvictFilePageCache(p, syncFirst)
		return nil
	})
}

// EvictGlobPageCache expands glob patterns (e.g. /usr/local/lib/libvoicevox_onnxruntime.so*)
// and evicts clean page cache for all matching regular files.
func EvictGlobPageCache(patterns ...string) {
	for _, pat := range patterns {
		matches, err := filepath.Glob(pat)
		if err != nil {
			continue
		}
		for _, m := range matches {
			EvictFilePageCache(m, false)
		}
	}
}

func evictOpenJTalkDictIfPeerStopped(dicDir string, peerState func() SupervisorState) {
	dicDir = strings.TrimSpace(dicDir)
	if dicDir == "" {
		return
	}
	naistJdicEvictMu.Lock()
	defer naistJdicEvictMu.Unlock()
	if peerState != nil && peerState() != StateStopped {
		return
	}
	for _, name := range openJTalkDictFiles {
		EvictFilePageCache(filepath.Join(dicDir, name), false)
	}
}

// LogCgroupMemoryDiagnostic emits a compact structured log with cgroup v2 memory.current
// and memory.stat breakdown (anon, file, active_file, inactive_file, shmem) in MiB.
func LogCgroupMemoryDiagnostic(logger *slog.Logger, event string) {
	if logger == nil {
		return
	}
	curRaw, err := os.ReadFile("/sys/fs/cgroup/memory.current")
	if err != nil {
		return
	}
	curBytes, err := strconv.ParseInt(strings.TrimSpace(string(curRaw)), 10, 64)
	if err != nil {
		return
	}
	attrs := []any{
		slog.String("event", event),
		slog.Float64("current_mib", bytesToMiB(curBytes)),
	}
	if statRaw, err := os.ReadFile("/sys/fs/cgroup/memory.stat"); err == nil {
		for _, line := range strings.Split(string(statRaw), "\n") {
			fields := strings.Fields(line)
			if len(fields) != 2 {
				continue
			}
			switch fields[0] {
			case "anon", "file", "active_file", "inactive_file", "shmem":
				if v, pErr := strconv.ParseInt(fields[1], 10, 64); pErr == nil {
					attrs = append(attrs, slog.Float64(fields[0]+"_mib", bytesToMiB(v)))
				}
			}
		}
	}
	logger.Info("cgroup memory diagnostic", attrs...)
}

// LogMountTypes inspects /proc/mounts and logs the resolved filesystem type for each path
// (verifying e.g. overlay vs ext4 vs tmpfs at startup).
func LogMountTypes(logger *slog.Logger, paths ...string) {
	if logger == nil || len(paths) == 0 {
		return
	}
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return
	}
	type mountEntry struct {
		target string
		fstype string
	}
	var mounts []mountEntry
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 3 {
			mounts = append(mounts, mountEntry{target: fields[1], fstype: fields[2]})
		}
	}
	attrs := make([]any, 0, len(paths))
	for _, p := range paths {
		cleaned := filepath.Clean(strings.TrimSpace(p))
		if cleaned == "" || cleaned == "." {
			continue
		}
		bestLen := -1
		bestType := "unknown"
		for _, m := range mounts {
			if cleaned == m.target || m.target == "/" || strings.HasPrefix(cleaned, m.target+"/") {
				if len(m.target) > bestLen {
					bestLen = len(m.target)
					bestType = m.fstype
				}
			}
		}
		attrs = append(attrs, slog.String(cleaned, bestType))
	}
	if len(attrs) > 0 {
		logger.Info("runtime mount fstypes", attrs...)
	}
}

func bytesToMiB(b int64) float64 {
	return float64(b) / (1024 * 1024)
}
