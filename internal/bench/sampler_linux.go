//go:build linux

package bench

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const linuxClockTicksPerSec = 100

var trackedChildComms = map[string]struct{}{
	"voicevox-go":  {},
	"chibi-worker": {},
	"ojt-worker":   {},
}

func isCgroupV2Available() bool {
	_, err1 := os.Stat("/sys/fs/cgroup/memory.current")
	_, err2 := os.Stat("/sys/fs/cgroup/cpu.stat")
	return err1 == nil && err2 == nil
}

func readCgroupMemMax() int64 {
	raw, err := os.ReadFile("/sys/fs/cgroup/memory.max")
	if err != nil {
		return 0
	}
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "max" {
		return 0
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v <= 0 {
		return 0
	}
	return v
}

func readCPUModel() string {
	raw, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "model name") || strings.HasPrefix(line, "Model") {
			if _, val, ok := strings.Cut(line, ":"); ok {
				return strings.TrimSpace(val)
			}
		}
	}
	return ""
}

func readRailwayRegion() string {
	return strings.TrimSpace(os.Getenv("RAILWAY_REPLICA_REGION"))
}

func captureSample(offsetSec float64) ResourceSample {
	sp := ResourceSample{
		OffsetSec:       round3(offsetSec),
		CgroupAvailable: isCgroupV2Available(),
	}
	if sp.CgroupAvailable {
		sp.CgroupMemCurrentBytes = readInt64File("/sys/fs/cgroup/memory.current")
		readCgroupMemoryStat(&sp)
		readCgroupCPUStat(&sp)
	}

	selfPID := os.Getpid()
	sp.Parent = readProcessUsage(selfPID)
	sp.Children = scanChildProcesses(selfPID)

	heapLive, heapInuse, gcCycles, gcCPUSec, userCPUSec, goroutines := readGoRuntimeMetrics()
	sp.GoHeapLiveBytes = heapLive
	sp.GoHeapInuseBytes = heapInuse
	sp.GoGCCycles = gcCycles
	sp.GoGCCPUSeconds = gcCPUSec
	sp.GoUserCPUSeconds = userCPUSec
	sp.GoGoroutines = goroutines
	return sp
}

func readInt64File(path string) int64 {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return 0
	}
	return v
}

func readCgroupMemoryStat(sp *ResourceSample) {
	raw, err := os.ReadFile("/sys/fs/cgroup/memory.stat")
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		v, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "anon":
			sp.CgroupAnonBytes = v
		case "file":
			sp.CgroupFileBytes = v
		case "inactive_file":
			sp.CgroupInactiveFileBytes = v
		case "slab":
			sp.CgroupSlabBytes = v
		}
	}
}

func readCgroupCPUStat(sp *ResourceSample) {
	raw, err := os.ReadFile("/sys/fs/cgroup/cpu.stat")
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		v, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "usage_usec":
			sp.CgroupCPUUsageUsec = v
		case "user_usec":
			sp.CgroupCPUUserUsec = v
		case "system_usec":
			sp.CgroupCPUSystemUsec = v
		case "throttled_usec":
			sp.CgroupCPUThrottledUsec = v
		}
	}
}

func scanChildProcesses(selfPID int) []ProcessUsage {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var out []ProcessUsage
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == selfPID {
			continue
		}
		procDir := filepath.Join("/proc", e.Name())
		commRaw, err := os.ReadFile(filepath.Join(procDir, "comm"))
		if err != nil {
			continue
		}
		comm := strings.TrimSpace(string(commRaw))
		ppid, cpuUsec, ok := readProcStatPPIDAndCPU(filepath.Join(procDir, "stat"))
		if !ok {
			continue
		}
		_, isTracked := trackedChildComms[comm]
		if ppid != selfPID && !isTracked {
			continue
		}
		u := ProcessUsage{
			PID:     pid,
			Comm:    comm,
			CPUUsec: cpuUsec,
		}
		fillProcMemory(procDir, &u)
		out = append(out, u)
	}
	return out
}

func readProcessUsage(pid int) ProcessUsage {
	procDir := filepath.Join("/proc", strconv.Itoa(pid))
	commRaw, _ := os.ReadFile(filepath.Join(procDir, "comm"))
	_, cpuUsec, _ := readProcStatPPIDAndCPU(filepath.Join(procDir, "stat"))
	u := ProcessUsage{
		PID:     pid,
		Comm:    strings.TrimSpace(string(commRaw)),
		CPUUsec: cpuUsec,
	}
	fillProcMemory(procDir, &u)
	return u
}

func readProcStatPPIDAndCPU(statPath string) (ppid int, cpuUsec uint64, ok bool) {
	raw, err := os.ReadFile(statPath)
	if err != nil {
		return 0, 0, false
	}
	s := string(raw)
	closeParen := strings.LastIndexByte(s, ')')
	if closeParen < 0 || closeParen+2 >= len(s) {
		return 0, 0, false
	}
	fields := strings.Fields(s[closeParen+2:])
	// After ") ": [0]=state, [1]=ppid, ..., [11]=utime, [12]=stime
	if len(fields) < 13 {
		return 0, 0, false
	}
	ppid, err = strconv.Atoi(fields[1])
	if err != nil {
		return 0, 0, false
	}
	utime, err1 := strconv.ParseUint(fields[11], 10, 64)
	stime, err2 := strconv.ParseUint(fields[12], 10, 64)
	if err1 != nil || err2 != nil {
		return ppid, 0, true
	}
	ticks := utime + stime
	cpuUsec = (ticks * 1_000_000) / linuxClockTicksPerSec
	return ppid, cpuUsec, true
}

func fillProcMemory(procDir string, u *ProcessUsage) {
	// Prefer smaps_rollup for accurate PSS and Private_Dirty; fall back to statm for RSS.
	if raw, err := os.ReadFile(filepath.Join(procDir, "smaps_rollup")); err == nil {
		var rssKB, pssKB, privDirtyKB float64
		for _, line := range strings.Split(string(raw), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			val, err := strconv.ParseFloat(fields[1], 64)
			if err != nil {
				continue
			}
			switch fields[0] {
			case "Rss:":
				rssKB = val
			case "Pss:":
				pssKB = val
			case "Private_Dirty:":
				privDirtyKB = val
			}
		}
		if rssKB > 0 || pssKB > 0 {
			u.RSSMiB = round3(rssKB / 1024.0)
			u.PSSMiB = round3(pssKB / 1024.0)
			u.PrivateDirtyMiB = round3(privDirtyKB / 1024.0)
			return
		}
	}
	if raw, err := os.ReadFile(filepath.Join(procDir, "statm")); err == nil {
		fields := strings.Fields(string(raw))
		if len(fields) >= 2 {
			if pages, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				rssMiB := float64(pages*uint64(os.Getpagesize())) / (1024 * 1024)
				u.RSSMiB = round3(rssMiB)
				u.PSSMiB = u.RSSMiB
			}
		}
	}
}
