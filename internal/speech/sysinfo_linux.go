//go:build linux

package speech

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func detectCgroupMemoryLimitBytes() (int64, bool) {
	for _, path := range []string{
		"/sys/fs/cgroup/memory.max",
		"/sys/fs/cgroup/memory/memory.limit_in_bytes",
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if limit, ok := parseCgroupMemoryMax(string(data)); ok {
			return limit, true
		}
	}
	return 0, false
}

func detectCgroupCPULimit() (int, bool) {
	data, err := os.ReadFile("/sys/fs/cgroup/cpu.max")
	if err != nil {
		return 0, false
	}
	return parseCgroupCPUMax(string(data))
}

// ReadProcessRSSMB reads /proc/self/statm (when pid <= 0) or /proc/<pid>/statm and returns RSS in MiB.
func ReadProcessRSSMB(pid int) (float64, error) {
	path := "/proc/self/statm"
	if pid > 0 {
		path = fmt.Sprintf("/proc/%d/statm", pid)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	rssBytes, err := parseStatmRSSBytes(string(data), os.Getpagesize())
	if err != nil {
		return 0, err
	}
	return float64(rssBytes) / (1024 * 1024), nil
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
