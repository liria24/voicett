//go:build !linux

package main

func evictFilePageCache(_ string) {}
