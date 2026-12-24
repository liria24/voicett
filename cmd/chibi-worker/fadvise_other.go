//go:build !linux

package main

func evictChibiPageCache(_, _, _ string) {}
