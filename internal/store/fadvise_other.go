//go:build !linux

package store

func evictFilePageCache(_ string, _ bool) {}
