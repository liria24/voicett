package bench

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/liria24/voicett/internal/speech"
)

// RunTTS benchmarks Open JTalk, Chibi-TTS, and VOICEVOX across concurrency levels,
// measuring cold spawn latency, streaming TTFA, total latency, wall RTF, vCPU-sec per audio-sec,
// cgroup anon/file memory, post-exit page cache release, and canonical vol75 cache-hit rescale.
func RunTTS(ctx context.Context, opts Options) (res ScenarioResult) {
	concs := opts.Concurrencies
	if len(concs) == 0 {
		concs = []int{1, 2}
	}
	iters := opts.TTSIterations
	if iters < 2 {
		iters = 4
	}

	res = ScenarioResult{
		Name: "tts",
		Params: map[string]any{
			"iterations_per_case":            iters,
			"concurrencies":                  concs,
			"voicevox_threads":               opts.VoicevoxThreads,
			"voicevox_max_rss_mb":            opts.VoicevoxMaxRSSMB,
			"voicevox_max_workers":           opts.VoicevoxMaxWorkers,
			"voicevox_concurrent_sessions":   opts.VoicevoxConcurrentSessions,
			"voicevox_concurrent_per_worker": opts.VoicevoxConcurrentPerWorker,
			"voicevox_ort_opt_level":         opts.VoicevoxORTOptLevel,
			"single_engine_mode":             opts.SingleEngineMode,
		},
	}

	overallSampler := StartResourceSampler(opts.SampleInterval)
	defer func() {
		res.Summary = overallSampler.Stop()
	}()

	runEngine := func(provider, prefix string, streaming bool) {
		for _, c := range concs {
			sc := runTTSSubcase(ctx, opts, provider, fmt.Sprintf("%s_c%d", prefix, c), c, iters, streaming, false)
			res.Subcases = append(res.Subcases, sc)
			res.Errors += sc.Errors
		}
	}
	if !opts.SkipOpenJTalk {
		runEngine(speech.ProviderOpenJTalk, "openjtalk", false)
	}
	if !opts.SkipChibi {
		runEngine(speech.ProviderChibi, "chibi", false)
	}
	if !opts.SkipVoicevox {
		runEngine(speech.ProviderVoicevox, "voicevox", true)
		// Single-pass buffered c=4 subcase models livestream mode (PreferBuffered=true, stream=false).
		scSingle := runTTSSubcase(ctx, opts, speech.ProviderVoicevox, "voicevox_c4_single", 4, iters, false, true)
		res.Subcases = append(res.Subcases, scSingle)
		res.Errors += scSingle.Errors
		scCache := runTTSCacheRescaleSubcase(ctx, opts)
		res.Subcases = append(res.Subcases, scCache)
		res.Errors += scCache.Errors
	}

	return res
}

func runTTSSubcase(
	ctx context.Context,
	opts Options,
	provider string,
	name string,
	concurrency int,
	iterations int,
	streaming bool,
	preferBuffered bool,
) SubcaseResult {
	sc := SubcaseResult{
		Name: name,
		Params: map[string]any{
			"provider":        provider,
			"concurrency":     concurrency,
			"iterations":      iterations,
			"streaming":       streaming,
			"prefer_buffered": preferBuffered,
		},
	}

	rt, err := openBenchRuntime(ctx, opts.DataDir, name, opts, concurrency)
	if err != nil {
		sc.Errors = 1
		sc.Metrics = map[string]any{"error": err.Error()}
		return sc
	}
	defer rt.cleanup()

	if ok, skipNote := rt.hasEngine(provider); !ok {
		sc.Skipped = true
		sc.SkipNote = skipNote
		return sc
	}

	// Hold stub active VCs matching concurrency tier: c=1 keeps strictly 1 VC (small-scale check),
	// while c>=2 joins c+1 VCs so VoicevoxPool burst guards reflect real multi-VC operation.
	numVCs := 1
	if concurrency > 1 {
		numVCs = concurrency + 1
	}
	leaveVCs := rt.joinStubVCs(ctx, numVCs, 1001, 2001, 3001)

	// Cold warmup call (measures cold spawn + model load time separately from steady-state throughput).
	warmReq := buildBenchTTSRequest(provider, "ウォームアップ用の短い文章です", 100)
	warmReq.PreferBuffered = preferBuffered
	coldStart := time.Now()
	warmBlob, _, warmErr := rt.bot.Router().Synthesize(ctx, warmReq)
	coldMs := elapsedMs(coldStart)
	if warmErr != nil || len(warmBlob) == 0 {
		sc.Errors = 1
		sc.Metrics = map[string]any{
			"warmup_error": fmt.Sprintf("%v", warmErr),
			"cold_ms":      round3(coldMs),
		}
		return sc
	}

	// For multi-concurrency steady-state subcases (c > 1), run one parallel warmup wave
	// before sampling so lazy burst workers / slots finish one-time cold startup outside
	// the short steady-state measurement window (c=1 stays strictly 1 warmup call).
	if concurrency > 1 {
		var wwg sync.WaitGroup
		for i := 0; i < concurrency; i++ {
			wwg.Add(1)
			go func(idx int) {
				defer wwg.Done()
				req := buildBenchTTSRequest(provider, fmt.Sprintf("並列ウォームアップ用の文章です、%d", idx+1), 100)
				req.PreferBuffered = preferBuffered
				_, _, _ = rt.bot.Router().Synthesize(ctx, req)
			}(i)
		}
		wwg.Wait()
	}

	// Build unique texts per iteration so every measured call is a genuine synthesis cache miss.
	totalCalls := max(iterations, concurrency*2)
	jobs := make(chan int, totalCalls)
	for i := range totalCalls {
		jobs <- i
	}
	close(jobs)

	var (
		mu             sync.Mutex
		latenciesMs    []float64
		ttfbsMs        []float64
		totalAudioSec  float64
		errCount       atomic.Int64
		completedCount atomic.Int64
	)

	sampler := StartResourceSampler(opts.SampleInterval)
	wallStart := time.Now()

	var wg sync.WaitGroup
	for w := 0; w < concurrency; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for idx := range jobs {
				if ctx.Err() != nil {
					return
				}
				// Append deterministic suffix so CacheKeyV3 misses reliably without skewing length.
				base := JapaneseCorpus[idx%len(JapaneseCorpus)]
				text := fmt.Sprintf("%s、%d", base, idx+1)
				req := buildBenchTTSRequest(provider, text, 100)
				req.PreferBuffered = preferBuffered

				t0 := time.Now()
				var (
					frames  int
					ttfbMs  float64
					callErr error
				)
				if streaming {
					st, _, err := rt.bot.Router().SynthesizeStream(ctx, req)
					if err != nil {
						callErr = err
					} else {
						frames, ttfbMs, callErr = drainOpusStream(ctx, st, t0)
						st.Close()
					}
				} else {
					blob, _, err := rt.bot.Router().Synthesize(ctx, req)
					if err != nil {
						callErr = err
					} else {
						frames = speech.CountLE32OpusFrames(blob)
						ttfbMs = elapsedMs(t0)
					}
				}
				durMs := elapsedMs(t0)
				if callErr != nil || frames == 0 {
					errCount.Add(1)
					continue
				}
				completedCount.Add(1)
				audioSec := float64(frames) * 0.020
				mu.Lock()
				latenciesMs = append(latenciesMs, durMs)
				ttfbsMs = append(ttfbsMs, ttfbMs)
				totalAudioSec += audioSec
				mu.Unlock()
			}
		}(w)
	}
	wg.Wait()

	wallSec := time.Since(wallStart).Seconds()
	summary := sampler.Stop()
	vvRunningEnd := 0
	vvMaxWorkers := 0
	vvPerWorker := 0
	if pool := rt.bot.VoicevoxPool(); pool != nil {
		vvRunningEnd = pool.RunningWorkers()
		vvMaxWorkers = pool.MaxWorkers()
		vvPerWorker = pool.MaxConcurrentPerWorker()
	}

	// Measure post-exit residual memory after leaving all VCs and stopping all workers.
	leaveVCs()
	rt.stopAllWorkers(ctx)
	postExit := capturePostExitSample()

	completed := completedCount.Load()
	var wallRTF, vcpuSecPerAudioSec, throughputAudioSecPerWallSec float64
	if totalAudioSec > 0 {
		wallRTF = wallSec / totalAudioSec
		vcpuSecPerAudioSec = (summary.AvgVCPU * summary.DurationSec) / totalAudioSec
		throughputAudioSecPerWallSec = totalAudioSec / max(wallSec, 1e-6)
	}

	lat := SummarizeLatencies(latenciesMs)
	ttfb := SummarizeLatencies(ttfbsMs)
	sc.Summary = summary
	sc.LatencyMs = &lat
	sc.TTFBMs = &ttfb
	sc.Errors = int(errCount.Load())
	sc.Metrics = map[string]any{
		"cold_warmup_ms":                 round3(coldMs),
		"completed_calls":                completed,
		"wall_sec":                       round3(wallSec),
		"total_audio_sec":                round3(totalAudioSec),
		"effective_wall_rtf":             round3(wallRTF),
		"throughput_audio_per_sec":       round3(throughputAudioSecPerWallSec),
		"vcpu_sec_per_audio_sec":         round3(vcpuSecPerAudioSec),
		"active_vcs":                     numVCs,
		"voicevox_max_workers":           vvMaxWorkers,
		"voicevox_running_workers":       vvRunningEnd,
		"voicevox_concurrent_per_worker": vvPerWorker,
	}
	mergePostExitMetrics(sc.Metrics, postExit, true)
	return sc
}

func runTTSCacheRescaleSubcase(ctx context.Context, opts Options) SubcaseResult {
	sc := SubcaseResult{
		Name: "cache_hit_vol75_rescale",
		Params: map[string]any{
			"iterations": 200,
		},
	}

	rt, err := openBenchRuntime(ctx, opts.DataDir, "cache-rescale", opts, 2)
	if err != nil {
		sc.Errors = 1
		sc.Metrics = map[string]any{"error": err.Error()}
		return sc
	}
	defer rt.cleanup()

	// Seed one utterance via whichever local engine is available (prefer VOICEVOX so
	// 24kHz mono canonical rescale is exercised, falling back to Open JTalk).
	provider := speech.ProviderVoicevox
	if ok, _ := rt.hasEngine(speech.ProviderVoicevox); !ok {
		if okOJT, _ := rt.hasEngine(speech.ProviderOpenJTalk); okOJT {
			provider = speech.ProviderOpenJTalk
		} else {
			sc.Skipped = true
			sc.SkipNote = "no TTS worker binary available to seed cache"
			return sc
		}
	}

	seedReq := buildBenchTTSRequest(provider, "キャッシュヒット時のリスケール計測です", 100)
	blob, _, err := rt.bot.Router().Synthesize(ctx, seedReq)
	if err != nil || len(blob) == 0 {
		sc.Errors = 1
		sc.Metrics = map[string]any{"seed_error": fmt.Sprintf("%v", err)}
		return sc
	}
	// Allow async cache writer goroutine to flush into audio_cache.db.
	time.Sleep(150 * time.Millisecond)
	rt.stopAllWorkers(ctx)

	hitReq := seedReq
	hitReq.VolumePercent = 75
	const iters = 200
	latencies := make([]float64, 0, iters)
	var totalAudioSec float64
	hits := 0

	sampler := StartResourceSampler(opts.SampleInterval)
	for i := 0; i < iters; i++ {
		if ctx.Err() != nil {
			break
		}
		t0 := time.Now()
		out, hit, err := rt.bot.Router().Synthesize(ctx, hitReq)
		durMs := elapsedMs(t0)
		if err != nil || len(out) == 0 {
			sc.Errors++
			continue
		}
		if hit {
			hits++
		}
		totalAudioSec += float64(speech.CountLE32OpusFrames(out)) * 0.020
		latencies = append(latencies, durMs)
	}
	summary := sampler.Stop()
	lat := SummarizeLatencies(latencies)
	sc.Summary = summary
	sc.LatencyMs = &lat
	var vcpuPerAudio float64
	if totalAudioSec > 0 {
		vcpuPerAudio = (summary.AvgVCPU * summary.DurationSec) / totalAudioSec
	}
	sc.Metrics = map[string]any{
		"seed_provider":          provider,
		"cache_hits":             hits,
		"total_audio_sec":        round3(totalAudioSec),
		"vcpu_sec_per_audio_sec": round3(vcpuPerAudio),
	}
	return sc
}

func buildBenchTTSRequest(provider, text string, volumePct int) speech.SynthesisRequest {
	req := speech.SynthesisRequest{
		Provider:      provider,
		Text:          text,
		SpeedScale:    1.0,
		VolumePercent: volumePct,
	}
	switch provider {
	case speech.ProviderVoicevox:
		req.StyleID = speech.DefaultStyleID
	case speech.ProviderChibi:
		req.VoiceID = speech.DefaultChibiVoiceID
	default:
		req.VoiceID = speech.DefaultOpenJTalkVoiceID
	}
	return req
}

func drainOpusStream(ctx context.Context, st speech.OpusStream, t0 time.Time) (int, float64, error) {
	if err := st.WaitPrebuffer(ctx, 1); err != nil {
		return 0, 0, err
	}
	ttfbMs := elapsedMs(t0)
	frames := 0
	for {
		frame, ok, err := st.TryNextFrame()
		if ok && len(frame) > 0 {
			frames++
			continue
		}
		if errors.Is(err, io.EOF) {
			return frames, ttfbMs, nil
		}
		if err != nil {
			return frames, ttfbMs, err
		}
		select {
		case <-st.UpstreamDone():
		case <-ctx.Done():
			return frames, ttfbMs, ctx.Err()
		case <-time.After(2 * time.Millisecond):
		}
	}
}
