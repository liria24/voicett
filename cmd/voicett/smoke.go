package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/bot"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

type smokeVoiceConn struct {
	voice.Conn
}

func (smokeVoiceConn) Open(_ context.Context, _ snowflake.ID, _, _ bool) error { return nil }
func (smokeVoiceConn) Close(_ context.Context)                                 {}
func (smokeVoiceConn) SetOpusFrameProvider(_ voice.OpusFrameProvider)          {}
func (smokeVoiceConn) Gateway() voice.Gateway                                  { return nil }
func (smokeVoiceConn) UDP() voice.UDPConn                                      { return nil }

type smokeVoiceMgr struct{}

func (smokeVoiceMgr) CreateConn(_ snowflake.ID) voice.Conn { return smokeVoiceConn{} }
func (smokeVoiceMgr) GetConn(_ snowflake.ID) voice.Conn    { return smokeVoiceConn{} }
func (smokeVoiceMgr) RemoveConn(_ snowflake.ID)            {}
func (smokeVoiceMgr) Close(_ context.Context)              {}

var forbiddenWorkerEnvPrefixes = []string{
	"DISCORD_TOKEN=",
	"TELEMETRY_BEARER_TOKEN=",
	"VOICEVOX_API_KEY=",
}

func runSmoke() error {
	if ld := os.Getenv("LD_PRELOAD"); ld != "" {
		return fmt.Errorf("parent LD_PRELOAD must be empty, got %q", ld)
	}

	cfg, err := LoadConfig()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	if cfg.VoicevoxMode != speech.VoicevoxModeEmbedded {
		return fmt.Errorf("expected embedded voicevox mode, got %q", cfg.VoicevoxMode)
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	st, err := store.Open(ctx, cfg.DataDir)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() {
		cCtx, cCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cCancel()
		_ = st.Close(cCtx)
	}()

	botCfg := cfg.BotConfig()
	botCfg.Token = ""
	botCfg.OwnerGuildID = 0
	voiceBot := bot.NewBot(botCfg, st, nil, logger)
	defer func() {
		sCtx, sCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer sCancel()
		_ = voiceBot.Shutdown(sCtx)
	}()

	euid := currentProcEUID()
	wantUID := euid
	if euid == 0 {
		wantUID = speech.VoicevoxUID
	}

	if err := smokeCatalogSync(ctx, cfg, voiceBot); err != nil {
		return err
	}
	if err := smokeOpenJTalkWorker(ctx, voiceBot, wantUID, euid); err != nil {
		return err
	}
	if err := smokeChibiWorker(ctx, voiceBot, wantUID, euid); err != nil {
		return err
	}
	if err := smokeVoicevoxWorker(ctx, cfg, voiceBot, wantUID, euid); err != nil {
		return err
	}
	return smokeGracefulStop(ctx, cfg, voiceBot)
}

func expectZeroVoicevox(stage string) error {
	procs, err := findVoicevoxProcesses()
	if err != nil {
		return fmt.Errorf("scan /proc %s: %w", stage, err)
	}
	if len(procs) != 0 {
		return fmt.Errorf("expected 0 voicevox-go processes %s, found %+v", stage, procs)
	}
	return nil
}

func verifyWorkerProcess(name string, find func() ([]procInfo, error), wantUID, parentEUID int) (procInfo, error) {
	procs, err := find()
	if err != nil {
		return procInfo{}, fmt.Errorf("scan /proc for %s: %w", name, err)
	}
	if len(procs) != 1 {
		return procInfo{}, fmt.Errorf("expected exactly 1 %s process, found %+v", name, procs)
	}
	child := procs[0]
	if child.State == "Z" {
		return procInfo{}, fmt.Errorf("%s process %d is a zombie", name, child.PID)
	}
	if child.UID != wantUID {
		return procInfo{}, fmt.Errorf("expected %s UID %d (parent euid=%d), got %d", name, wantUID, parentEUID, child.UID)
	}
	if child.EnvironReadable {
		for _, kv := range child.Environ {
			for _, forbidden := range forbiddenWorkerEnvPrefixes {
				if strings.HasPrefix(kv, forbidden) {
					return procInfo{}, fmt.Errorf("secret leaked to %s environ: %s", name, forbidden)
				}
			}
		}
	}
	return child, nil
}

// 1. Startup --dump-speakers catalog sync (must leave 0 running voicevox-go processes).
func smokeCatalogSync(ctx context.Context, cfg AppConfig, voiceBot *bot.Bot) error {
	if err := voiceBot.SyncEmbeddedCatalogOnStartup(ctx); err != nil {
		return fmt.Errorf("startup catalog sync: %w", err)
	}
	styleCount := len(voiceBot.Catalog().All())
	if styleCount <= 10 {
		return fmt.Errorf("expected > 10 catalog styles after --dump-speakers (tier=%q), got %d", cfg.VoicevoxVVMTier, styleCount)
	}
	if err := expectZeroVoicevox("after catalog sync"); err != nil {
		return err
	}
	fmt.Printf("smoke: catalog sync OK (%d styles, 0 running voicevox-go)\n", styleCount)
	return nil
}

// 2. Open JTalk synthesis uses resident ojt-worker and must NOT spawn voicevox-go.
func smokeOpenJTalkWorker(ctx context.Context, voiceBot *bot.Bot, wantUID, euid int) error {
	ojtBlob, ojtHit, err := voiceBot.Router().Synthesize(ctx, speech.SynthesisRequest{
		Provider:      speech.ProviderOpenJTalk,
		VoiceID:       speech.DefaultOpenJTalkVoiceID,
		Text:          "テストです",
		SpeedScale:    1.0,
		VolumePercent: 100,
	})
	if err != nil || len(ojtBlob) == 0 {
		return fmt.Errorf("openjtalk synthesize failed: hit=%v len=%d err=%w", ojtHit, len(ojtBlob), err)
	}
	if !voiceBot.OpenJTalk().UsingWorker() {
		return errors.New("expected OpenJTalkProvider to use resident ojt-worker")
	}
	ojtChild, err := verifyWorkerProcess("ojt-worker", findOpenJTalkWorkerProcesses, wantUID, euid)
	if err != nil {
		return err
	}
	if err := expectZeroVoicevox("after openjtalk"); err != nil {
		return err
	}
	if voiceBot.Chibi().IsLoaded() {
		return errors.New("expected Chibi-TTS unloaded after startup and Open JTalk synthesis")
	}
	if ojtBlob75, ojtHit75, err := voiceBot.Router().Synthesize(ctx, speech.SynthesisRequest{
		Provider:      speech.ProviderOpenJTalk,
		VoiceID:       speech.DefaultOpenJTalkVoiceID,
		Text:          "テストです",
		SpeedScale:    1.0,
		VolumePercent: 75,
	}); err != nil || !ojtHit75 || len(ojtBlob75) == 0 {
		return fmt.Errorf("openjtalk vol75 canonical cache rescale failed: hit=%v len=%d err=%w", ojtHit75, len(ojtBlob75), err)
	}
	fmt.Printf("smoke: openjtalk OK (%d opus bytes, pid=%d, uid=%d, vol75 rescale hit, 0 running voicevox-go, chibi unloaded)\n", len(ojtBlob), ojtChild.PID, ojtChild.UID)
	return nil
}

// 2.5. Chibi-TTS out-of-process chibi-worker load, synthesis, canonical vol75 cache hit, UID/env isolation, and clean exit.
func smokeChibiWorker(ctx context.Context, voiceBot *bot.Bot, wantUID, euid int) error {
	if !voiceBot.Chibi().UsingWorker() {
		return errors.New("expected ChibiProvider to use out-of-process chibi-worker")
	}
	chibiReq := speech.SynthesisRequest{
		Provider:      speech.ProviderChibi,
		VoiceID:       speech.DefaultChibiVoiceID,
		Text:          "本日は1/4の確率で晴れです",
		SpeedScale:    1.0,
		VolumePercent: 100,
	}
	chibiBlob, chibiHit, err := voiceBot.Router().Synthesize(ctx, chibiReq)
	if err != nil || len(chibiBlob) == 0 || chibiHit {
		return fmt.Errorf("chibi synthesize failed: hit=%v len=%d err=%w", chibiHit, len(chibiBlob), err)
	}
	if !voiceBot.Chibi().IsLoaded() {
		return errors.New("expected Chibi-TTS loaded after first synthesis")
	}
	chibiChild, err := verifyWorkerProcess("chibi-worker", findChibiWorkerProcesses, wantUID, euid)
	if err != nil {
		return err
	}
	if err := expectZeroVoicevox("after chibi"); err != nil {
		return err
	}
	if _, hit2, err := voiceBot.Router().Synthesize(ctx, chibiReq); err != nil || !hit2 {
		return fmt.Errorf("expected chibi cache hit on repeat: hit=%v err=%w", hit2, err)
	}
	chibiReq75 := chibiReq
	chibiReq75.VolumePercent = 75
	if chibiBlob75, hit75, err := voiceBot.Router().Synthesize(ctx, chibiReq75); err != nil || !hit75 || len(chibiBlob75) == 0 {
		return fmt.Errorf("chibi vol75 canonical cache rescale failed: hit=%v len=%d err=%w", hit75, len(chibiBlob75), err)
	}
	voiceBot.Chibi().UnloadNow()
	if voiceBot.Chibi().IsLoaded() {
		return errors.New("expected Chibi-TTS unloaded after UnloadNow")
	}
	if remChibi, err := findChibiWorkerProcesses(); err != nil {
		return fmt.Errorf("scan /proc after chibi unload: %w", err)
	} else if len(remChibi) != 0 {
		return fmt.Errorf("expected 0 chibi-worker processes after UnloadNow, found %+v", remChibi)
	}
	fmt.Printf("smoke: chibi OK (%d opus bytes, pid=%d, uid=%d, vol75 rescale hit, worker exited, 0 running voicevox-go)\n",
		len(chibiBlob), chibiChild.PID, chibiChild.UID)
	return nil
}

// 3. Join stub VC + VOICEVOX synthesis, streaming, residency policy, env isolation, and telemetry verification.
func smokeVoicevoxWorker(ctx context.Context, cfg AppConfig, voiceBot *bot.Bot, wantUID, euid int) error {
	voiceBot.Pipeline().SetVoiceManager(smokeVoiceMgr{}, snowflake.ID(999))
	ready := make(chan error, 1)
	if err := voiceBot.Pipeline().Join(ctx, snowflake.ID(1), snowflake.ID(10), snowflake.ID(100), map[snowflake.ID]struct{}{snowflake.ID(42): {}}, func(err error) {
		ready <- err
	}); err != nil {
		return fmt.Errorf("pipeline join: %w", err)
	}
	if err := <-ready; err != nil {
		return fmt.Errorf("pipeline join open: %w", err)
	}

	vvBlob, vvHit, err := voiceBot.Router().Synthesize(ctx, speech.SynthesisRequest{
		Provider:      speech.ProviderVoicevox,
		StyleID:       speech.DefaultStyleID,
		Text:          "ずんだもんです",
		SpeedScale:    1.0,
		VolumePercent: 100,
	})
	if err != nil || len(vvBlob) == 0 {
		return fmt.Errorf("voicevox synthesize failed: hit=%v len=%d err=%w", vvHit, len(vvBlob), err)
	}

	// Cross-guild canonical vol100 cache sharing: different volume must hit cache via in-process libopus rescale.
	vvBlob75, vvHit75, err := voiceBot.Router().Synthesize(ctx, speech.SynthesisRequest{
		Provider:      speech.ProviderVoicevox,
		StyleID:       speech.DefaultStyleID,
		Text:          "ずんだもんです",
		SpeedScale:    1.0,
		VolumePercent: 75,
	})
	if err != nil || !vvHit75 || len(vvBlob75) == 0 {
		return fmt.Errorf("voicevox vol75 canonical cache rescale failed: hit=%v len=%d err=%w", vvHit75, len(vvBlob75), err)
	}

	// Verify single-pass buffered synthesis (PreferBuffered=true -> stream=false) end-to-end.
	vvBufBlob, vvBufHit, err := voiceBot.Router().Synthesize(ctx, speech.SynthesisRequest{
		Provider:       speech.ProviderVoicevox,
		StyleID:        speech.DefaultStyleID,
		Text:           "シングルパス合成の確認です",
		SpeedScale:     1.0,
		VolumePercent:  100,
		PreferBuffered: true,
	})
	if err != nil || vvBufHit || len(vvBufBlob) == 0 {
		return fmt.Errorf("voicevox PreferBuffered synthesize failed: hit=%v len=%d err=%w", vvBufHit, len(vvBufBlob), err)
	}

	// Verify progressive streaming synthesis directly against embedded voicevox-go.
	vvStream, vvStreamHit, err := voiceBot.Router().SynthesizeStream(ctx, speech.SynthesisRequest{
		Provider:      speech.ProviderVoicevox,
		StyleID:       speech.DefaultStyleID,
		Text:          "これはストリーミング再生の動作を確認するための少し長めのテスト文章です。",
		SpeedScale:    1.0,
		VolumePercent: 100,
	})
	if err != nil || vvStreamHit {
		return fmt.Errorf("voicevox SynthesizeStream failed: hit=%v err=%w", vvStreamHit, err)
	}
	defer vvStream.Close()
	if err := vvStream.WaitPrebuffer(ctx, 1); err != nil {
		return fmt.Errorf("voicevox stream prebuffer failed: %w", err)
	}
	var streamedFrames int
	for {
		frame, ok, fErr := vvStream.TryNextFrame()
		if ok && len(frame) > 0 {
			streamedFrames++
			continue
		}
		if errors.Is(fErr, io.EOF) {
			break
		}
		if fErr != nil {
			return fmt.Errorf("voicevox stream frame error: %w", fErr)
		}
		select {
		case <-vvStream.UpstreamDone():
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	vvStream.Close()
	if streamedFrames == 0 {
		return errors.New("voicevox SynthesizeStream produced 0 frames")
	}

	child, err := verifyWorkerProcess("voicevox-go", findVoicevoxProcesses, wantUID, euid)
	if err != nil {
		return err
	}

	sup := voiceBot.VoicevoxSupervisor()
	if sup == nil {
		return errors.New("expected non-nil VoicevoxSupervisor")
	}
	if err := voiceBot.Residency().ApplyCurrentPolicy(ctx); err != nil {
		return fmt.Errorf("apply residency policy: %w", err)
	}
	expectedPolicy := voiceBot.Residency().CurrentPolicy()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/v1/status", nil)
	if err != nil {
		return err
	}
	resp, err := sup.HTTPClient().Do(req)
	if err != nil {
		return fmt.Errorf("GET /v1/status: %w", err)
	}
	statusBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET /v1/status HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(statusBody)))
	}
	var stResp struct {
		Allocator              string  `json:"allocator"`
		BaseSlots              int     `json:"base_slots"`
		MaxSlots               int     `json:"max_slots"`
		BaseIdleTTLSeconds     float64 `json:"base_idle_ttl_seconds"`
		BurstIdleTTLSeconds    float64 `json:"burst_idle_ttl_seconds"`
		MaxRSSMB               int     `json:"max_rss_mb"`
		PurgeOnEvict           bool    `json:"purge_on_evict"`
		FreeOSMemOnIdle        bool    `json:"free_os_mem_on_idle"`
		ConcurrentSessions     bool    `json:"concurrent_sessions"`
		MaxConcurrentSynth     int     `json:"max_concurrent_synth"`
		SynthConcurrencyPerVVM int     `json:"synth_concurrency_per_vvm"`
		InFlight               int     `json:"in_flight"`
	}
	if err := json.Unmarshal(statusBody, &stResp); err != nil {
		return fmt.Errorf("decode /v1/status: %w (%s)", err, string(statusBody))
	}
	if !strings.Contains(strings.ToLower(stResp.Allocator), "jemalloc") {
		return fmt.Errorf("expected jemalloc allocator in /v1/status, got %q (body: %s)", stResp.Allocator, string(statusBody))
	}
	if stResp.BaseSlots != expectedPolicy.BaseSlots ||
		stResp.MaxSlots != expectedPolicy.MaxSlots ||
		stResp.BaseIdleTTLSeconds != expectedPolicy.BaseIdleTTLSeconds ||
		stResp.BurstIdleTTLSeconds != expectedPolicy.BurstIdleTTLSeconds ||
		stResp.MaxRSSMB != expectedPolicy.MaxRSSMB ||
		stResp.PurgeOnEvict != expectedPolicy.PurgeOnEvict ||
		stResp.FreeOSMemOnIdle != expectedPolicy.FreeOSMemOnIdle {
		return fmt.Errorf("unexpected /v1/status pool policy: got=%+v want=%+v (body: %s)", stResp, expectedPolicy, string(statusBody))
	}
	wantPerWorker := cfg.VoicevoxConcurrentPerWorker
	if !cfg.VoicevoxConcurrentSessions {
		wantPerWorker = 1
	}
	if stResp.ConcurrentSessions != cfg.VoicevoxConcurrentSessions ||
		stResp.MaxConcurrentSynth != wantPerWorker ||
		stResp.SynthConcurrencyPerVVM != wantPerWorker ||
		stResp.InFlight != 0 {
		return fmt.Errorf("unexpected /v1/status concurrency state (check voicevox-go image >= 0.6.4): got={concurrent=%v max_synth=%d per_vvm=%d in_flight=%d} want={concurrent=%v max_synth=%d per_vvm=%d in_flight=0} (body: %s)",
			stResp.ConcurrentSessions, stResp.MaxConcurrentSynth, stResp.SynthConcurrencyPerVVM, stResp.InFlight,
			cfg.VoicevoxConcurrentSessions, wantPerWorker, wantPerWorker, string(statusBody))
	}

	envCheck := "skipped (EACCES)"
	if child.EnvironReadable {
		envCheck = "verified"
		var vvTmpDir, vvCacheDir string
		for _, kv := range child.Environ {
			if v, ok := strings.CutPrefix(kv, "TMPDIR="); ok {
				vvTmpDir = v
			}
			if v, ok := strings.CutPrefix(kv, "VV_LAZY_CACHE_DIR="); ok {
				vvCacheDir = v
			}
		}
		if vvTmpDir != "" && vvCacheDir != "" && vvTmpDir == vvCacheDir {
			return fmt.Errorf("expected voicevox-go TMPDIR decoupled from VV_LAZY_CACHE_DIR, both=%q", vvTmpDir)
		}
	}
	fmt.Printf("smoke: voicevox OK (%d opus bytes, pid=%d, uid=%d, allocator=%s, max_slots=%d, base_idle_ttl=%.0fs, concurrent=%v, per_vvm=%d, env=%s)\n",
		len(vvBlob), child.PID, child.UID, stResp.Allocator, stResp.MaxSlots, stResp.BaseIdleTTLSeconds, stResp.ConcurrentSessions, stResp.SynthConcurrencyPerVVM, envCheck)

	telSnap, err := voiceBot.TelemetrySnapshot(ctx)
	if err != nil {
		return fmt.Errorf("telemetry snapshot: %w", err)
	}
	vvTel := telSnap.CurrentWindow.Providers[speech.ProviderVoicevox]
	if vvTel.Requests < 1 || vvTel.AudioMsSum <= 0 || vvTel.VVMLoads < 1 {
		return fmt.Errorf("unexpected voicevox telemetry after synthesis: %+v", vvTel)
	}
	if !telSnap.Runtime.VoicevoxRunning {
		return errors.New("expected telemetry runtime voicevox_running=true while active")
	}
	fmt.Printf("smoke: telemetry OK (vv_requests=%d, vv_audio_ms=%d, vv_vvm_loads=%d, vv_rtf=%.3f)\n",
		vvTel.Requests, vvTel.AudioMsSum, vvTel.VVMLoads, vvTel.RTF)
	return nil
}

// 4. Leave all VCs -> voicevox-go and ojt-worker must exit cleanly after stop grace.
func smokeGracefulStop(ctx context.Context, cfg AppConfig, voiceBot *bot.Bot) error {
	if !voiceBot.Pipeline().Leave(ctx, snowflake.ID(1)) {
		return errors.New("pipeline leave returned false")
	}
	sup := voiceBot.VoicevoxSupervisor()
	ojtSup := voiceBot.OpenJTalk().Supervisor()
	waitGrace := max(cfg.VoicevoxStopGrace, cfg.OpenJTalkStopGrace)
	deadline := time.Now().Add(waitGrace + 10*time.Second)
	for time.Now().Before(deadline) {
		vvP, err := findVoicevoxProcesses()
		if err != nil {
			return fmt.Errorf("scan /proc waiting for voicevox exit: %w", err)
		}
		ojtP, err := findOpenJTalkWorkerProcesses()
		if err != nil {
			return fmt.Errorf("scan /proc waiting for ojt-worker exit: %w", err)
		}
		if len(vvP) == 0 && !sup.IsRunning() && len(ojtP) == 0 && (ojtSup == nil || !ojtSup.IsRunning()) {
			fmt.Println("smoke: graceful stop OK (0 running voicevox-go, 0 running ojt-worker)")
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	remainingVV, _ := findVoicevoxProcesses()
	remainingOJT, _ := findOpenJTalkWorkerProcesses()
	return fmt.Errorf("timed out waiting for workers to exit after Leave (voicevox=%+v running=%v, ojt=%+v running=%v)",
		remainingVV, sup.IsRunning(), remainingOJT, ojtSup != nil && ojtSup.IsRunning())
}
