//go:build !linux

package main

func evictFilePageCache(_ string) {}

func evictOJTPageCache(_ string, _ []string) {}
