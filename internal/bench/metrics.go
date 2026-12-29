package bench

import (
	"math"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"sync"
	"time"
)

// Railway metered unit prices matching web/shared/utils/cost-summary.ts and railway-calc.ts.
const (
	RailwayMonthlyUSDPerVCPU      = 20.0
	RailwayMonthlyUSDPerGB        = 10.0
	RailwaySecondsPerBillingMonth = 30.0 * 24.0 * 3600.0
)

// RunCostSummary tracks the wall window, aggregate resource usage, scratch volume footprint,
// and estimated Railway USD cost consumed by a voicett-bench invocation itself.
type RunCostSummary struct {
	StartedAtUTC          string  `json:"started_at_utc"`
	EndedAtUTC            string  `json:"ended_at_utc"`
	WallDurationSec       float64 `json:"wall_duration_sec"`
	TotalVCPUSeconds      float64 `json:"total_vcpu_seconds"`
	TotalMemGBSeconds     float64 `json:"total_mem_gb_seconds"`
	PeakMemMiB            float64 `json:"peak_mem_mib"`
	ScratchDirBytesBefore int64   `json:"scratch_dir_bytes_before"`
	ScratchDirBytesAfter  int64   `json:"scratch_dir_bytes_after"`
	EstimatedCPUUSD       float64 `json:"estimated_cpu_usd"`
	EstimatedMemUSD       float64 `json:"estimated_mem_usd"`
	EstimatedTotalUSD     float64 `json:"estimated_total_usd"`
}

// ComputeRunCost summarizes the measured Railway compute cost across all executed scenarios.
func ComputeRunCost(started, ended time.Time, scenarios []ScenarioResult, scratchBefore, scratchAfter int64) RunCostSummary {
	return ComputeRunCostFromSummary(started, ended, ResourceSummary{}, scenarios, scratchBefore, scratchAfter)
}

// ComputeRunCostFromSummary computes the Railway run cost using the whole-run ResourceSummary
// (capturing cold warmup, scenario transitions, and teardown) when available, falling back to
// summing individual scenario summaries otherwise.
func ComputeRunCostFromSummary(started, ended time.Time, wholeRun ResourceSummary, scenarios []ScenarioResult, scratchBefore, scratchAfter int64) RunCostSummary {
	wallSec := ended.Sub(started).Seconds()
	if wallSec < 0 {
		wallSec = 0
	}
	var totalVCPUSec, totalMemGBSec, peakMemMiB float64
	for _, sc := range scenarios {
		if sc.Skipped {
			continue
		}
		s := sc.Summary
		if s.PeakMemMiB > peakMemMiB {
			peakMemMiB = s.PeakMemMiB
		}
		for _, sub := range sc.Subcases {
			if sub.Skipped {
				continue
			}
			if sub.Summary.PeakMemMiB > peakMemMiB {
				peakMemMiB = sub.Summary.PeakMemMiB
			}
		}
	}

	if wholeRun.SampleCount > 0 && wholeRun.DurationSec > 0 {
		totalVCPUSec = wholeRun.AvgVCPU * wholeRun.DurationSec
		totalMemGBSec = (wholeRun.AvgMemMiB / 1024.0) * wholeRun.DurationSec
		if wholeRun.PeakMemMiB > peakMemMiB {
			peakMemMiB = wholeRun.PeakMemMiB
		}
	} else {
		for _, sc := range scenarios {
			if sc.Skipped {
				continue
			}
			s := sc.Summary
			dur := s.DurationSec
			if dur <= 0 {
				continue
			}
			totalVCPUSec += s.AvgVCPU * dur
			totalMemGBSec += (s.AvgMemMiB / 1024.0) * dur
		}
	}
	cpuUSD := (totalVCPUSec / RailwaySecondsPerBillingMonth) * RailwayMonthlyUSDPerVCPU
	memUSD := (totalMemGBSec / RailwaySecondsPerBillingMonth) * RailwayMonthlyUSDPerGB
	return RunCostSummary{
		StartedAtUTC:          started.UTC().Format(time.RFC3339),
		EndedAtUTC:            ended.UTC().Format(time.RFC3339),
		WallDurationSec:       round3(wallSec),
		TotalVCPUSeconds:      round3(totalVCPUSec),
		TotalMemGBSeconds:     round3(totalMemGBSec),
		PeakMemMiB:            round3(peakMemMiB),
		ScratchDirBytesBefore: scratchBefore,
		ScratchDirBytesAfter:  scratchAfter,
		EstimatedCPUUSD:       round6(cpuUSD),
		EstimatedMemUSD:       round6(memUSD),
		EstimatedTotalUSD:     round6(cpuUSD + memUSD),
	}
}

// ProcessUsage holds point-in-time memory and cumulative CPU measurements for one process.
type ProcessUsage struct {
	PID             int     `json:"pid"`
	Comm            string  `json:"comm"`
	RSSMiB          float64 `json:"rss_mib"`
	PSSMiB          float64 `json:"pss_mib"`
	PrivateDirtyMiB float64 `json:"private_dirty_mib"`
	CPUUsec         uint64  `json:"cpu_usec"`
}

// ResourceSample is a 1-second snapshot of cgroup v2, per-process /proc, and Go runtime metrics.
type ResourceSample struct {
	OffsetSec               float64        `json:"offset_sec"`
	CgroupAvailable         bool           `json:"cgroup_available"`
	CgroupMemCurrentBytes   int64          `json:"cgroup_mem_current_bytes"`
	CgroupAnonBytes         int64          `json:"cgroup_anon_bytes"`
	CgroupFileBytes         int64          `json:"cgroup_file_bytes"`
	CgroupInactiveFileBytes int64          `json:"cgroup_inactive_file_bytes"`
	CgroupSlabBytes         int64          `json:"cgroup_slab_bytes"`
	CgroupCPUUsageUsec      uint64         `json:"cgroup_cpu_usage_usec"`
	CgroupCPUUserUsec       uint64         `json:"cgroup_cpu_user_usec"`
	CgroupCPUSystemUsec     uint64         `json:"cgroup_cpu_system_usec"`
	CgroupCPUThrottledUsec  uint64         `json:"cgroup_cpu_throttled_usec"`
	Parent                  ProcessUsage   `json:"parent"`
	Children                []ProcessUsage `json:"children,omitempty"`
	GoHeapLiveBytes         uint64         `json:"go_heap_live_bytes"`
	GoHeapInuseBytes        uint64         `json:"go_heap_inuse_bytes"`
	GoGCCycles              uint64         `json:"go_gc_cycles"`
	GoGCCPUSeconds          float64        `json:"go_gc_cpu_seconds"`
	GoUserCPUSeconds        float64        `json:"go_user_cpu_seconds"`
	GoGoroutines            int            `json:"go_goroutines"`
}

// ChildSummary aggregates CPU and memory usage for one child binary class (e.g. voicevox-go).
type ChildSummary struct {
	Comm        string  `json:"comm"`
	AvgVCPU     float64 `json:"avg_vcpu"`
	AvgRSSMiB   float64 `json:"avg_rss_mib"`
	PeakRSSMiB  float64 `json:"peak_rss_mib"`
	AvgPSSMiB   float64 `json:"avg_pss_mib"`
	PeakPSSMiB  float64 `json:"peak_pss_mib"`
	SampleCount int     `json:"sample_count"`
}

// ResourceSummary summarizes resource consumption and Railway metered cost over a benchmark window.
type ResourceSummary struct {
	StartedAtUTC           string                  `json:"started_at_utc"`
	EndedAtUTC             string                  `json:"ended_at_utc"`
	DurationSec            float64                 `json:"duration_sec"`
	CgroupAvailable        bool                    `json:"cgroup_available"`
	AvgVCPU                float64                 `json:"avg_vcpu"`
	PeakVCPU               float64                 `json:"peak_vcpu"`
	UserAvgVCPU            float64                 `json:"user_avg_vcpu"`
	SystemAvgVCPU          float64                 `json:"system_avg_vcpu"`
	ThrottledPct           float64                 `json:"throttled_pct"`
	ParentAvgVCPU          float64                 `json:"parent_avg_vcpu"`
	ChildrenAvgVCPU        float64                 `json:"children_avg_vcpu"`
	GoGCAvgVCPU            float64                 `json:"go_gc_avg_vcpu"`
	GoUserAvgVCPU          float64                 `json:"go_user_avg_vcpu"`
	GoGCCPUShareOfParent   float64                 `json:"go_gc_cpu_share_of_parent"`
	GoGCCyclesDelta        uint64                  `json:"go_gc_cycles_delta"`
	AvgMemMiB              float64                 `json:"avg_mem_mib"`
	PeakMemMiB             float64                 `json:"peak_mem_mib"`
	EndMemMiB              float64                 `json:"end_mem_mib"`
	AvgAnonMiB             float64                 `json:"avg_anon_mib"`
	AvgFileMiB             float64                 `json:"avg_file_mib"`
	PeakFileMiB            float64                 `json:"peak_file_mib"`
	EndFileMiB             float64                 `json:"end_file_mib"`
	AvgSlabMiB             float64                 `json:"avg_slab_mib"`
	ParentAvgPSSMiB        float64                 `json:"parent_avg_pss_mib"`
	ParentPeakPSSMiB       float64                 `json:"parent_peak_pss_mib"`
	ParentAvgRSSMiB        float64                 `json:"parent_avg_rss_mib"`
	ChildrenAvgPSSMiB      float64                 `json:"children_avg_pss_mib"`
	ChildrenPeakPSSMiB     float64                 `json:"children_peak_pss_mib"`
	GoHeapAvgMiB           float64                 `json:"go_heap_avg_mib"`
	GoHeapPeakMiB          float64                 `json:"go_heap_peak_mib"`
	GoPeakGoroutines       int                     `json:"go_peak_goroutines"`
	ChildByComm            map[string]ChildSummary `json:"child_by_comm,omitempty"`
	RailwayEquivMonthlyUSD float64                 `json:"railway_equiv_monthly_usd"`
	RailwayEquivCPUUSD     float64                 `json:"railway_equiv_cpu_usd"`
	RailwayEquivMemUSD     float64                 `json:"railway_equiv_mem_usd"`
	SampleCount            int                     `json:"sample_count"`
}

// HostInfo records runtime environment metadata without hardcoding versions into docs.
type HostInfo struct {
	OS              string `json:"os"`
	Arch            string `json:"arch"`
	NumCPU          int    `json:"num_cpu"`
	CPUModel        string `json:"cpu_model,omitempty"`
	GoVersion       string `json:"go_version"`
	GoMemLimitBytes int64  `json:"go_mem_limit_bytes"`
	CgroupMemMax    int64  `json:"cgroup_mem_max_bytes,omitempty"`
	CgroupAvailable bool   `json:"cgroup_available"`
	Region          string `json:"region,omitempty"`
}

// LatencySummary reports distribution percentiles in milliseconds.
type LatencySummary struct {
	Count  int     `json:"count"`
	MeanMs float64 `json:"mean_ms"`
	P50Ms  float64 `json:"p50_ms"`
	P95Ms  float64 `json:"p95_ms"`
	P99Ms  float64 `json:"p99_ms"`
	MaxMs  float64 `json:"max_ms"`
}

// SummarizeLatencies computes exact percentiles over samples (in milliseconds).
func SummarizeLatencies(ms []float64) LatencySummary {
	n := len(ms)
	if n == 0 {
		return LatencySummary{}
	}
	cp := make([]float64, n)
	copy(cp, ms)
	slices.Sort(cp)
	var sum float64
	for _, v := range cp {
		sum += v
	}
	pct := func(p float64) float64 {
		idx := int(math.Ceil(float64(n)*p)) - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= n {
			idx = n - 1
		}
		return round3(cp[idx])
	}
	return LatencySummary{
		Count:  n,
		MeanMs: round3(sum / float64(n)),
		P50Ms:  pct(0.50),
		P95Ms:  pct(0.95),
		P99Ms:  pct(0.99),
		MaxMs:  round3(cp[n-1]),
	}
}

func round3(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*1000) / 1000
}

func round6(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*1_000_000) / 1_000_000
}

func bytesToMiB(b int64) float64 {
	return float64(b) / (1024 * 1024)
}

func ubytesToMiB(b uint64) float64 {
	return float64(b) / (1024 * 1024)
}

// CollectHostInfo inspects OS, CPU model, cgroup limit, and GOMEMLIMIT.
func CollectHostInfo() HostInfo {
	lim := debug.SetMemoryLimit(-1)
	if lim == math.MaxInt64 {
		lim = 0
	}
	info := HostInfo{
		OS:              runtime.GOOS,
		Arch:            runtime.GOARCH,
		NumCPU:          runtime.NumCPU(),
		CPUModel:        readCPUModel(),
		GoVersion:       runtime.Version(),
		GoMemLimitBytes: lim,
		CgroupMemMax:    readCgroupMemMax(),
		CgroupAvailable: isCgroupV2Available(),
		Region:          readRailwayRegion(),
	}
	return info
}

func readGoRuntimeMetrics() (heapLive, heapInuse, gcCycles uint64, gcCPUSec, userCPUSec float64, goroutines int) {
	samples := []metrics.Sample{
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/memory/classes/heap/unused:bytes"},
		{Name: "/gc/cycles/total:gc-cycles"},
		{Name: "/cpu/classes/gc/total:cpu-seconds"},
		{Name: "/cpu/classes/user:cpu-seconds"},
	}
	metrics.Read(samples)
	var unused uint64
	if samples[0].Value.Kind() == metrics.KindUint64 {
		heapLive = samples[0].Value.Uint64()
	}
	if samples[1].Value.Kind() == metrics.KindUint64 {
		unused = samples[1].Value.Uint64()
	}
	heapInuse = heapLive + unused
	if samples[2].Value.Kind() == metrics.KindUint64 {
		gcCycles = samples[2].Value.Uint64()
	}
	if samples[3].Value.Kind() == metrics.KindFloat64 {
		gcCPUSec = samples[3].Value.Float64()
	}
	if samples[4].Value.Kind() == metrics.KindFloat64 {
		userCPUSec = samples[4].Value.Float64()
	}
	goroutines = runtime.NumGoroutine()
	return heapLive, heapInuse, gcCycles, gcCPUSec, userCPUSec, goroutines
}

// ResourceSampler periodically samples cgroup v2, per-process /proc, and Go runtime metrics.
type ResourceSampler struct {
	interval time.Duration
	started  time.Time
	mu       sync.Mutex
	samples  []ResourceSample
	stopCh   chan struct{}
	doneCh   chan struct{}
	stopped  bool
}

// StartResourceSampler begins sampling immediately and then every interval (default 1s).
func StartResourceSampler(interval time.Duration) *ResourceSampler {
	if interval <= 0 {
		interval = time.Second
	}
	now := time.Now().UTC()
	s := &ResourceSampler{
		interval: interval,
		started:  now,
		stopCh:   make(chan struct{}),
		doneCh:   make(chan struct{}),
	}
	s.samples = append(s.samples, captureSample(0))
	go s.loop()
	return s
}

func (s *ResourceSampler) loop() {
	defer close(s.doneCh)
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			off := time.Since(s.started).Seconds()
			sample := captureSample(off)
			s.mu.Lock()
			s.samples = append(s.samples, sample)
			s.mu.Unlock()
		}
	}
}

// Stop stops background sampling, takes a final sample, and returns the summarized metrics.
func (s *ResourceSampler) Stop() ResourceSummary {
	if s == nil {
		return ResourceSummary{}
	}
	s.mu.Lock()
	if !s.stopped {
		s.stopped = true
		close(s.stopCh)
	}
	s.mu.Unlock()
	<-s.doneCh

	ended := time.Now().UTC()
	final := captureSample(ended.Sub(s.started).Seconds())
	s.mu.Lock()
	s.samples = append(s.samples, final)
	samples := append([]ResourceSample(nil), s.samples...)
	s.mu.Unlock()

	return SummarizeSamples(s.started, ended, samples)
}

type childTrack struct {
	sumRSS, peakRSS float64
	sumPSS, peakPSS float64
	samples         int
	firstCPU        map[int]uint64
	lastCPU         map[int]uint64
}

func sampleMemMiB(sp ResourceSample, fallbackRSS bool) float64 {
	if sp.CgroupAvailable {
		return bytesToMiB(sp.CgroupMemCurrentBytes)
	}
	memMiB := sp.Parent.PSSMiB
	for _, ch := range sp.Children {
		memMiB += ch.PSSMiB
	}
	if fallbackRSS && memMiB == 0 {
		memMiB = sp.Parent.RSSMiB
		for _, ch := range sp.Children {
			memMiB += ch.RSSMiB
		}
	}
	return memMiB
}

func recordSampleChildren(childrenByComm map[string]*childTrack, sampleIdx int, children []ProcessUsage) float64 {
	var curChildPSS float64
	commCurPSS := make(map[string]float64)
	commCurRSS := make(map[string]float64)
	for _, ch := range children {
		curChildPSS += ch.PSSMiB
		commCurPSS[ch.Comm] += ch.PSSMiB
		commCurRSS[ch.Comm] += ch.RSSMiB
		tr := childrenByComm[ch.Comm]
		if tr == nil {
			tr = &childTrack{
				firstCPU: make(map[int]uint64),
				lastCPU:  make(map[int]uint64),
			}
			childrenByComm[ch.Comm] = tr
		}
		if _, ok := tr.firstCPU[ch.PID]; !ok {
			// If a worker spawned after sample 0, attribute its entire accumulated CPU
			// since process start (0 -> current) rather than dropping its initial burst.
			if sampleIdx == 0 {
				tr.firstCPU[ch.PID] = ch.CPUUsec
			} else {
				tr.firstCPU[ch.PID] = 0
			}
		}
		if ch.CPUUsec >= tr.lastCPU[ch.PID] {
			tr.lastCPU[ch.PID] = ch.CPUUsec
		}
	}
	for comm, pss := range commCurPSS {
		tr := childrenByComm[comm]
		rss := commCurRSS[comm]
		tr.sumPSS += pss
		tr.sumRSS += rss
		tr.samples++
		if pss > tr.peakPSS {
			tr.peakPSS = pss
		}
		if rss > tr.peakRSS {
			tr.peakRSS = rss
		}
	}
	return curChildPSS
}

func summarizeChildren(childrenByComm map[string]*childTrack, durSec float64) (map[string]ChildSummary, float64) {
	var childTotalVCPU float64
	childOut := make(map[string]ChildSummary, len(childrenByComm))
	for comm, tr := range childrenByComm {
		var commUsec uint64
		for pid, endCPU := range tr.lastCPU {
			startCPU := tr.firstCPU[pid]
			if endCPU >= startCPU {
				commUsec += endCPU - startCPU
			}
		}
		vcpu := (float64(commUsec) / 1e6) / durSec
		childTotalVCPU += vcpu
		denom := float64(max(1, tr.samples))
		childOut[comm] = ChildSummary{
			Comm:        comm,
			AvgVCPU:     round3(vcpu),
			AvgRSSMiB:   round3(tr.sumRSS / denom),
			PeakRSSMiB:  round3(tr.peakRSS),
			AvgPSSMiB:   round3(tr.sumPSS / denom),
			PeakPSSMiB:  round3(tr.peakPSS),
			SampleCount: tr.samples,
		}
	}
	return childOut, childTotalVCPU
}

func summarizeCgroupCPU(first, last ResourceSample, durSec float64) (avgVCPU, userVCPU, sysVCPU, throttledPct float64) {
	if !last.CgroupAvailable || !first.CgroupAvailable || last.CgroupCPUUsageUsec < first.CgroupCPUUsageUsec {
		return 0, 0, 0, 0
	}
	avgVCPU = (float64(last.CgroupCPUUsageUsec-first.CgroupCPUUsageUsec) / 1e6) / durSec
	if last.CgroupCPUUserUsec >= first.CgroupCPUUserUsec {
		userVCPU = (float64(last.CgroupCPUUserUsec-first.CgroupCPUUserUsec) / 1e6) / durSec
	}
	if last.CgroupCPUSystemUsec >= first.CgroupCPUSystemUsec {
		sysVCPU = (float64(last.CgroupCPUSystemUsec-first.CgroupCPUSystemUsec) / 1e6) / durSec
	}
	if last.CgroupCPUThrottledUsec >= first.CgroupCPUThrottledUsec {
		throttledPct = ((float64(last.CgroupCPUThrottledUsec-first.CgroupCPUThrottledUsec) / 1e6) / durSec) * 100.0
	}
	return avgVCPU, userVCPU, sysVCPU, throttledPct
}

func summarizeGoGC(first, last ResourceSample, durSec, parentVCPU float64) (gcVCPU, goUserVCPU, gcShare float64, gcCyclesDelta uint64) {
	if last.GoGCCPUSeconds >= first.GoGCCPUSeconds {
		gcVCPU = (last.GoGCCPUSeconds - first.GoGCCPUSeconds) / durSec
	}
	if last.GoUserCPUSeconds >= first.GoUserCPUSeconds {
		goUserVCPU = (last.GoUserCPUSeconds - first.GoUserCPUSeconds) / durSec
	}
	if parentVCPU > 0 {
		gcShare = gcVCPU / parentVCPU
	} else if (gcVCPU + goUserVCPU) > 0 {
		gcShare = gcVCPU / (gcVCPU + goUserVCPU)
	}
	if last.GoGCCycles >= first.GoGCCycles {
		gcCyclesDelta = last.GoGCCycles - first.GoGCCycles
	}
	return gcVCPU, goUserVCPU, gcShare, gcCyclesDelta
}

// SummarizeSamples aggregates raw periodic ResourceSamples into a ResourceSummary.
func SummarizeSamples(started, ended time.Time, samples []ResourceSample) ResourceSummary {
	if len(samples) == 0 {
		return ResourceSummary{
			StartedAtUTC: started.UTC().Format(time.RFC3339Nano),
			EndedAtUTC:   ended.UTC().Format(time.RFC3339Nano),
		}
	}
	first := samples[0]
	last := samples[len(samples)-1]
	durSec := ended.Sub(started).Seconds()
	if durSec <= 0 {
		durSec = last.OffsetSec - first.OffsetSec
	}
	if durSec <= 0 {
		durSec = 1e-6
	}

	var (
		sumMemMiB, peakMemMiB               float64
		sumAnonMiB, sumFileMiB, peakFileMiB float64
		sumSlabMiB                          float64
		sumParentPSS, peakParentPSS         float64
		sumParentRSS                        float64
		sumChildPSS, peakChildPSS           float64
		sumHeapMiB, peakHeapMiB             float64
		peakGoroutines                      int
		peakVCPU                            float64
	)
	childrenByComm := make(map[string]*childTrack)

	for i, sp := range samples {
		memMiB := sampleMemMiB(sp, true)
		fileMiB := bytesToMiB(sp.CgroupFileBytes)
		sumMemMiB += memMiB
		peakMemMiB = max(peakMemMiB, memMiB)
		sumAnonMiB += bytesToMiB(sp.CgroupAnonBytes)
		sumFileMiB += fileMiB
		peakFileMiB = max(peakFileMiB, fileMiB)
		sumSlabMiB += bytesToMiB(sp.CgroupSlabBytes)

		sumParentPSS += sp.Parent.PSSMiB
		peakParentPSS = max(peakParentPSS, sp.Parent.PSSMiB)
		sumParentRSS += sp.Parent.RSSMiB

		curChildPSS := recordSampleChildren(childrenByComm, i, sp.Children)
		sumChildPSS += curChildPSS
		peakChildPSS = max(peakChildPSS, curChildPSS)

		heapMiB := ubytesToMiB(sp.GoHeapLiveBytes)
		sumHeapMiB += heapMiB
		peakHeapMiB = max(peakHeapMiB, heapMiB)
		peakGoroutines = max(peakGoroutines, sp.GoGoroutines)

		if i > 0 {
			dt := sp.OffsetSec - samples[i-1].OffsetSec
			if dt >= 0.25 {
				var dUsec uint64
				if sp.CgroupAvailable && samples[i-1].CgroupAvailable && sp.CgroupCPUUsageUsec >= samples[i-1].CgroupCPUUsageUsec {
					dUsec = sp.CgroupCPUUsageUsec - samples[i-1].CgroupCPUUsageUsec
				} else if sp.Parent.CPUUsec >= samples[i-1].Parent.CPUUsec {
					dUsec = sp.Parent.CPUUsec - samples[i-1].Parent.CPUUsec
				}
				peakVCPU = max(peakVCPU, (float64(dUsec)/1e6)/dt)
			}
		}
	}

	n := float64(len(samples))
	avgVCPU, userVCPU, sysVCPU, throttledPct := summarizeCgroupCPU(first, last, durSec)
	var parentVCPU float64
	if last.Parent.CPUUsec >= first.Parent.CPUUsec {
		parentVCPU = (float64(last.Parent.CPUUsec-first.Parent.CPUUsec) / 1e6) / durSec
	}
	childOut, childTotalVCPU := summarizeChildren(childrenByComm, durSec)
	if !last.CgroupAvailable {
		avgVCPU = parentVCPU + childTotalVCPU
	}
	peakVCPU = max(peakVCPU, avgVCPU)

	gcVCPU, goUserVCPU, gcShare, gcCyclesDelta := summarizeGoGC(first, last, durSec, parentVCPU)
	avgMemMiB := sumMemMiB / n
	endMemMiB := sampleMemMiB(last, false)
	cpuUSD := avgVCPU * RailwayMonthlyUSDPerVCPU
	memUSD := (avgMemMiB / 1024.0) * RailwayMonthlyUSDPerGB

	return ResourceSummary{
		StartedAtUTC:           started.UTC().Format(time.RFC3339Nano),
		EndedAtUTC:             ended.UTC().Format(time.RFC3339Nano),
		DurationSec:            round3(durSec),
		CgroupAvailable:        last.CgroupAvailable,
		AvgVCPU:                round3(avgVCPU),
		PeakVCPU:               round3(peakVCPU),
		UserAvgVCPU:            round3(userVCPU),
		SystemAvgVCPU:          round3(sysVCPU),
		ThrottledPct:           round3(throttledPct),
		ParentAvgVCPU:          round3(parentVCPU),
		ChildrenAvgVCPU:        round3(childTotalVCPU),
		GoGCAvgVCPU:            round3(gcVCPU),
		GoUserAvgVCPU:          round3(goUserVCPU),
		GoGCCPUShareOfParent:   round3(gcShare),
		GoGCCyclesDelta:        gcCyclesDelta,
		AvgMemMiB:              round3(avgMemMiB),
		PeakMemMiB:             round3(peakMemMiB),
		EndMemMiB:              round3(endMemMiB),
		AvgAnonMiB:             round3(sumAnonMiB / n),
		AvgFileMiB:             round3(sumFileMiB / n),
		PeakFileMiB:            round3(peakFileMiB),
		EndFileMiB:             round3(bytesToMiB(last.CgroupFileBytes)),
		AvgSlabMiB:             round3(sumSlabMiB / n),
		ParentAvgPSSMiB:        round3(sumParentPSS / n),
		ParentPeakPSSMiB:       round3(peakParentPSS),
		ParentAvgRSSMiB:        round3(sumParentRSS / n),
		ChildrenAvgPSSMiB:      round3(sumChildPSS / n),
		ChildrenPeakPSSMiB:     round3(peakChildPSS),
		GoHeapAvgMiB:           round3(sumHeapMiB / n),
		GoHeapPeakMiB:          round3(peakHeapMiB),
		GoPeakGoroutines:       peakGoroutines,
		ChildByComm:            childOut,
		RailwayEquivMonthlyUSD: round3(cpuUSD + memUSD),
		RailwayEquivCPUUSD:     round3(cpuUSD),
		RailwayEquivMemUSD:     round3(memUSD),
		SampleCount:            len(samples),
	}
}
