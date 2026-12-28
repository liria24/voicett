package bench

import (
	"fmt"
	"math"
	"strings"
)

// MeasuredCoefficients holds empirical performance coefficients extracted from SuiteReport.
// Missing fields gracefully fall back to documented conservative estimates and are flagged in Sources.
type MeasuredCoefficients struct {
	VoicevoxVCPUPerAudioSec float64           `json:"voicevox_vcpu_per_audio_sec"`
	VoicevoxWorkerRAMGB     float64           `json:"voicevox_worker_ram_gb"`
	ChibiVCPUPerAudioSec    float64           `json:"chibi_vcpu_per_audio_sec"`
	ChibiWorkerRAMGB        float64           `json:"chibi_worker_ram_gb"`
	OjtVCPUPerAudioSec      float64           `json:"ojt_vcpu_per_audio_sec"`
	OjtWorkerRAMGB          float64           `json:"ojt_worker_ram_gb"`
	GWCurrentVCPUPer10kEPS  float64           `json:"gw_current_vcpu_per_10k_eps"`
	GWPrefiltVCPUPer10kEPS  float64           `json:"gw_prefilter_vcpu_per_10k_eps"`
	VoiceVCPUPer100SpeakVC  float64           `json:"voice_vcpu_per_100_speak_vc"`
	VoiceRAMMiBPer100VC     float64           `json:"voice_ram_mib_per_100_vc"`
	GoGCShareOnGateway      float64           `json:"go_gc_share_on_gateway"`
	GoGCShareOnVoice        float64           `json:"go_gc_share_on_voice"`
	IdleBaselineMemMiB      float64           `json:"idle_baseline_mem_mib"`
	CalibCPUFactor          float64           `json:"calib_cpu_factor"`
	CalibMemFactor          float64           `json:"calib_mem_factor"`
	Sources                 map[string]string `json:"sources"`
}

// TierProjection compares monthly cost across Go (current), Go (optimized B1/B4/B8), and Rust (lower bound).
type TierProjection struct {
	TierName          string  `json:"tier_name"`
	Guilds            int     `json:"guilds"`
	Shards            int     `json:"shards"`
	AvgVCs            int     `json:"avg_vcs"`
	PeakVCs           int     `json:"peak_vcs"`
	CacheHitRate      float64 `json:"cache_hit_rate"`
	TTSNativeVCPU     float64 `json:"tts_native_vcpu"`
	TTSNativeRAMGB    float64 `json:"tts_native_ram_gb"`
	EgressGB          float64 `json:"egress_gb"`
	RailwayGoCurrent  float64 `json:"railway_go_current_usd"`
	RailwayGoTuned    float64 `json:"railway_go_tuned_usd"`
	RailwayRustLower  float64 `json:"railway_rust_lower_usd"`
	RailwayRustDelta  float64 `json:"railway_rust_delta_usd"`
	RailwayRustPct    float64 `json:"railway_rust_pct"`
	VPSGoCurrent      float64 `json:"vps_go_current_usd"`
	VPSGoTuned        float64 `json:"vps_go_tuned_usd"`
	VPSRustLower      float64 `json:"vps_rust_lower_usd"`
	VPSRustDelta      float64 `json:"vps_rust_delta_usd"`
	VPSRustPct        float64 `json:"vps_rust_pct"`
}

// ProjectionReport packages extracted coefficients and large-scale tier projections.
type ProjectionReport struct {
	Coefficients MeasuredCoefficients `json:"coefficients"`
	Projections  []TierProjection     `json:"projections"`
}

// ExtractCoefficients pulls empirical resource coefficients from a SuiteReport.
func ExtractCoefficients(rep SuiteReport, calibCPU, calibMem float64) MeasuredCoefficients {
	if calibCPU <= 0 {
		calibCPU = 1.0
	}
	if calibMem <= 0 {
		calibMem = 1.0
	}
	c := MeasuredCoefficients{
		VoicevoxVCPUPerAudioSec: 0.55,
		VoicevoxWorkerRAMGB:     0.85,
		ChibiVCPUPerAudioSec:    0.22,
		ChibiWorkerRAMGB:        0.25,
		OjtVCPUPerAudioSec:      0.03,
		OjtWorkerRAMGB:          0.12,
		GWCurrentVCPUPer10kEPS:  0.80,
		GWPrefiltVCPUPer10kEPS:  0.30,
		VoiceVCPUPer100SpeakVC:  0.09,
		VoiceRAMMiBPer100VC:     60.0,
		GoGCShareOnGateway:      0.20,
		GoGCShareOnVoice:        0.10,
		IdleBaselineMemMiB:      45.0,
		CalibCPUFactor:          calibCPU,
		CalibMemFactor:          calibMem,
		Sources:                 make(map[string]string),
	}

	setFallback := func(k string) {
		if _, ok := c.Sources[k]; !ok {
			c.Sources[k] = "fallback_estimate"
		}
	}

	for _, sc := range rep.Scenarios {
		switch sc.Name {
		case "idle":
			if !sc.Skipped && sc.Summary.AvgMemMiB > 0 {
				c.IdleBaselineMemMiB = round3(sc.Summary.AvgMemMiB * calibMem)
				c.Sources["idle_baseline_mem_mib"] = "measured:idle"
			}
		case "tts-matrix":
			for _, sub := range sc.Subcases {
				if sub.Skipped || sub.Errors > 0 {
					continue
				}
				vcpuPerAud, ok := metricFloat(sub.Metrics, "vcpu_sec_per_audio_sec")
				if !ok || vcpuPerAud <= 0 {
					continue
				}
				switch {
				case strings.HasPrefix(sub.Name, "voicevox_c"):
					// Prefer c2 (production default concurrency) if present, else take latest valid.
					if sub.Name == "voicevox_c2" || c.Sources["voicevox_vcpu_per_audio_sec"] == "" {
						c.VoicevoxVCPUPerAudioSec = round3(vcpuPerAud * calibCPU)
						c.Sources["voicevox_vcpu_per_audio_sec"] = "measured:" + sub.Name
						if ch, ok := sub.Summary.ChildByComm["voicevox-go"]; ok && ch.PeakPSSMiB > 0 {
							c.VoicevoxWorkerRAMGB = round3(max(ch.PeakPSSMiB, sub.Summary.PeakMemMiB-c.IdleBaselineMemMiB) * calibMem / 1024.0)
							c.Sources["voicevox_worker_ram_gb"] = "measured:" + sub.Name
						} else if sub.Summary.PeakMemMiB > 0 {
							c.VoicevoxWorkerRAMGB = round3(sub.Summary.PeakMemMiB * calibMem / 1024.0)
							c.Sources["voicevox_worker_ram_gb"] = "measured:" + sub.Name
						}
					}
				case strings.HasPrefix(sub.Name, "chibi_c"):
					if sub.Name == "chibi_c2" || c.Sources["chibi_vcpu_per_audio_sec"] == "" {
						c.ChibiVCPUPerAudioSec = round3(vcpuPerAud * calibCPU)
						c.Sources["chibi_vcpu_per_audio_sec"] = "measured:" + sub.Name
						if ch, ok := sub.Summary.ChildByComm["chibi-worker"]; ok && ch.PeakPSSMiB > 0 {
							c.ChibiWorkerRAMGB = round3(ch.PeakPSSMiB * calibMem / 1024.0)
							c.Sources["chibi_worker_ram_gb"] = "measured:" + sub.Name
						}
					}
				case strings.HasPrefix(sub.Name, "openjtalk_c"):
					if sub.Name == "openjtalk_c2" || c.Sources["ojt_vcpu_per_audio_sec"] == "" {
						c.OjtVCPUPerAudioSec = round3(vcpuPerAud * calibCPU)
						c.Sources["ojt_vcpu_per_audio_sec"] = "measured:" + sub.Name
						if ch, ok := sub.Summary.ChildByComm["ojt-worker"]; ok && ch.PeakPSSMiB > 0 {
							c.OjtWorkerRAMGB = round3(ch.PeakPSSMiB * calibMem / 1024.0)
							c.Sources["ojt_worker_ram_gb"] = "measured:" + sub.Name
						}
					}
				}
			}
		case "gateway-storm":
			for _, sub := range sc.Subcases {
				if sub.Skipped || sub.Errors > 0 {
					continue
				}
				v10k, ok := metricFloat(sub.Metrics, "vcpu_per_10k_events_sec")
				if !ok || v10k <= 0 {
					continue
				}
				if strings.HasPrefix(sub.Name, "current_") {
					c.GWCurrentVCPUPer10kEPS = round3(v10k * calibCPU)
					c.Sources["gw_current_vcpu_per_10k_eps"] = "measured:" + sub.Name
					if gcPct, ok := metricFloat(sub.Metrics, "go_gc_cpu_share_pct"); ok && gcPct >= 0 {
						c.GoGCShareOnGateway = round3(gcPct / 100.0)
					}
				} else if strings.HasPrefix(sub.Name, "earlydrop_") || strings.HasPrefix(sub.Name, "prefilter_") {
					c.GWPrefiltVCPUPer10kEPS = round3(v10k * calibCPU)
					c.Sources["gw_prefilter_vcpu_per_10k_eps"] = "measured:" + sub.Name
				} else if strings.HasPrefix(sub.Name, "rawscan_") {
					// Record rawscan if it beats earlydrop/prefilter (zero-copy pre-unmarshal path).
					if v10k*calibCPU < c.GWPrefiltVCPUPer10kEPS || c.Sources["gw_prefilter_vcpu_per_10k_eps"] == "" {
						c.GWPrefiltVCPUPer10kEPS = round3(v10k * calibCPU)
						c.Sources["gw_prefilter_vcpu_per_10k_eps"] = "measured:" + sub.Name
					}
				}
			}
		case "voice-fanout":
			for _, sub := range sc.Subcases {
				if sub.Skipped {
					continue
				}
				v100, ok := metricFloat(sub.Metrics, "vcpu_per_100_speaking_vc")
				if !ok || v100 <= 0 {
					continue
				}
				// Use the highest VC count subcase for steady-state marginal slope.
				c.VoiceVCPUPer100SpeakVC = round3(v100 * calibCPU)
				c.Sources["voice_vcpu_per_100_speak_vc"] = "measured:" + sub.Name
				if m100, ok := metricFloat(sub.Metrics, "mem_mib_per_100_vc"); ok && m100 > 0 {
					c.VoiceRAMMiBPer100VC = round3(m100 * calibMem)
					c.Sources["voice_ram_mib_per_100_vc"] = "measured:" + sub.Name
				}
				if gcPct, ok := metricFloat(sub.Metrics, "go_gc_cpu_share_pct"); ok && gcPct >= 0 {
					c.GoGCShareOnVoice = round3(gcPct / 100.0)
				}
			}
		}
	}

	for _, k := range []string{
		"voicevox_vcpu_per_audio_sec", "voicevox_worker_ram_gb",
		"chibi_vcpu_per_audio_sec", "chibi_worker_ram_gb",
		"ojt_vcpu_per_audio_sec", "ojt_worker_ram_gb",
		"gw_current_vcpu_per_10k_eps", "gw_prefilter_vcpu_per_10k_eps",
		"voice_vcpu_per_100_speak_vc", "voice_ram_mib_per_100_vc",
		"idle_baseline_mem_mib",
	} {
		setFallback(k)
	}
	return c
}

// BuildProjections extrapolates measured coefficients across 2k / 20k / 100k guild tiers.
func BuildProjections(c MeasuredCoefficients) ProjectionReport {
	type tierSpec struct {
		name      string
		guilds    int
		avgVCs    int
		peakVCs   int
		hitRate   float64
		dbCostUSD float64
	}
	tiers := []tierSpec{
		{"Mid-Scale (2k guilds)", 2000, 40, 100, 0.25, 0.30},
		{"Large-Scale (20k guilds)", 20000, 400, 1000, 0.35, 50.0},
		{"Mega-Scale (100k guilds)", 100000, 2000, 5000, 0.45, 200.0},
	}

	// Standard Japanese TTS bot mix (70% VOICEVOX / 20% Chibi / 10% Open JTalk), 20% speaking duty, 0.08 msg/guild/s.
	const (
		vvShare      = 0.70
		chibiShare   = 0.20
		ojtShare     = 0.10
		dutyCycle    = 0.20
		msgPerGuildS = 0.08
		vpsVCPUEff   = 4.5 * 2.0 // $4.5/vCPU-mo with 2x peak provisioning
		vpsRAMEff    = 1.5 * 1.3 // $1.5/GB-mo with 1.3x headroom
		vpsEgress    = 0.01
	)

	out := make([]TierProjection, 0, len(tiers))
	for _, t := range tiers {
		shards := max(1, (t.guilds+1999)/2000)
		botNodes := max(1, (shards+9)/10)
		avgSpeak := float64(t.avgVCs) * dutyCycle
		synthRate := avgSpeak * (1.0 - t.hitRate)

		vvVCPU := synthRate * vvShare * c.VoicevoxVCPUPerAudioSec
		chibiVCPU := synthRate * chibiShare * c.ChibiVCPUPerAudioSec
		ojtVCPU := synthRate * ojtShare * c.OjtVCPUPerAudioSec
		ttsNativeVCPU := vvVCPU + chibiVCPU + ojtVCPU

		vvWorkers := math.Max(1.0, vvVCPU/1.6)
		chibiWorkers := math.Max(1.0, chibiVCPU/1.6)
		ojtWorkers := math.Max(1.0, ojtVCPU/1.6)
		totalWorkers := vvWorkers + chibiWorkers + ojtWorkers
		ttsNativeRAMGB := vvWorkers*max(c.VoicevoxWorkerRAMGB, 0.4) +
			chibiWorkers*max(c.ChibiWorkerRAMGB, 0.1) +
			ojtWorkers*max(c.OjtWorkerRAMGB, 0.06)

		// Network egress (48 kbps speaking = 6 KB/s).
		voiceEgressGB := avgSpeak * 6.0 * 2592000.0 / (1024.0 * 1024.0)
		totalEgressGB := voiceEgressGB*1.05 + (float64(t.guilds)/1000.0)*0.5

		gwEventsSec := float64(t.guilds) * msgPerGuildS * 1.2
		gwGoCurrVCPU := (gwEventsSec / 10000.0) * c.GWCurrentVCPUPer10kEPS
		gwGoTunedVCPU := (gwEventsSec / 10000.0) * min(c.GWPrefiltVCPUPer10kEPS, c.GWCurrentVCPUPer10kEPS)
		// Rust lower bound: eliminates measured Go GC share and achieves ~35% of Go prefilter CPU via zero-copy simd-json.
		gwRustLowerVCPU := gwGoTunedVCPU * (1.0 - clamp01(c.GoGCShareOnGateway)) * 0.35

		voiceGoVCPU := (avgSpeak / 100.0) * c.VoiceVCPUPer100SpeakVC
		// Rust lower bound: retains native libdave + kernel UDP (~25%) while eliminating Go GC + CGO transition overhead.
		voiceRustLowerVCPU := voiceGoVCPU * (0.25 + 0.15*(1.0-clamp01(c.GoGCShareOnVoice)))

		// Worker wrappers: Go ~3% CPU / 35 MiB vs Rust ~0.5% CPU / 8 MiB.
		goWrapVCPU := ttsNativeVCPU * 0.03
		rsWrapVCPU := ttsNativeVCPU * 0.005
		goWrapRAMGB := totalWorkers * 0.035
		rsWrapRAMGB := totalWorkers * 0.008

		// Bot RAM: base per node + per-shard buffer + per-guild meta + active VCs.
		vcRAMGoGB := (float64(t.avgVCs) / 100.0) * (c.VoiceRAMMiBPer100VC / 1024.0)
		// C++ libdave state (~25 MiB per 100 VCs with multi-peer MLS, capped at 75% of measured VC RAM) is language-invariant.
		vcNativeRAMGB := min((float64(t.avgVCs)*0.25)/1024.0, vcRAMGoGB*0.75)
		vcRAMRustGB := vcNativeRAMGB + max(0, vcRAMGoGB-vcNativeRAMGB)*0.25

		goBotRAMGB := (float64(botNodes)*c.IdleBaselineMemMiB + float64(shards)*15.0 + float64(t.guilds)*0.0032)/1024.0 + vcRAMGoGB
		rsBotRAMGB := (float64(botNodes)*8.0 + float64(shards)*2.5 + float64(t.guilds)*0.0010)/1024.0 + vcRAMRustGB

		calcRailway := func(vcpu, ramGB float64) float64 {
			return vcpu*RailwayMonthlyUSDPerVCPU + ramGB*RailwayMonthlyUSDPerGB + totalEgressGB*RailwayMonthlyUSDPerEgress + t.dbCostUSD
		}
		calcVPS := func(vcpu, ramGB float64) float64 {
			return vcpu*vpsVCPUEff + ramGB*vpsRAMEff + totalEgressGB*vpsEgress + t.dbCostUSD
		}

		goCurrVCPU := ttsNativeVCPU + goWrapVCPU + gwGoCurrVCPU + voiceGoVCPU
		goTunedVCPU := ttsNativeVCPU + goWrapVCPU + gwGoTunedVCPU + voiceGoVCPU
		rsLowerVCPU := ttsNativeVCPU + rsWrapVCPU + gwRustLowerVCPU + voiceRustLowerVCPU

		goRAM := ttsNativeRAMGB + goWrapRAMGB + goBotRAMGB
		rsRAM := ttsNativeRAMGB + rsWrapRAMGB + rsBotRAMGB

		rwGoCurr := calcRailway(goCurrVCPU, goRAM)
		rwGoTuned := calcRailway(goTunedVCPU, goRAM)
		rwRust := calcRailway(rsLowerVCPU, rsRAM)
		rwDelta := rwGoCurr - rwRust

		vpsGoCurr := calcVPS(goCurrVCPU, goRAM)
		vpsGoTuned := calcVPS(goTunedVCPU, goRAM)
		vpsRust := calcVPS(rsLowerVCPU, rsRAM)
		vpsDelta := vpsGoCurr - vpsRust

		out = append(out, TierProjection{
			TierName:         t.name,
			Guilds:           t.guilds,
			Shards:           shards,
			AvgVCs:           t.avgVCs,
			PeakVCs:          t.peakVCs,
			CacheHitRate:     t.hitRate,
			TTSNativeVCPU:    round3(ttsNativeVCPU),
			TTSNativeRAMGB:   round3(ttsNativeRAMGB),
			EgressGB:         round3(totalEgressGB),
			RailwayGoCurrent: round2(rwGoCurr),
			RailwayGoTuned:   round2(rwGoTuned),
			RailwayRustLower: round2(rwRust),
			RailwayRustDelta: round2(rwDelta),
			RailwayRustPct:   round2((rwDelta / max(rwGoCurr, 1e-6)) * 100.0),
			VPSGoCurrent:     round2(vpsGoCurr),
			VPSGoTuned:       round2(vpsGoTuned),
			VPSRustLower:     round2(vpsRust),
			VPSRustDelta:     round2(vpsDelta),
			VPSRustPct:       round2((vpsDelta / max(vpsGoCurr, 1e-6)) * 100.0),
		})
	}
	return ProjectionReport{
		Coefficients: c,
		Projections:  out,
	}
}

// FormatProjectionMarkdown renders the empirical coefficients and tier table as Markdown.
func FormatProjectionMarkdown(pr ProjectionReport) string {
	c := pr.Coefficients
	var b strings.Builder
	b.WriteString("## Empirical Coefficients\n\n")
	b.WriteString("| Metric | Value | Source |\n| --- | ---: | --- |\n")
	fmt.Fprintf(&b, "| VOICEVOX vCPU·s / audio·s | %.3f | `%s` |\n", c.VoicevoxVCPUPerAudioSec, c.Sources["voicevox_vcpu_per_audio_sec"])
	fmt.Fprintf(&b, "| VOICEVOX Worker RAM (GB) | %.3f | `%s` |\n", c.VoicevoxWorkerRAMGB, c.Sources["voicevox_worker_ram_gb"])
	fmt.Fprintf(&b, "| Chibi-TTS vCPU·s / audio·s | %.3f | `%s` |\n", c.ChibiVCPUPerAudioSec, c.Sources["chibi_vcpu_per_audio_sec"])
	fmt.Fprintf(&b, "| Open JTalk vCPU·s / audio·s | %.3f | `%s` |\n", c.OjtVCPUPerAudioSec, c.Sources["ojt_vcpu_per_audio_sec"])
	fmt.Fprintf(&b, "| Gateway Current (vCPU / 10k ev/s) | %.3f | `%s` |\n", c.GWCurrentVCPUPer10kEPS, c.Sources["gw_current_vcpu_per_10k_eps"])
	fmt.Fprintf(&b, "| Gateway Prefilter (vCPU / 10k ev/s) | %.3f | `%s` |\n", c.GWPrefiltVCPUPer10kEPS, c.Sources["gw_prefilter_vcpu_per_10k_eps"])
	fmt.Fprintf(&b, "| Voice Fanout (vCPU / 100 speak VC) | %.3f | `%s` |\n", c.VoiceVCPUPer100SpeakVC, c.Sources["voice_vcpu_per_100_speak_vc"])
	fmt.Fprintf(&b, "| Voice Fanout RAM (MiB / 100 VC) | %.1f | `%s` |\n", c.VoiceRAMMiBPer100VC, c.Sources["voice_ram_mib_per_100_vc"])
	fmt.Fprintf(&b, "| Idle Baseline Mem (MiB) | %.1f | `%s` |\n", c.IdleBaselineMemMiB, c.Sources["idle_baseline_mem_mib"])
	fmt.Fprintf(&b, "| Calibration (CPU / Mem) | %.2fx / %.2fx | railway metrics |\n\n", c.CalibCPUFactor, c.CalibMemFactor)

	b.WriteString("## Large-Scale Monthly Cost Projection\n\n")
	b.WriteString("| Tier | Hosting | Go Current | Go Tuned | Rust Lower Bound | Delta (Rust vs Current) |\n")
	b.WriteString("| --- | --- | ---: | ---: | ---: | ---: |\n")
	for _, p := range pr.Projections {
		fmt.Fprintf(&b, "| %s | Railway | $%.2f | $%.2f | $%.2f | -$%.2f (-%.1f%%) |\n",
			p.TierName, p.RailwayGoCurrent, p.RailwayGoTuned, p.RailwayRustLower, p.RailwayRustDelta, p.RailwayRustPct)
		fmt.Fprintf(&b, "| %s | VPS | $%.2f | $%.2f | $%.2f | -$%.2f (-%.1f%%) |\n",
			p.TierName, p.VPSGoCurrent, p.VPSGoTuned, p.VPSRustLower, p.VPSRustDelta, p.VPSRustPct)
	}
	return b.String()
}

func metricFloat(m map[string]any, key string) (float64, bool) {
	if m == nil {
		return 0, false
	}
	v, ok := m[key]
	if !ok {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func round2(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*100) / 100
}
