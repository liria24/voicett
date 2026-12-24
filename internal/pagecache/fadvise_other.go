//go:build !linux

package pagecache

// EvictFile is a no-op on non-Linux platforms.
func EvictFile(_ string, _ bool) {}

// EvictFiles is a no-op on non-Linux platforms.
func EvictFiles(_ []string, _ bool) {}

// EvictDir is a no-op on non-Linux platforms.
func EvictDir(_ string, _ []string, _ bool) {}

// EvictGlob is a no-op on non-Linux platforms.
func EvictGlob(_ ...string) {}
