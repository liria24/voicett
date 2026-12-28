package bench

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/bot"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

const (
	prewarmBenchCycles   = 3
	prewarmBenchLeadTime = 1500 * time.Millisecond
)

// RunPrewarm benchmarks predictive speaker prewarming and feature-flag fast-path overhead:
//  1. join_cold_baseline vs join_predict_prewarm (muted frequent VOICEVOX listener when unmuted caller uses OJT)
//  2. typing_cold_baseline vs typing_prewarm (prewarm.typing flag 0% vs enabled with 1.5s typing lead)
//  3. queue_switch_baseline vs queue_next_prewarm (N+1 speaker VVM switch lookahead when a second VVM is available)
//  4. typing_storm_flag_off_*eps (unconnected TYPING_START storm at default 0% verifying lock-free drop)
func RunPrewarm(ctx context.Context, opts Options) (res ScenarioResult) {
	dur := opts.Duration
	if dur <= 0 {
		dur = 10 * time.Second
	}
	res = ScenarioResult{
		Name: "prewarm",
		Params: map[string]any{
			"cycles":       prewarmBenchCycles,
			"lead_time_ms": prewarmBenchLeadTime.Milliseconds(),
			"duration_sec": dur.Seconds(),
		},
	}

	overall := StartResourceSampler(opts.SampleInterval)
	defer func() {
		res.Summary = overall.Stop()
	}()

	// 1-3. Real VOICEVOX prewarm latency & slot-hit comparisons (skipped gracefully when voicevox-go binary is absent).
	if !opts.SkipVoicevox {
		pwOpts := opts
		pwOpts.EnableJoinPrewarm = true

		for _, mode := range []string{"join_cold_baseline", "join_predict_prewarm"} {
			if ctx.Err() != nil {
				break
			}
			sc := runPrewarmJoinSubcase(ctx, pwOpts, mode)
			res.Subcases = append(res.Subcases, sc)
			res.Errors += sc.Errors
		}

		for _, mode := range []string{"typing_cold_baseline", "typing_prewarm"} {
			if ctx.Err() != nil {
				break
			}
			sc := runPrewarmTypingSubcase(ctx, pwOpts, mode)
			res.Subcases = append(res.Subcases, sc)
			res.Errors += sc.Errors
		}

		// Share a scratch lazy VVM cache across queue_switch baseline & prewarm so network download
		// happens once during seeding and measured cycles strictly compare local disk VVM load vs slot hit.
		sharedLazyDir := filepath.Join(opts.DataDir, "prewarm-vvm-cache")
		_ = os.MkdirAll(sharedLazyDir, 0o755)
		defer func() { _ = os.RemoveAll(sharedLazyDir) }()
		qOpts := pwOpts
		qOpts.VoicevoxLazyCacheDir = sharedLazyDir
		for _, mode := range []string{"queue_switch_baseline", "queue_next_prewarm"} {
			if ctx.Err() != nil {
				break
			}
			sc := runPrewarmQueueSwitchSubcase(ctx, qOpts, mode)
			res.Subcases = append(res.Subcases, sc)
			res.Errors += sc.Errors
		}
	}

	// 4. High-rate unconnected TYPING_START storm with prewarm.typing at default 0% (offline-capable).
	rates := opts.GatewayRates
	if len(rates) == 0 {
		rates = []int{5000, 15000}
	}
	for _, rate := range rates {
		if ctx.Err() != nil {
			break
		}
		if rate < 5000 && len(rates) > 1 {
			continue
		}
		sc := runTypingStormFlagOffSubcase(ctx, opts, fmt.Sprintf("typing_storm_flag_off_%deps", rate), rate, dur)
		res.Subcases = append(res.Subcases, sc)
		res.Errors += sc.Errors
	}

	return res
}

func runPrewarmJoinSubcase(ctx context.Context, opts Options, mode string) SubcaseResult {
	sc := SubcaseResult{
		Name:   mode,
		Params: map[string]any{"mode": mode, "cycles": prewarmBenchCycles, "lead_time_ms": prewarmBenchLeadTime.Milliseconds()},
	}

	var (
		ttfbsMs      []float64
		totalsMs     []float64
		totalLoadMs  int64
		totalVVMLoad int64
		prewarmHits  int64
		prewarmAtt   int64
		errCount     int
	)

	sampler := StartResourceSampler(opts.SampleInterval)
	for cycle := 0; cycle < prewarmBenchCycles; cycle++ {
		if ctx.Err() != nil {
			break
		}
		rt, err := openBenchRuntime(ctx, opts.DataDir, fmt.Sprintf("%s_c%d", mode, cycle), opts, 1)
		if err != nil {
			errCount++
			continue
		}
		if rt.bot.VoicevoxSupervisor() == nil || !fileExists(rt.voicevoxBin) {
			rt.cleanup()
			sc.Skipped = true
			sc.SkipNote = "voicevox-go binary not found"
			sc.Summary = sampler.Stop()
			return sc
		}

		guildID := snowflake.ID(710001 + cycle)
		vcID := snowflake.ID(720001 + cycle)
		tcID := snowflake.ID(730001 + cycle)
		callerID := snowflake.ID(740001)   // unmuted caller using Open JTalk
		listenerID := snowflake.ID(740002) // muted frequent TTS user using VOICEVOX style 3 (0.vvm)

		_ = rt.store.UpsertGuildSettings(ctx, store.GuildSettings{
			GuildID:         guildID.String(),
			DefaultProvider: speech.ProviderOpenJTalk,
			DefaultVoiceID:  speech.DefaultOpenJTalkVoiceID,
			StyleID:         speech.DefaultStyleID,
			SpeedScale:      1.0,
			VolumePercent:   100,
			MaxChars:        100,
		})
		_ = rt.store.UpsertUserPref(ctx, store.UserPref{
			GuildID: guildID.String(), UserID: callerID.String(),
			Provider: speech.ProviderOpenJTalk, VoiceID: speech.DefaultOpenJTalkVoiceID, SpeedScale: 1.0,
		})
		_ = rt.store.UpsertUserPref(ctx, store.UserPref{
			GuildID: guildID.String(), UserID: listenerID.String(),
			Provider: speech.ProviderVoicevox, StyleID: speech.DefaultStyleID, SpeedScale: 1.0,
		})
		// Seed EWMA speaker history for muted listener.
		for i := 0; i < 4; i++ {
			rt.bot.BenchRecordSpeakerUsage(guildID.String(), listenerID.String())
		}

		rt.bot.Pipeline().SetVoiceManager(noopVoiceMgr{}, snowflake.ID(1))
		ready := make(chan error, 1)
		_ = rt.bot.Pipeline().Join(ctx, guildID, vcID, tcID, map[snowflake.ID]struct{}{callerID: {}, listenerID: {}}, func(e error) { ready <- e })
		<-ready

		if mode == "join_predict_prewarm" {
			rt.bot.BenchTriggerJoinPrewarm(guildID, callerID, []bot.BenchMemberVoiceState{
				{UserID: callerID, SelfMute: false},
				{UserID: listenerID, SelfMute: true},
			})
		} else {
			rt.bot.BenchTriggerCallerOnlyJoinPrewarm(guildID, callerID)
		}

		// Simulate realistic gap between /join and first muted user utterance.
		select {
		case <-time.After(prewarmBenchLeadTime):
		case <-ctx.Done():
			rt.cleanup()
			break
		}

		req := speech.SynthesisRequest{
			Provider:      speech.ProviderVoicevox,
			StyleID:       speech.DefaultStyleID,
			SpeedScale:    1.0,
			VolumePercent: 100,
			Text:          fmt.Sprintf("予測プレウォームの初回発話テストです、%d", cycle+1),
		}
		rt.bot.BenchObserveSynthesis(guildID, req)
		t0 := time.Now()
		st, _, sErr := rt.bot.Router().SynthesizeStream(ctx, req)
		if sErr != nil {
			errCount++
		} else {
			frames, ttfbMs, dErr := drainOpusStream(ctx, st, t0)
			st.Close()
			totalMs := float64(time.Since(t0).Microseconds()) / 1000.0
			if dErr != nil || frames == 0 {
				errCount++
			} else {
				ttfbsMs = append(ttfbsMs, ttfbMs)
				totalsMs = append(totalsMs, totalMs)
			}
		}

		if snap, sErr := rt.bot.TelemetrySnapshot(ctx); sErr == nil {
			totalVVMLoad += snap.CurrentWindow.VVMLoads
			if vv, ok := snap.CurrentWindow.Providers[speech.ProviderVoicevox]; ok {
				totalLoadMs += vv.LoadMsSum
			}
			if pw := snap.CurrentWindow.Prewarm; pw != nil {
				prewarmAtt += pw.Attempts
				prewarmHits += pw.Hits
			}
		}
		rt.cleanup()
	}

	sc.Summary = sampler.Stop()
	sc.Errors = errCount
	if len(ttfbsMs) > 0 {
		ttfbSum := SummarizeLatencies(ttfbsMs)
		sc.TTFBMs = &ttfbSum
	}
	if len(totalsMs) > 0 {
		totSum := SummarizeLatencies(totalsMs)
		sc.LatencyMs = &totSum
	}
	sc.Metrics = map[string]any{
		"ttfb_p50_ms":      round3(SummarizeLatencies(ttfbsMs).P50Ms),
		"ttfb_mean_ms":     round3(SummarizeLatencies(ttfbsMs).MeanMs),
		"total_p50_ms":     round3(SummarizeLatencies(totalsMs).P50Ms),
		"vvm_loads":        totalVVMLoad,
		"vvm_load_ms_sum":  totalLoadMs,
		"prewarm_attempts": prewarmAtt,
		"prewarm_hits":     prewarmHits,
	}
	return sc
}

func runPrewarmTypingSubcase(ctx context.Context, opts Options, mode string) SubcaseResult {
	sc := SubcaseResult{
		Name:   mode,
		Params: map[string]any{"mode": mode, "cycles": prewarmBenchCycles, "lead_time_ms": prewarmBenchLeadTime.Milliseconds()},
	}

	var (
		ttfbsMs      []float64
		totalsMs     []float64
		totalLoadMs  int64
		totalVVMLoad int64
		prewarmHits  int64
		prewarmAtt   int64
		errCount     int
	)

	sampler := StartResourceSampler(opts.SampleInterval)
	for cycle := 0; cycle < prewarmBenchCycles; cycle++ {
		if ctx.Err() != nil {
			break
		}
		rt, err := openBenchRuntime(ctx, opts.DataDir, fmt.Sprintf("%s_c%d", mode, cycle), opts, 1)
		if err != nil {
			errCount++
			continue
		}
		if rt.bot.VoicevoxSupervisor() == nil || !fileExists(rt.voicevoxBin) {
			rt.cleanup()
			sc.Skipped = true
			sc.SkipNote = "voicevox-go binary not found"
			sc.Summary = sampler.Stop()
			return sc
		}

		guildID := snowflake.ID(123456789012345600 + cycle)
		vcID := snowflake.ID(223456789012345600 + cycle)
		tcID := snowflake.ID(323456789012345600 + cycle)
		userID := snowflake.ID(423456789012345600 + cycle)

		_ = rt.store.UpsertGuildSettings(ctx, store.GuildSettings{
			GuildID:         guildID.String(),
			DefaultProvider: speech.ProviderVoicevox,
			StyleID:         speech.DefaultStyleID,
			SpeedScale:      1.0,
			VolumePercent:   100,
			MaxChars:        100,
		})
		_ = rt.store.UpsertUserPref(ctx, store.UserPref{
			GuildID: guildID.String(), UserID: userID.String(),
			Provider: speech.ProviderVoicevox, StyleID: speech.DefaultStyleID, SpeedScale: 1.0,
		})

		rt.bot.Pipeline().SetVoiceManager(noopVoiceMgr{}, snowflake.ID(1))
		ready := make(chan error, 1)
		_ = rt.bot.Pipeline().Join(ctx, guildID, vcID, tcID, map[snowflake.ID]struct{}{userID: {}}, func(e error) { ready <- e })
		<-ready

		if mode == "typing_prewarm" {
			if _, err := rt.bot.AdminUpdateFeatureFlag(ctx, store.FlagPrewarmTyping, bot.AdminFeatureFlagUpdateRequest{
				Enabled:        true,
				RolloutPercent: 0,
				RolloutScope:   store.FeatureFlagScopeGuild,
				GuildOverrides: map[string]bool{guildID.String(): true},
			}); err != nil {
				errCount++
				rt.cleanup()
				continue
			}
		}

		// Dispatch live TYPING_START through production trackedEventDispatcher.
		rt.bot.EventListener().OnEvent(&events.GuildMemberTypingStart{
			GenericEvent: events.NewGenericEvent(nil, cycle+1, 0),
			ChannelID:    tcID,
			UserID:       userID,
			GuildID:      guildID,
			Member:       discord.Member{User: discord.User{ID: userID, Bot: false}},
		})

		select {
		case <-time.After(prewarmBenchLeadTime):
		case <-ctx.Done():
			rt.cleanup()
			break
		}

		req := speech.SynthesisRequest{
			Provider:      speech.ProviderVoicevox,
			StyleID:       speech.DefaultStyleID,
			SpeedScale:    1.0,
			VolumePercent: 100,
			Text:          fmt.Sprintf("入力中プレウォームの検証メッセージです、%d", cycle+1),
		}
		rt.bot.BenchObserveSynthesis(guildID, req)
		t0 := time.Now()
		st, _, sErr := rt.bot.Router().SynthesizeStream(ctx, req)
		if sErr != nil {
			errCount++
		} else {
			frames, ttfbMs, dErr := drainOpusStream(ctx, st, t0)
			st.Close()
			totalMs := float64(time.Since(t0).Microseconds()) / 1000.0
			if dErr != nil || frames == 0 {
				errCount++
			} else {
				ttfbsMs = append(ttfbsMs, ttfbMs)
				totalsMs = append(totalsMs, totalMs)
			}
		}

		if snap, sErr := rt.bot.TelemetrySnapshot(ctx); sErr == nil {
			totalVVMLoad += snap.CurrentWindow.VVMLoads
			if vv, ok := snap.CurrentWindow.Providers[speech.ProviderVoicevox]; ok {
				totalLoadMs += vv.LoadMsSum
			}
			if pw := snap.CurrentWindow.Prewarm; pw != nil {
				prewarmAtt += pw.Attempts
				prewarmHits += pw.Hits
			}
		}
		rt.cleanup()
	}

	sc.Summary = sampler.Stop()
	sc.Errors = errCount
	if len(ttfbsMs) > 0 {
		ttfbSum := SummarizeLatencies(ttfbsMs)
		sc.TTFBMs = &ttfbSum
	}
	if len(totalsMs) > 0 {
		totSum := SummarizeLatencies(totalsMs)
		sc.LatencyMs = &totSum
	}
	sc.Metrics = map[string]any{
		"ttfb_p50_ms":      round3(SummarizeLatencies(ttfbsMs).P50Ms),
		"ttfb_mean_ms":     round3(SummarizeLatencies(ttfbsMs).MeanMs),
		"total_p50_ms":     round3(SummarizeLatencies(totalsMs).P50Ms),
		"vvm_loads":        totalVVMLoad,
		"vvm_load_ms_sum":  totalLoadMs,
		"prewarm_attempts": prewarmAtt,
		"prewarm_hits":     prewarmHits,
	}
	return sc
}

func runPrewarmQueueSwitchSubcase(ctx context.Context, opts Options, mode string) SubcaseResult {
	// Style 3 (Zundamon Normal, 0.vvm) -> Style 14 (Meimei Himari, distinct commercial VVM).
	const (
		styleA = speech.DefaultStyleID
		styleB = 14
	)
	sc := SubcaseResult{
		Name:   mode,
		Params: map[string]any{"mode": mode, "style_a": styleA, "style_b": styleB, "cycles": prewarmBenchCycles},
	}

	// Pre-populate shared lazy VVM cache once so measured cycles strictly reflect local VVM load (not network download).
	seedRT, err := openBenchRuntime(ctx, opts.DataDir, "queue_switch_seed", opts, 1)
	if err != nil {
		sc.Errors = 1
		sc.Metrics = map[string]any{"error": err.Error()}
		return sc
	}
	if seedRT.bot.VoicevoxSupervisor() == nil || !fileExists(seedRT.voicevoxBin) {
		seedRT.cleanup()
		sc.Skipped = true
		sc.SkipNote = "voicevox-go binary not found"
		return sc
	}
	seedProbeReq := speech.SynthesisRequest{
		Provider:      speech.ProviderVoicevox,
		StyleID:       styleB,
		SpeedScale:    1.0,
		VolumePercent: 100,
		Text:          "シード確認",
	}
	if _, _, probeErr := seedRT.bot.Router().Synthesize(ctx, seedProbeReq); probeErr != nil {
		seedRT.cleanup()
		sc.Skipped = true
		sc.SkipNote = fmt.Sprintf("secondary commercial style %d unavailable: %v", styleB, probeErr)
		return sc
	}
	seedRT.cleanup()

	var (
		ttfbsMs      []float64
		totalsMs     []float64
		totalLoadMs  int64
		totalVVMLoad int64
		prewarmHits  int64
		prewarmAtt   int64
		errCount     int
	)

	sampler := StartResourceSampler(opts.SampleInterval)
	for cycle := 0; cycle < prewarmBenchCycles; cycle++ {
		if ctx.Err() != nil {
			break
		}
		rt, err := openBenchRuntime(ctx, opts.DataDir, fmt.Sprintf("%s_c%d", mode, cycle), opts, 1)
		if err != nil {
			errCount++
			continue
		}
		guildID := snowflake.ID(750001 + cycle)
		vcID := snowflake.ID(760001 + cycle)
		tcID := snowflake.ID(770001 + cycle)

		rt.bot.Pipeline().SetVoiceManager(noopVoiceMgr{}, snowflake.ID(1))
		ready := make(chan error, 1)
		_ = rt.bot.Pipeline().Join(ctx, guildID, vcID, tcID, map[snowflake.ID]struct{}{snowflake.ID(10): {}}, func(e error) { ready <- e })
		<-ready

		// Warm worker with utterance N using style A (0.vvm).
		reqA := speech.SynthesisRequest{
			Provider:      speech.ProviderVoicevox,
			StyleID:       styleA,
			SpeedScale:    1.0,
			VolumePercent: 100,
			Text:          fmt.Sprintf("一つ目の発話です、%d", cycle+1),
		}
		if _, _, err := rt.bot.Router().Synthesize(ctx, reqA); err != nil {
			errCount++
			rt.cleanup()
			continue
		}

		reqB := speech.SynthesisRequest{
			Provider:      speech.ProviderVoicevox,
			StyleID:       styleB,
			SpeedScale:    1.0,
			VolumePercent: 100,
			Text:          fmt.Sprintf("次の話者へ切り替える発話テストです、%d", cycle+1),
		}

		if mode == "queue_next_prewarm" {
			go rt.bot.BenchTriggerQueueNextPrewarm(guildID, reqB)
			// Overlap with remaining final-chunk playback (~1.5s).
			select {
			case <-time.After(prewarmBenchLeadTime):
			case <-ctx.Done():
				rt.cleanup()
				break
			}
		}

		rt.bot.BenchObserveSynthesis(guildID, reqB)
		t0 := time.Now()
		st, _, sErr := rt.bot.Router().SynthesizeStream(ctx, reqB)
		if sErr != nil {
			errCount++
		} else {
			frames, ttfbMs, dErr := drainOpusStream(ctx, st, t0)
			st.Close()
			totalMs := float64(time.Since(t0).Microseconds()) / 1000.0
			if dErr != nil || frames == 0 {
				errCount++
			} else {
				ttfbsMs = append(ttfbsMs, ttfbMs)
				totalsMs = append(totalsMs, totalMs)
			}
		}

		if snap, sErr := rt.bot.TelemetrySnapshot(ctx); sErr == nil {
			// Subtract the 1 initial load for styleA to isolate styleB switch loads.
			if snap.CurrentWindow.VVMLoads > 1 {
				totalVVMLoad += snap.CurrentWindow.VVMLoads - 1
			}
			if vv, ok := snap.CurrentWindow.Providers[speech.ProviderVoicevox]; ok {
				totalLoadMs += vv.LoadMsSum
			}
			if pw := snap.CurrentWindow.Prewarm; pw != nil {
				prewarmAtt += pw.Attempts
				prewarmHits += pw.Hits
			}
		}
		rt.cleanup()
	}

	sc.Summary = sampler.Stop()
	sc.Errors = errCount
	if len(ttfbsMs) > 0 {
		ttfbSum := SummarizeLatencies(ttfbsMs)
		sc.TTFBMs = &ttfbSum
	}
	if len(totalsMs) > 0 {
		totSum := SummarizeLatencies(totalsMs)
		sc.LatencyMs = &totSum
	}
	sc.Metrics = map[string]any{
		"ttfb_p50_ms":      round3(SummarizeLatencies(ttfbsMs).P50Ms),
		"ttfb_mean_ms":     round3(SummarizeLatencies(ttfbsMs).MeanMs),
		"total_p50_ms":     round3(SummarizeLatencies(totalsMs).P50Ms),
		"switch_vvm_loads": totalVVMLoad,
		"vvm_load_ms_sum":  totalLoadMs,
		"prewarm_attempts": prewarmAtt,
		"prewarm_hits":     prewarmHits,
	}
	return sc
}

func runTypingStormFlagOffSubcase(
	ctx context.Context,
	opts Options,
	name string,
	targetRate int,
	dur time.Duration,
) SubcaseResult {
	sc := SubcaseResult{
		Name: name,
		Params: map[string]any{
			"target_events_per_sec": targetRate,
			"duration_sec":          dur.Seconds(),
			"flag_state":            "default_0pct",
		},
	}

	rt, err := openBenchRuntime(ctx, opts.DataDir, name, opts, 1)
	if err != nil {
		sc.Errors = 1
		sc.Metrics = map[string]any{"error": err.Error()}
		return sc
	}
	defer rt.cleanup()

	listener := rt.bot.EventListener()
	if listener == nil {
		sc.Errors = 1
		sc.Metrics = map[string]any{"error": "nil bot EventListener"}
		return sc
	}

	const poolSize = 256
	evPool := make([]*events.GuildMemberTypingStart, poolSize)
	for i := range poolSize {
		gid := snowflake.ID(1400000000000000000 + i)
		cid := snowflake.ID(1410000000000000000 + i)
		uid := snowflake.ID(1420000000000000000 + i)
		evPool[i] = &events.GuildMemberTypingStart{
			GenericEvent: events.NewGenericEvent(nil, i+1, 0),
			ChannelID:    cid,
			UserID:       uid,
			GuildID:      gid,
			Member:       discord.Member{User: discord.User{ID: uid, Bot: false}},
		}
	}

	runtime.GC()
	debug.FreeOSMemory()

	var processed atomic.Int64
	workers := min(max(runtime.NumCPU(), 2), 8)
	batchPerTick := max(1, targetRate/(workers*100))
	tickInterval := time.Duration(float64(time.Second) * float64(batchPerTick*workers) / float64(targetRate))
	if tickInterval < time.Millisecond {
		tickInterval = time.Millisecond
		batchPerTick = max(1, int(float64(targetRate)/float64(workers*1000)))
	}

	runCtx, cancel := context.WithTimeout(ctx, dur)
	defer cancel()

	sampler := StartResourceSampler(opts.SampleInterval)
	t0 := time.Now()

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			ticker := time.NewTicker(tickInterval)
			defer ticker.Stop()
			idx := workerID * 17
			for {
				select {
				case <-runCtx.Done():
					return
				case <-ticker.C:
					for b := 0; b < batchPerTick; b++ {
						if runCtx.Err() != nil {
							return
						}
						listener.OnEvent(evPool[idx%poolSize])
						idx++
						processed.Add(1)
					}
				}
			}
		}(w)
	}
	wg.Wait()

	wallSec := time.Since(t0).Seconds()
	summary := sampler.Stop()
	n := processed.Load()
	achievedRate := float64(n) / max(wallSec, 1e-6)
	var vcpuPer10k float64
	if achievedRate > 0 {
		vcpuPer10k = summary.AvgVCPU * (10000.0 / achievedRate)
	}
	var usPerEvent float64
	if n > 0 {
		usPerEvent = (summary.AvgVCPU * summary.DurationSec * 1e6) / float64(n)
	}

	sc.Summary = summary
	sc.Metrics = map[string]any{
		"events_processed":        n,
		"achieved_events_per_sec": round3(achievedRate),
		"vcpu_per_10k_events_sec": round3(vcpuPer10k),
		"cpu_usec_per_event":      round3(usPerEvent),
		"go_gc_cpu_share_pct":     round3(summary.GoGCCPUShareOfParent * 100.0),
		"go_gc_cycles_delta":      summary.GoGCCyclesDelta,
		"go_peak_goroutines":      summary.GoPeakGoroutines,
	}
	return sc
}
