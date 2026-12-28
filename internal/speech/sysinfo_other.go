//go:build !linux

package speech

import "log/slog"

func detectCgroupMemoryLimitBytes() (int64, bool) {
	return 0, false
}

func detectCgroupCPULimit() (int, bool) {
	return 0, false
}

// ReadProcessRSSMB is unavailable on non-Linux hosts and returns (0, nil).
func ReadProcessRSSMB(_ int) (float64, error) {
	return 0, nil
}

// LogCgroupMemoryDiagnostic is a no-op on non-Linux platforms.
func LogCgroupMemoryDiagnostic(_ *slog.Logger, _ string) {}

// LogMountTypes is a no-op on non-Linux platforms.
func LogMountTypes(_ *slog.Logger, _ ...string) {}
