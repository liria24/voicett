package speech

import (
	"fmt"
	"strconv"
	"strings"
)

const cgroupUnlimitedFloor = int64(1) << 60

func parseStatmRSSBytes(content string, pageSize int) (uint64, error) {
	if pageSize <= 0 {
		return 0, fmt.Errorf("invalid page size: %d", pageSize)
	}
	fields := strings.Fields(content)
	if len(fields) < 2 {
		return 0, fmt.Errorf("unexpected statm format: %q", strings.TrimSpace(content))
	}
	pages, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse resident pages from statm: %w", err)
	}
	return pages * uint64(pageSize), nil
}

func parseCgroupMemoryMax(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "max" {
		return 0, false
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v <= 0 || v >= cgroupUnlimitedFloor {
		return 0, false
	}
	return v, true
}

// parseCgroupCPUMax parses Linux cgroup v2 cpu.max ("<quota> <period>") and returns
// the integer vCPU ceiling (at least 1) when an explicit numeric quota is configured.
// Returns (0, false) when quota is "max" or unparseable.
func parseCgroupCPUMax(raw string) (int, bool) {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) < 2 || fields[0] == "max" {
		return 0, false
	}
	quota, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil || quota <= 0 {
		return 0, false
	}
	period, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || period <= 0 {
		return 0, false
	}
	cpus := int((quota + period - 1) / period)
	if cpus < 1 {
		cpus = 1
	}
	return cpus, true
}
