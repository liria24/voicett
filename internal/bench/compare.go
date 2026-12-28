package bench

import (
	"fmt"
	"math"
	"strings"
)

// MetricDelta captures base vs head comparison for a single scalar metric.
type MetricDelta struct {
	Base      float64 `json:"base"`
	Head      float64 `json:"head"`
	Delta     float64 `json:"delta"`
	DeltaPct  float64 `json:"delta_pct"`
	HasBase   bool    `json:"has_base"`
	HasHead   bool    `json:"has_head"`
	Regressed bool    `json:"regressed,omitempty"`
	Improved  bool    `json:"improved,omitempty"`
}

// ComparisonRow represents one scenario or scenario/subcase diff between base and head reports.
type ComparisonRow struct {
	Key             string       `json:"key"`
	Scenario        string       `json:"scenario"`
	Subcase         string       `json:"subcase,omitempty"`
	Status          string       `json:"status"` // IMPROVED, REGRESSED, MIXED, SAME, NEW, REMOVED, SKIPPED
	BaseErrors      int          `json:"base_errors"`
	HeadErrors      int          `json:"head_errors"`
	TTFBp50Ms       *MetricDelta `json:"ttfb_p50_ms,omitempty"`
	LatencyP50Ms    *MetricDelta `json:"latency_p50_ms,omitempty"`
	LatencyP99Ms    *MetricDelta `json:"latency_p99_ms,omitempty"`
	JitterP99Ms     *MetricDelta `json:"jitter_p99_ms,omitempty"`
	JitterOver20Pct *MetricDelta `json:"jitter_over_20ms_pct,omitempty"`
	UnderrunCount   *MetricDelta `json:"underrun_count,omitempty"`
	AvgVCPU         *MetricDelta `json:"avg_vcpu,omitempty"`
	AvgMemMiB       *MetricDelta `json:"avg_mem_mib,omitempty"`
	PeakMemMiB      *MetricDelta `json:"peak_mem_mib,omitempty"`
	AvgFileMiB      *MetricDelta `json:"avg_file_mib,omitempty"`
	PostExitMemMiB  *MetricDelta `json:"post_exit_mem_mib,omitempty"`
	VolumePeakMiB   *MetricDelta `json:"volume_peak_mib,omitempty"`
	RailwayUSDMonth *MetricDelta `json:"railway_equiv_monthly_usd,omitempty"`
	Reasons         []string     `json:"reasons,omitempty"`
}

// ComparisonReport summarizes A/B UX + Cost differences and combined benchmark run cost.
type ComparisonReport struct {
	BaseLabel       string          `json:"base_label"`
	HeadLabel       string          `json:"head_label"`
	BaseGeneratedAt string          `json:"base_generated_at_utc,omitempty"`
	HeadGeneratedAt string          `json:"head_generated_at_utc,omitempty"`
	ThresholdPct    float64         `json:"threshold_pct"`
	Rows            []ComparisonRow `json:"rows"`
	ImprovedCount   int             `json:"improved_count"`
	RegressedCount  int             `json:"regressed_count"`
	MixedCount      int             `json:"mixed_count"`
	BaseRunCost     *RunCostSummary `json:"base_run_cost,omitempty"`
	HeadRunCost     *RunCostSummary `json:"head_run_cost,omitempty"`
	CombinedCostUSD float64         `json:"combined_run_cost_usd"`
}

type flatBenchEntry struct {
	key      string
	scenario string
	subcase  string
	skipped  bool
	errors   int
	summary  ResourceSummary
	metrics  map[string]any
	latency  *LatencySummary
	ttfb     *LatencySummary
	jitter   *LatencySummary
}

// CompareReports builds a structured A/B comparison across all matching scenarios and subcases.
// For all tracked latency, jitter, CPU, memory, and cost metrics, lower is better.
func CompareReports(base, head SuiteReport, thresholdPct float64) ComparisonReport {
	if thresholdPct <= 0 {
		thresholdPct = 10.0
	}

	baseEntries, baseOrder := flattenSuiteReport(base)
	headEntries, headOrder := flattenSuiteReport(head)

	seen := make(map[string]bool, len(baseOrder)+len(headOrder))
	orderedKeys := make([]string, 0, len(baseOrder)+len(headOrder))
	for _, k := range baseOrder {
		if !seen[k] {
			seen[k] = true
			orderedKeys = append(orderedKeys, k)
		}
	}
	for _, k := range headOrder {
		if !seen[k] {
			seen[k] = true
			orderedKeys = append(orderedKeys, k)
		}
	}

	out := ComparisonReport{
		BaseLabel:       reportDisplayLabel(base, "base"),
		HeadLabel:       reportDisplayLabel(head, "head"),
		BaseGeneratedAt: base.GeneratedAt,
		HeadGeneratedAt: head.GeneratedAt,
		ThresholdPct:    thresholdPct,
		Rows:            make([]ComparisonRow, 0, len(orderedKeys)),
		BaseRunCost:     base.RunCost,
		HeadRunCost:     head.RunCost,
	}
	var combinedCost float64
	if base.RunCost != nil {
		combinedCost += base.RunCost.EstimatedTotalUSD
	}
	if head.RunCost != nil {
		combinedCost += head.RunCost.EstimatedTotalUSD
	}
	out.CombinedCostUSD = round6(combinedCost)

	for _, key := range orderedKeys {
		b, hasB := baseEntries[key]
		h, hasH := headEntries[key]
		row := compareFlatEntry(key, b, hasB, h, hasH, thresholdPct)
		switch row.Status {
		case "IMPROVED":
			out.ImprovedCount++
		case "REGRESSED":
			out.RegressedCount++
		case "MIXED":
			out.MixedCount++
		}
		out.Rows = append(out.Rows, row)
	}
	return out
}

func reportDisplayLabel(rep SuiteReport, fallback string) string {
	if s := strings.TrimSpace(rep.Label); s != "" {
		return s
	}
	if s := strings.TrimSpace(rep.GitCommit); s != "" {
		if len(s) > 10 {
			return s[:10]
		}
		return s
	}
	return fallback
}

func flattenSuiteReport(rep SuiteReport) (map[string]flatBenchEntry, []string) {
	entries := make(map[string]flatBenchEntry)
	var order []string
	add := func(e flatBenchEntry) {
		if _, exists := entries[e.key]; !exists {
			order = append(order, e.key)
		}
		entries[e.key] = e
	}
	for _, sc := range rep.Scenarios {
		if len(sc.Subcases) == 0 {
			add(flatBenchEntry{
				key:      sc.Name,
				scenario: sc.Name,
				skipped:  sc.Skipped,
				errors:   sc.Errors,
				summary:  sc.Summary,
				metrics:  sc.Metrics,
				latency:  sc.LatencyMs,
				ttfb:     sc.TTFBMs,
				jitter:   sc.JitterMs,
			})
			continue
		}
		for _, sub := range sc.Subcases {
			add(flatBenchEntry{
				key:      sc.Name + "/" + sub.Name,
				scenario: sc.Name,
				subcase:  sub.Name,
				skipped:  sc.Skipped || sub.Skipped,
				errors:   sub.Errors,
				summary:  sub.Summary,
				metrics:  sub.Metrics,
				latency:  sub.LatencyMs,
				ttfb:     sub.TTFBMs,
				jitter:   sub.JitterMs,
			})
		}
	}
	return entries, order
}

func compareFlatEntry(key string, b flatBenchEntry, hasB bool, h flatBenchEntry, hasH bool, thresholdPct float64) ComparisonRow {
	row := ComparisonRow{
		Key:        key,
		BaseErrors: b.errors,
		HeadErrors: h.errors,
	}
	if hasH {
		row.Scenario = h.scenario
		row.Subcase = h.subcase
	} else {
		row.Scenario = b.scenario
		row.Subcase = b.subcase
	}
	if !hasB {
		row.Status = "NEW"
		return row
	}
	if !hasH {
		row.Status = "REMOVED"
		return row
	}
	if b.skipped || h.skipped {
		row.Status = "SKIPPED"
		return row
	}

	var improved, regressed []string
	track := func(name string, d *MetricDelta) {
		if d == nil {
			return
		}
		if d.Regressed {
			regressed = append(regressed, fmt.Sprintf("%s %+.1f%%", name, d.DeltaPct))
		} else if d.Improved {
			improved = append(improved, fmt.Sprintf("%s %+.1f%%", name, d.DeltaPct))
		}
	}

	if h.errors > b.errors {
		regressed = append(regressed, fmt.Sprintf("errors %d->%d", b.errors, h.errors))
	} else if h.errors < b.errors {
		improved = append(improved, fmt.Sprintf("errors %d->%d", b.errors, h.errors))
	}

	row.TTFBp50Ms = diffLatencyP50(b.ttfb, h.ttfb, thresholdPct, 2.0)
	track("ttfb_p50", row.TTFBp50Ms)

	row.LatencyP50Ms = diffLatencyP50(b.latency, h.latency, thresholdPct, 2.0)
	track("lat_p50", row.LatencyP50Ms)

	row.LatencyP99Ms = diffLatencyP99(b.latency, h.latency, thresholdPct, 5.0)
	track("lat_p99", row.LatencyP99Ms)

	row.JitterP99Ms = diffLatencyP99(b.jitter, h.jitter, thresholdPct, 1.0)
	track("jitter_p99", row.JitterP99Ms)

	bJ20, okBJ20 := metricFloat(b.metrics, "jitter_over_20ms_pct")
	hJ20, okHJ20 := metricFloat(h.metrics, "jitter_over_20ms_pct")
	if okBJ20 || okHJ20 {
		row.JitterOver20Pct = diffLowerBetter(bJ20, okBJ20, hJ20, okHJ20, thresholdPct, 0.1)
		track("jitter>20ms%", row.JitterOver20Pct)
	}

	bUnd, okBUnd := metricFloat(b.metrics, "underrun_count")
	hUnd, okHUnd := metricFloat(h.metrics, "underrun_count")
	if okBUnd || okHUnd {
		row.UnderrunCount = diffLowerBetter(bUnd, okBUnd, hUnd, okHUnd, thresholdPct, 1.0)
		track("underruns", row.UnderrunCount)
	}

	row.AvgVCPU = diffLowerBetter(b.summary.AvgVCPU, b.summary.SampleCount > 0, h.summary.AvgVCPU, h.summary.SampleCount > 0, thresholdPct, 0.01)
	track("vcpu", row.AvgVCPU)

	row.AvgMemMiB = diffLowerBetter(b.summary.AvgMemMiB, b.summary.AvgMemMiB > 0, h.summary.AvgMemMiB, h.summary.AvgMemMiB > 0, thresholdPct, 2.0)
	track("mem", row.AvgMemMiB)

	row.PeakMemMiB = diffLowerBetter(b.summary.PeakMemMiB, b.summary.PeakMemMiB > 0, h.summary.PeakMemMiB, h.summary.PeakMemMiB > 0, thresholdPct, 3.0)
	track("peak_mem", row.PeakMemMiB)

	row.AvgFileMiB = diffLowerBetter(b.summary.AvgFileMiB, b.summary.CgroupAvailable, h.summary.AvgFileMiB, h.summary.CgroupAvailable, thresholdPct, 2.0)
	row.RailwayUSDMonth = diffLowerBetter(b.summary.RailwayEquivMonthlyUSD, b.summary.SampleCount > 0, h.summary.RailwayEquivMonthlyUSD, h.summary.SampleCount > 0, thresholdPct, 0.05)

	bPost, okBPost := metricFloat(b.metrics, "post_exit_cgroup_mem_mib")
	hPost, okHPost := metricFloat(h.metrics, "post_exit_cgroup_mem_mib")
	if okBPost && okHPost && (bPost > 0 || hPost > 0) {
		row.PostExitMemMiB = diffLowerBetter(bPost, true, hPost, true, thresholdPct, 2.0)
		track("post_exit_mem", row.PostExitMemMiB)
	}

	bVolB, okBVol := metricFloat(b.metrics, "volume_peak_bytes")
	hVolB, okHVol := metricFloat(h.metrics, "volume_peak_bytes")
	if okBVol && okHVol && (bVolB > 0 || hVolB > 0) {
		row.VolumePeakMiB = diffLowerBetter(bVolB/(1024*1024), true, hVolB/(1024*1024), true, thresholdPct, 0.5)
		track("volume_mib", row.VolumePeakMiB)
	}

	switch {
	case len(regressed) > 0 && len(improved) > 0:
		row.Status = "MIXED"
		row.Reasons = append(regressed, improved...)
	case len(regressed) > 0:
		row.Status = "REGRESSED"
		row.Reasons = regressed
	case len(improved) > 0:
		row.Status = "IMPROVED"
		row.Reasons = improved
	default:
		row.Status = "SAME"
	}
	return row
}

func diffLatencyP50(b, h *LatencySummary, thresholdPct, minAbsDelta float64) *MetricDelta {
	hasB := b != nil && b.Count > 0
	hasH := h != nil && h.Count > 0
	if !hasB && !hasH {
		return nil
	}
	var bv, hv float64
	if hasB {
		bv = b.P50Ms
	}
	if hasH {
		hv = h.P50Ms
	}
	return diffLowerBetter(bv, hasB, hv, hasH, thresholdPct, minAbsDelta)
}

func diffLatencyP99(b, h *LatencySummary, thresholdPct, minAbsDelta float64) *MetricDelta {
	hasB := b != nil && b.Count > 0
	hasH := h != nil && h.Count > 0
	if !hasB && !hasH {
		return nil
	}
	var bv, hv float64
	if hasB {
		bv = b.P99Ms
	}
	if hasH {
		hv = h.P99Ms
	}
	return diffLowerBetter(bv, hasB, hv, hasH, thresholdPct, minAbsDelta)
}

func diffLowerBetter(baseVal float64, hasBase bool, headVal float64, hasHead bool, thresholdPct, minAbsDelta float64) *MetricDelta {
	if !hasBase && !hasHead {
		return nil
	}
	d := &MetricDelta{
		Base:    round3(baseVal),
		Head:    round3(headVal),
		HasBase: hasBase,
		HasHead: hasHead,
	}
	if !hasBase || !hasHead {
		return d
	}
	delta := headVal - baseVal
	d.Delta = round3(delta)
	absDelta := math.Abs(delta)
	if baseVal > 0 {
		pct := (delta / baseVal) * 100.0
		d.DeltaPct = round3(pct)
		if absDelta >= minAbsDelta {
			if pct >= thresholdPct {
				d.Regressed = true
			} else if pct <= -thresholdPct {
				d.Improved = true
			}
		}
	} else if headVal > 0 && absDelta >= minAbsDelta {
		d.DeltaPct = 100.0
		d.Regressed = true
	}
	return d
}

// FormatComparisonMarkdown renders a concise, PR-ready UX + Cost A/B comparison table.
func FormatComparisonMarkdown(rep ComparisonReport) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "## voicett-bench A/B Comparison (`%s` -> `%s`)\n\n", rep.BaseLabel, rep.HeadLabel)
	fmt.Fprintf(&sb, "- Threshold: `±%.0f%%` | Improved: **%d** | Regressed: **%d** | Mixed: **%d**\n\n",
		rep.ThresholdPct, rep.ImprovedCount, rep.RegressedCount, rep.MixedCount)

	sb.WriteString("| Case | Status | TTFA / Lat p50 (ms) | Dropouts / Jitter p99 | Avg vCPU | Avg / Peak Mem (MiB) | Post-Exit / Vol (MiB) | RW Eq $/mo |\n")
	sb.WriteString("|---|---|---|---|---|---|---|---|\n")
	for _, r := range rep.Rows {
		uxLat := formatDualDelta(r.TTFBp50Ms, r.LatencyP50Ms, "%.1f")
		uxJitter := formatDropoutAndJitter(r.UnderrunCount, r.JitterP99Ms, r.JitterOver20Pct)
		vcpu := formatSingleDelta(r.AvgVCPU, "%.3f")
		mem := formatMemDelta(r.AvgMemMiB, r.PeakMemMiB)
		postOrVol := formatPostAndVol(r.PostExitMemMiB, r.VolumePeakMiB)
		rwEq := formatSingleDelta(r.RailwayUSDMonth, "%.2f")
		fmt.Fprintf(&sb, "| `%s` | %s | %s | %s | %s | %s | %s | %s |\n",
			r.Key, r.Status, uxLat, uxJitter, vcpu, mem, postOrVol, rwEq)
	}

	if rep.BaseRunCost != nil || rep.HeadRunCost != nil {
		sb.WriteString("\n### Benchmark Run Cost (Estimated from cgroup v2 & Railway unit prices)\n\n")
		sb.WriteString("| Run | Window (UTC) | Wall | vCPU-sec | Mem GB-sec | Peak Mem | Scratch Vol Before->After | Est. USD |\n")
		sb.WriteString("|---|---|---|---|---|---|---|---|\n")
		writeCostRow := func(label string, c *RunCostSummary) {
			if c == nil {
				return
			}
			fmt.Fprintf(&sb, "| `%s` | %s .. %s | %.1fs | %.2f | %.2f | %.1f MiB | %d -> %d B | $%.6f |\n",
				label, c.StartedAtUTC, c.EndedAtUTC, c.WallDurationSec, c.TotalVCPUSeconds,
				c.TotalMemGBSeconds, c.PeakMemMiB, c.ScratchDirBytesBefore, c.ScratchDirBytesAfter, c.EstimatedTotalUSD)
		}
		writeCostRow(rep.BaseLabel, rep.BaseRunCost)
		writeCostRow(rep.HeadLabel, rep.HeadRunCost)
		fmt.Fprintf(&sb, "\n- Combined estimated compute cost: **$%.6f USD**\n", rep.CombinedCostUSD)
	}
	return sb.String()
}

func formatSingleDelta(d *MetricDelta, numFmt string) string {
	if d == nil || (!d.HasBase && !d.HasHead) {
		return "-"
	}
	if !d.HasBase {
		return fmt.Sprintf("n/a -> "+numFmt, d.Head)
	}
	if !d.HasHead {
		return fmt.Sprintf(numFmt+" -> n/a", d.Base)
	}
	return fmt.Sprintf(numFmt+" -> "+numFmt+" (%+.1f%%)", d.Base, d.Head, d.DeltaPct)
}

func formatDualDelta(primary, secondary *MetricDelta, numFmt string) string {
	switch {
	case primary != nil && secondary != nil:
		return "TTFB " + formatSingleDelta(primary, numFmt) + "<br>Lat " + formatSingleDelta(secondary, numFmt)
	case primary != nil:
		return "TTFB " + formatSingleDelta(primary, numFmt)
	case secondary != nil:
		return formatSingleDelta(secondary, numFmt)
	default:
		return "-"
	}
}

func formatDropoutAndJitter(underruns, p99, over20 *MetricDelta) string {
	var parts []string
	if underruns != nil && (underruns.HasBase || underruns.HasHead) {
		parts = append(parts, fmt.Sprintf("drop %.0f->%.0f", underruns.Base, underruns.Head))
	}
	switch {
	case p99 != nil && over20 != nil:
		parts = append(parts, fmt.Sprintf("%.2f->%.2fms / %.2f->%.2f%%", p99.Base, p99.Head, over20.Base, over20.Head))
	case p99 != nil:
		parts = append(parts, formatSingleDelta(p99, "%.2f")+"ms")
	case over20 != nil:
		parts = append(parts, formatSingleDelta(over20, "%.2f")+"%")
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, "<br>")
}

func formatPostAndVol(postExit, volPeak *MetricDelta) string {
	var parts []string
	if postExit != nil {
		parts = append(parts, "mem "+formatSingleDelta(postExit, "%.1f"))
	}
	if volPeak != nil {
		parts = append(parts, "vol "+formatSingleDelta(volPeak, "%.1f"))
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, "<br>")
}

func formatMemDelta(avg, peak *MetricDelta) string {
	if avg == nil && peak == nil {
		return "-"
	}
	if avg != nil && peak != nil && avg.HasBase && avg.HasHead && peak.HasBase && peak.HasHead {
		return fmt.Sprintf("%.1f->%.1f (%+.1f%%) / pk %.1f->%.1f", avg.Base, avg.Head, avg.DeltaPct, peak.Base, peak.Head)
	}
	if avg != nil {
		return formatSingleDelta(avg, "%.1f")
	}
	return "pk " + formatSingleDelta(peak, "%.1f")
}
