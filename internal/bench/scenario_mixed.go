package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/speech"
)

const sampleMixedGatewayJSON = `{
	"id": "1320000000000000001",
	"type": 0,
	"channel_id": "1310000000000000001",
	"guild_id": "1300000000000000001",
	"content": "今日の夜9時からゲームやろうぜ！ https://example.com/room/12345 よろしくー",
	"timestamp": "2026-12-27T12:00:00.000000+00:00",
	"tts": false,
	"mention_everyone": false,
	"mentions": [],
	"mention_roles": [],
	"attachments": [],
	"embeds": [],
	"pinned": false,
	"flags": 0,
	"author": {
		"id": "1290000000000000001",
		"username": "sample_user_001",
		"discriminator": "0",
		"global_name": "サンプルユーザー",
		"avatar": "a_0123456789abcdef0123456789abcdef",
		"bot": false,
		"public_flags": 64
	}
}`

// RunMixed drives a sustained realistic mixed workload (multi-engine TTS synthesis with 30%
// cache reuse + vol75 rescale + background unconnected Gateway traffic) over opts.Duration.
// Its UTC window can be aligned directly with `railway metrics --raw` for cost calibration.
func RunMixed(ctx context.Context, opts Options) ScenarioResult {
	dur := opts.Duration
	if dur <= 0 {
		dur = 30 * time.Second
	}
	vcs := max(opts.MixedVCs, 4)
	duty := opts.MixedDutyCycle
	if duty <= 0 || duty > 1 {
		duty = 0.20
	}
	gwRate := max(opts.MixedGatewayEventsSec, 0)

	res := ScenarioResult{
		Name: "mixed",
		Params: map[string]any{
			"duration_sec":                   dur.Seconds(),
			"virtual_vcs":                    vcs,
			"speaking_duty":                  duty,
			"gateway_events_sec":             gwRate,
			"voicevox_threads":               opts.VoicevoxThreads,
			"voicevox_max_workers":           opts.VoicevoxMaxWorkers,
			"voicevox_concurrent_sessions":   opts.VoicevoxConcurrentSessions,
			"voicevox_concurrent_per_worker": opts.VoicevoxConcurrentPerWorker,
			"voicevox_ort_opt_level":         opts.VoicevoxORTOptLevel,
			"single_engine_mode":             opts.SingleEngineMode,
		},
	}

	rt, err := openBenchRuntime(ctx, opts.DataDir, "mixed", opts, 2)
	if err != nil {
		res.Errors = 1
		res.Metrics = map[string]any{"error": err.Error()}
		return res
	}
	defer rt.cleanup()

	type weightedProvider struct {
		name   string
		weight float64
	}
	candidates := []struct {
		name   string
		weight float64
		skip   bool
	}{
		{speech.ProviderVoicevox, 0.70, opts.SkipVoicevox},
		{speech.ProviderChibi, 0.20, opts.SkipChibi},
		{speech.ProviderOpenJTalk, 0.10, opts.SkipOpenJTalk},
	}
	var avail []weightedProvider
	var weightSum float64
	for _, c := range candidates {
		if !c.skip {
			if ok, _ := rt.hasEngine(c.name); ok {
				avail = append(avail, weightedProvider{c.name, c.weight})
				weightSum += c.weight
			}
		}
	}
	if len(avail) == 0 {
		res.Skipped = true
		res.SkipNote = "no TTS worker binaries available for mixed scenario"
		return res
	}
	pickProvider := func(r float64) string {
		target := r * weightSum
		var acc float64
		for _, a := range avail {
			acc += a.weight
			if target <= acc {
				return a.name
			}
		}
		return avail[len(avail)-1].name
	}

	leaveVCs := rt.joinStubVCs(ctx, vcs, 50000, 60000, 70000)

	for _, a := range avail {
		_, _, _ = rt.bot.Router().Synthesize(ctx, buildBenchTTSRequest(a.name, "事前ウォームアップです", 100))
	}

	runCtx, cancel := context.WithTimeout(ctx, dur)
	defer cancel()

	var (
		ttsCalls      atomic.Int64
		ttsCacheHits  atomic.Int64
		ttsErrors     atomic.Int64
		gwEvents      atomic.Int64
		audioMu       sync.Mutex
		totalAudioSec float64
		latMs         []float64
	)

	targetUttPerSec := max((float64(vcs)*duty)/2.5, 0.4)
	uttInterval := time.Duration(float64(time.Second) / targetUttPerSec)

	sampler := StartResourceSampler(opts.SampleInterval)
	t0 := time.Now()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		rng := rand.New(rand.NewPCG(2026, 1227))
		ticker := time.NewTicker(uttInterval)
		defer ticker.Stop()
		sem := make(chan struct{}, 4)
		var callWG sync.WaitGroup
		var seqIdx int64
		for {
			select {
			case <-runCtx.Done():
				callWG.Wait()
				return
			case <-ticker.C:
				select {
				case sem <- struct{}{}:
				default:
					continue
				}
				id := atomic.AddInt64(&seqIdx, 1)
				prov := pickProvider(rng.Float64())
				isRepeat := rng.Float64() < 0.30
				base := JapaneseCorpus[rng.IntN(len(JapaneseCorpus))]
				text := base
				if !isRepeat {
					text = fmt.Sprintf("%s、%d", base, id)
				}
				vol := 100
				if rng.Float64() < 0.30 {
					vol = 75
				}
				callWG.Add(1)
				go func(p, txt string, v int) {
					defer callWG.Done()
					defer func() { <-sem }()
					req := buildBenchTTSRequest(p, txt, v)
					lt := time.Now()
					blob, hit, err := rt.bot.Router().Synthesize(runCtx, req)
					elapsed := elapsedMs(lt)
					if err != nil {
						if runCtx.Err() == nil {
							ttsErrors.Add(1)
						}
						return
					}
					ttsCalls.Add(1)
					if hit {
						ttsCacheHits.Add(1)
					}
					audioSec := float64(speech.CountLE32OpusFrames(blob)) * 0.020
					audioMu.Lock()
					totalAudioSec += audioSec
					latMs = append(latMs, elapsed)
					audioMu.Unlock()
				}(prov, text, vol)
			}
		}
	}()

	if gwRate > 0 && rt.bot.EventListener() != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			listener := rt.bot.EventListener()
			payload := []byte(sampleMixedGatewayJSON)
			const pool = 64
			payloads := make([][]byte, pool)
			for i := range pool {
				gid := fmt.Sprintf("%d", 1400000000000000000+i)
				payloads[i] = bytes.ReplaceAll(payload, []byte("1300000000000000001"), []byte(gid))
			}
			batch := max(1, gwRate/50)
			ticker := time.NewTicker(20 * time.Millisecond)
			defer ticker.Stop()
			idx := 0
			for {
				select {
				case <-runCtx.Done():
					return
				case <-ticker.C:
					for b := 0; b < batch; b++ {
						if runCtx.Err() != nil {
							return
						}
						var msg discord.Message
						if err := json.Unmarshal(payloads[idx%pool], &msg); err != nil {
							continue
						}
						idx++
						gid := snowflake.ID(1400000000000000000 + (idx % pool))
						if msg.GuildID != nil {
							gid = *msg.GuildID
						}
						listener.OnEvent(&events.GuildMessageCreate{
							GenericGuildMessage: &events.GenericGuildMessage{
								GenericEvent: events.NewGenericEvent(nil, idx, 0),
								MessageID:    msg.ID,
								Message:      msg,
								ChannelID:    msg.ChannelID,
								GuildID:      gid,
							},
						})
						gwEvents.Add(1)
					}
				}
			}
		}()
	}

	wg.Wait()
	wallSec := time.Since(t0).Seconds()
	summary := sampler.Stop()
	peakBytes := DirSizeBytes(rt.dataDir)

	leaveVCs()
	rt.stopAllWorkers(ctx)
	postExit := capturePostExitSample()

	calls := ttsCalls.Load()
	hits := ttsCacheHits.Load()
	var hitRate float64
	if calls > 0 {
		hitRate = float64(hits) / float64(calls)
	}
	audioMu.Lock()
	lat := SummarizeLatencies(latMs)
	audioTotal := totalAudioSec
	audioMu.Unlock()

	res.Summary = summary
	res.LatencyMs = &lat
	res.Errors = int(ttsErrors.Load())
	res.Metrics = map[string]any{
		"wall_sec":               round3(wallSec),
		"tts_calls_completed":    calls,
		"tts_cache_hits":         hits,
		"tts_cache_hit_rate":     round3(hitRate),
		"total_audio_sec":        round3(audioTotal),
		"gateway_events_total":   gwEvents.Load(),
		"gateway_events_per_sec": round3(float64(gwEvents.Load()) / max(wallSec, 1e-6)),
		"active_engines":         len(avail),
		"volume_peak_bytes":      peakBytes,
	}
	mergePostExitMetrics(res.Metrics, postExit, true)
	return res
}
