package bench

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/liria24/voicett/internal/obs"
	"github.com/liria24/voicett/internal/session"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

const (
	livestreamTargetUttPerMin = 180 // Scenario S5 burst: 3 incoming chat messages/sec
)

type livestreamBenchSynthProvider struct {
	frameCount int
	synthDelay time.Duration
	calls      atomic.Int64
}

func (p *livestreamBenchSynthProvider) Name() string { return speech.ProviderVoicevox }

func (p *livestreamBenchSynthProvider) SynthesizeRaw(ctx context.Context, _ speech.SynthesisRequest) ([]byte, error) {
	if p.synthDelay > 0 {
		t := time.NewTimer(p.synthDelay)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
	}
	p.calls.Add(1)
	frames := max(p.frameCount, 20)
	var buf bytes.Buffer
	pkt := []byte{0xF8, 0xFF, 0xFE}
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], uint32(len(pkt)))
	for range frames {
		buf.Write(hdr[:])
		buf.Write(pkt)
	}
	return buf.Bytes(), nil
}

// RunLivestream models Scenario S5 (180 utt/min livestream chat burst = 3 msgs/sec including
// spam/URLs/commands/duplicates/multi-sentence L1 reuse/SuperChats) end-to-end through
// ReadingSession + Speech Router (H6 sentence-terminal split + L1 cache) + OBSSink + OBSHub
// + a real loopback OBS WebSocket client with a strict 20ms playback clock.
func RunLivestream(ctx context.Context, opts Options) ScenarioResult {
	dur := opts.Duration
	if dur <= 0 {
		dur = 15 * time.Second
	}

	res := ScenarioResult{
		Name: "livestream",
		Params: map[string]any{
			"duration_sec":                   dur.Seconds(),
			"target_utt_per_min":             livestreamTargetUttPerMin,
			"voicevox_threads":               opts.VoicevoxThreads,
			"voicevox_max_workers":           opts.VoicevoxMaxWorkers,
			"voicevox_concurrent_sessions":   opts.VoicevoxConcurrentSessions,
			"voicevox_concurrent_per_worker": opts.VoicevoxConcurrentPerWorker,
			"voicevox_ort_opt_level":         opts.VoicevoxORTOptLevel,
		},
	}

	var (
		router    *speech.Router
		st        *store.Store
		rt        *benchRuntime
		usingReal bool
		err       error
	)

	if !opts.SkipVoicevox {
		rt, err = openBenchRuntime(ctx, opts.DataDir, "livestream", opts, max(opts.VoicevoxConcurrentPerWorker, 2))
		if err != nil {
			res.Errors = 1
			res.Metrics = map[string]any{"error": err.Error()}
			return res
		}
		if ok, _ := rt.hasEngine(speech.ProviderVoicevox); ok {
			usingReal = true
			router = rt.bot.Router()
			st = rt.store
		} else {
			rt.cleanup()
			rt = nil
		}
	}

	var ownStore *store.Store
	var ownRouter *speech.Router
	var ownDataDir string
	if !usingReal {
		ownDataDir = filepath.Join(opts.DataDir, fmt.Sprintf("run-livestream-synth-%d", time.Now().UnixNano()))
		ownStore, err = store.Open(ctx, ownDataDir)
		if err != nil {
			_ = os.RemoveAll(ownDataDir)
			res.Errors = 1
			res.Metrics = map[string]any{"error": err.Error()}
			return res
		}
		synthProv := &livestreamBenchSynthProvider{frameCount: 25, synthDelay: 2 * time.Millisecond}
		ownRouter = speech.NewRouter(ownStore, slog.New(slog.NewTextHandler(io.Discard, nil)), []speech.RouterOption{speech.WithSyncCacheWrites()}, synthProv)
		router = ownRouter
		st = ownStore
	}
	defer func() {
		if ownRouter != nil {
			ownRouter.Shutdown(context.Background())
		}
		if ownStore != nil {
			_ = ownStore.Close(context.Background())
		}
		if ownDataDir != "" {
			_ = os.RemoveAll(ownDataDir)
		}
		if rt != nil {
			rt.cleanup()
		}
	}()

	const (
		wsID   = "ws_bench_livestream001"
		sessID = "sess_bench_livestream01"
	)
	now := time.Now().UTC()
	if err := st.UpsertWorkspace(ctx, store.Workspace{
		WorkspaceID:     wsID,
		OwnerAccountID:  "usr_bench",
		DefaultProvider: speech.ProviderVoicevox,
		DefaultStyleID:  speech.DefaultStyleID,
		SpeedScale:      1.15,
		VolumePercent:   100,
		MaxChars:        60,
		Locale:          "ja",
		PolicyJSON:      `{"url_policy":"strip","filter_commands":true,"strip_mentions":true,"fold_runs":true,"user_cooldown_sec":1}`,
		UpdatedAt:       now,
	}); err != nil {
		res.Errors = 1
		res.Metrics = map[string]any{"error": err.Error()}
		return res
	}
	rawTok, err := obs.GenerateOBSToken()
	if err != nil {
		res.Errors = 1
		res.Metrics = map[string]any{"error": err.Error()}
		return res
	}
	tokHash := obs.HashOBSToken(rawTok)
	if err := st.UpsertStreamSession(ctx, store.StreamSession{
		SessionID:          sessID,
		WorkspaceID:        wsID,
		OBSTokenHash:       tokHash,
		SpeakerMode:        "fixed",
		CaptionEnabled:     false,
		CreditBadgeEnabled: true,
		Status:             "idle",
		UpdatedAt:          now,
	}); err != nil {
		res.Errors = 1
		res.Metrics = map[string]any{"error": err.Error()}
		return res
	}

	// Pre-warm common greeting phrases in L1 so H6 sentence-terminal splitting is exercised cleanly.
	warmPhrases := []string{"こんにちは！", "ナイス！", "初見です！"}
	var leaveVCs func()
	if rt != nil {
		vcCount := max(2, opts.VoicevoxConcurrentPerWorker)
		leaveVCs = rt.joinStubVCs(ctx, vcCount, 8101, 8102, 8103)
	}
	for _, phrase := range warmPhrases {
		wReq := buildBenchTTSRequest(speech.ProviderVoicevox, phrase, 100)
		wReq.SpeedScale = 1.15
		wReq.PreferBuffered = true
		if _, _, wErr := router.Synthesize(ctx, wReq); wErr != nil {
			res.Errors = 1
			res.Metrics = map[string]any{"warmup_error": wErr.Error()}
			if leaveVCs != nil {
				leaveVCs()
			}
			return res
		}
	}

	hub := obs.NewHub(obs.HubConfig{
		Authenticator: st,
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	wsSrv := httptest.NewServer(hub)
	defer wsSrv.Close()

	wsURL := "ws" + strings.TrimPrefix(wsSrv.URL, "http")
	wsConn, _, err := websocket.DefaultDialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		res.Errors = 1
		res.Metrics = map[string]any{"error": err.Error()}
		if leaveVCs != nil {
			leaveVCs()
		}
		return res
	}
	defer wsConn.Close()

	visible := true
	if err := wsConn.WriteJSON(obs.ClientMessage{
		Type:    "auth",
		Token:   rawTok,
		Caps:    obs.ClientCaps{WebCodecs: true},
		Visible: &visible,
	}); err != nil {
		res.Errors = 1
		res.Metrics = map[string]any{"error": err.Error()}
		if leaveVCs != nil {
			leaveVCs()
		}
		return res
	}

	// Wait for ready message before starting burst.
	var readyMsg obs.ServerReadyMessage
	_ = wsConn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if err := wsConn.ReadJSON(&readyMsg); err != nil || readyMsg.Type != "ready" {
		res.Errors = 1
		res.Metrics = map[string]any{"error": fmt.Sprintf("obs auth failed: %v (%s)", err, readyMsg.Type)}
		if leaveVCs != nil {
			leaveVCs()
		}
		return res
	}
	_ = wsConn.SetReadDeadline(time.Time{})

	// Loopback OBS receiver: collects received Opus frames into a ring buffer drained by a strict
	// 20ms (50Hz) WebAudio/WebCodecs playback clock to measure jitter_over_20ms_pct and underruns.
	var (
		obsUtterances      atomic.Int64
		obsFramesRx        atomic.Int64
		frameQueueDrops    atomic.Int64
		utterancesInFlight atomic.Int64
		frameQueue         = make(chan []byte, 4096)
		readerDone         = make(chan struct{})
	)
	go func() {
		defer close(readerDone)
		for {
			msgType, payload, rErr := wsConn.ReadMessage()
			if rErr != nil {
				return
			}
			if msgType == websocket.TextMessage {
				var msg struct {
					Type string `json:"type"`
				}
				if json.Unmarshal(payload, &msg) == nil {
					switch msg.Type {
					case "utterance_start":
						utterancesInFlight.Add(1)
					case "utterance_end":
						if utterancesInFlight.Add(-1) < 0 {
							utterancesInFlight.Store(0)
						}
						obsUtterances.Add(1)
					case "cancel_utterance":
						if utterancesInFlight.Add(-1) < 0 {
							utterancesInFlight.Store(0)
						}
					}
				}
				continue
			}
			if msgType == websocket.BinaryMessage && len(payload) > 0 && payload[0] == obs.BinaryKindRawOpusBatch {
				_, _, pkts, dErr := obs.DecodeRawOpusBatchFrame(payload)
				if dErr != nil {
					continue
				}
				for _, pkt := range pkts {
					obsFramesRx.Add(1)
					select {
					case frameQueue <- pkt:
					default:
						frameQueueDrops.Add(1)
					}
				}
			}
		}
	}()

	sink := obs.NewOBSSink(hub, sessID)
	pol := session.DefaultLivestreamQueuePolicy()
	pol.DefaultSpeedScale = 1.15
	pol.UserCooldown = time.Second
	rs := session.NewReadingSession(session.ReadingSessionConfig{
		Key:         session.StreamSessionKey(wsID, sessID),
		WorkspaceID: wsID,
		Mode:        session.SessionModeLivestream,
		Synth:       router,
		Sink:        sink,
		Resolver:    session.NewWorkspaceSpeakerResolver(st, sessID, nil),
		Store:       st,
		Policy:      pol,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	rs.Start()

	splitBefore := router.SentenceSplitHits()
	evictBefore := router.AudioCacheEvictions()

	runCtx, cancel := context.WithTimeout(ctx, dur)
	defer cancel()

	// Strict 20ms (50Hz) browser AudioWorklet pacing consumer.
	var (
		pacingMu     sync.Mutex
		jitterMs     []float64
		jitterOver20 int64
		underrunCnt  int64
		playedFrames int64
		pacingDone   = make(chan struct{})
	)
	go func() {
		defer close(pacingDone)
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		var lastPlayed time.Time
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				select {
				case <-frameQueue:
					now := time.Now()
					if !lastPlayed.IsZero() {
						gapMs := float64(now.Sub(lastPlayed).Microseconds()) / 1000.0
						if gapMs < 100.0 {
							dev := math.Abs(gapMs - 20.0)
							pacingMu.Lock()
							jitterMs = append(jitterMs, dev)
							if dev > 20.0 {
								jitterOver20++
							}
							pacingMu.Unlock()
						}
					}
					lastPlayed = now
					playedFrames++
				default:
					// If an utterance is mid-flight and frameQueue ran dry on a 20ms tick, count an underrun.
					if utterancesInFlight.Load() > 0 && !lastPlayed.IsZero() {
						pacingMu.Lock()
						underrunCnt++
						jitterOver20++
						jitterMs = append(jitterMs, 20.0)
						pacingMu.Unlock()
					} else {
						// Idle gap between utterances; reset inter-frame baseline.
						lastPlayed = time.Time{}
					}
				}
			}
		}
	}()

	sampler := StartResourceSampler(opts.SampleInterval)

	// Inject 180 utt/min (3 msgs/sec = 1 msg every 333ms) livestream chat burst.
	rng := rand.New(rand.NewPCG(2026, 4005))
	msgInterval := time.Minute / livestreamTargetUttPerMin
	injector := time.NewTicker(msgInterval)
	defer injector.Stop()

	injected := int64(0)
	for {
		select {
		case <-runCtx.Done():
			goto finish
		case <-injector.C:
			injected++
			msg := generateLivestreamBurstMessage(wsID, sessID, injected, rng)
			rs.Enqueue(runCtx, msg)
		}
	}

finish:
	<-pacingDone
	summary := sampler.Stop()
	metrics := rs.Metrics()
	windowFramesRx := obsFramesRx.Load()
	windowUtterances := obsUtterances.Load()
	windowQueueDrops := frameQueueDrops.Load()

	closeCtx, closeCancel := context.WithTimeout(context.Background(), 3*time.Second)
	_ = rs.Close(closeCtx)
	_ = sink.Close(closeCtx)
	hub.CloseAllWithCode(closeCtx, websocket.CloseGoingAway, "bench done")
	closeCancel()
	_ = wsConn.Close()
	<-readerDone

	if leaveVCs != nil {
		leaveVCs()
	}
	if rt != nil {
		rt.stopAllWorkers(context.Background())
	}
	postExit := capturePostExitSample()

	pacingMu.Lock()
	jitSum := SummarizeLatencies(jitterMs)
	over20 := jitterOver20
	underruns := underrunCnt
	jitSamples := len(jitterMs)
	pacingMu.Unlock()

	var over20Pct float64
	if jitSamples > 0 {
		over20Pct = (float64(over20) / float64(jitSamples)) * 100.0
	}
	droppedTotal := metrics.DroppedFiltered + metrics.DroppedCooldown + metrics.DroppedDedup + metrics.DroppedQueueCap + metrics.DroppedWaitTTL
	var dropPct float64
	if injected > 0 {
		dropPct = (float64(droppedTotal) / float64(injected)) * 100.0
	}
	audioSec := float64(windowFramesRx) * 0.020
	pacedAudioSec := float64(playedFrames) * 0.020
	var realtimeRatio float64
	if summary.DurationSec > 0 {
		realtimeRatio = pacedAudioSec / summary.DurationSec
	}

	res.Summary = summary
	res.JitterMs = &jitSum
	res.Metrics = map[string]any{
		"using_real_voicevox":  usingReal,
		"messages_injected":    injected,
		"enqueued":             metrics.Enqueued,
		"played":               metrics.Played,
		"dropped_filtered":     metrics.DroppedFiltered,
		"dropped_cooldown":     metrics.DroppedCooldown,
		"dropped_dedup":        metrics.DroppedDedup,
		"dropped_queue_cap":    metrics.DroppedQueueCap,
		"dropped_wait_ttl":     metrics.DroppedWaitTTL,
		"shedding_drop_pct":    round3(dropPct),
		"obs_utterances":       windowUtterances,
		"obs_frames_received":  windowFramesRx,
		"frame_queue_drops":    windowQueueDrops,
		"underrun_count":       underruns,
		"audio_sec_delivered":  round3(audioSec),
		"paced_audio_sec":      round3(pacedAudioSec),
		"realtime_cap_ratio":   round3(realtimeRatio),
		"sentence_split_hits":  router.SentenceSplitHits() - splitBefore,
		"l1_evictions_delta":   router.AudioCacheEvictions() - evictBefore,
		"jitter_over_20ms_pct": round3(over20Pct),
		"frames_paced_20ms":    playedFrames,
		"synth_errors":         metrics.SynthErrors,
	}
	mergePostExitMetrics(res.Metrics, postExit, false)
	if metrics.SynthErrors > 0 {
		res.Errors += int(metrics.SynthErrors)
	}
	return res
}

func generateLivestreamBurstMessage(wsID, sessID string, seq int64, rng *rand.Rand) session.InboundMessage {
	actorIdx := rng.IntN(20)
	roll := rng.Float64()
	var (
		rawText  string
		priority uint8
	)
	switch {
	case roll < 0.15:
		// Spam URLs and chat commands (0 TTS CPU via Pre-TTS Shedding + URLPolicyStrip).
		if seq%2 == 0 {
			rawText = fmt.Sprintf("https://spam.example.com/promo/%d", seq)
		} else {
			rawText = "!uptime"
		}
	case roll < 0.40:
		// High-reuse reactions & burst duplicates.
		reactions := []string{"こんにちは！", "ナイス！", "初見です！", "wwwwwwww", "88888888"}
		rawText = reactions[rng.IntN(len(reactions))]
	case roll < 0.60:
		// Multi-sentence messages reusing warm L1 greetings (exercises H6 terminal split).
		prefixes := []string{"こんにちは！", "ナイス！", "初見です！"}
		suffixes := []string{
			fmt.Sprintf("今日の配信も楽しみです%d。", seq%5),
			fmt.Sprintf("次のボス戦応援してます%d！", seq%5),
			"音質めちゃくちゃクリアですね。",
		}
		rawText = prefixes[rng.IntN(len(prefixes))] + suffixes[rng.IntN(len(suffixes))]
	case roll < 0.95:
		// Unique conversational Japanese utterances.
		base := JapaneseCorpus[rng.IntN(len(JapaneseCorpus))]
		rawText = fmt.Sprintf("%s、%d", base, seq)
	default:
		// SuperChat priority lane.
		priority = 1
		rawText = fmt.Sprintf("ナイス！いつも応援してます、%d", seq)
	}
	return session.InboundMessage{
		WorkspaceID:     wsID,
		SessionKey:      session.StreamSessionKey(wsID, sessID),
		Source:          "twitch",
		SourceMessageID: fmt.Sprintf("bench_msg_%d", seq),
		Actor: session.ActorRef{
			Platform:    "twitch",
			ExternalID:  fmt.Sprintf("viewer_%02d", actorIdx),
			DisplayName: fmt.Sprintf("Viewer%02d", actorIdx),
		},
		RawText:    rawText,
		Priority:   priority,
		ReceivedAt: time.Now().UTC(),
	}
}
