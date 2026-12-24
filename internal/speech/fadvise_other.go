//go:build !linux

package speech

import "log/slog"

// LogCgroupMemoryDiagnostic is a no-op on non-Linux platforms.
func LogCgroupMemoryDiagnostic(_ *slog.Logger, _ string) {}

// LogMountTypes is a no-op on non-Linux platforms.
func LogMountTypes(_ *slog.Logger, _ ...string) {}
