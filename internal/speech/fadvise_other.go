//go:build !linux

package speech

import "log/slog"

// EvictFilePageCache is a no-op on non-Linux platforms.
func EvictFilePageCache(_ string, _ bool) {}

// EvictDirPageCache is a no-op on non-Linux platforms.
func EvictDirPageCache(_ string, _ []string, _ bool) {}

// EvictGlobPageCache is a no-op on non-Linux platforms.
func EvictGlobPageCache(_ ...string) {}

func evictOpenJTalkDictIfPeerStopped(_ string, _ func() SupervisorState) {}

// LogCgroupMemoryDiagnostic is a no-op on non-Linux platforms.
func LogCgroupMemoryDiagnostic(_ *slog.Logger, _ string) {}

// LogMountTypes is a no-op on non-Linux platforms.
func LogMountTypes(_ *slog.Logger, _ ...string) {}
