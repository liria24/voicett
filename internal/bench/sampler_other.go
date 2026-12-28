//go:build !linux

package bench

import "os"

func isCgroupV2Available() bool { return false }
func readCgroupMemMax() int64   { return 0 }
func readCPUModel() string      { return "" }
func readRailwayRegion() string {
	return os.Getenv("RAILWAY_REPLICA_REGION")
}

func captureSample(offsetSec float64) ResourceSample {
	heapLive, heapInuse, gcCycles, gcCPUSec, userCPUSec, goroutines := readGoRuntimeMetrics()
	return ResourceSample{
		OffsetSec:        round3(offsetSec),
		CgroupAvailable:  false,
		Parent:           ProcessUsage{PID: os.Getpid(), Comm: "voicett-bench"},
		GoHeapLiveBytes:  heapLive,
		GoHeapInuseBytes: heapInuse,
		GoGCCycles:       gcCycles,
		GoGCCPUSeconds:   gcCPUSec,
		GoUserCPUSeconds: userCPUSec,
		GoGoroutines:     goroutines,
	}
}
