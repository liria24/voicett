package bot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

func TestEmbeddedStartupCatalogSyncRunsOnlyWhenChanged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close(ctx)

	b := NewBot(Config{
		Voicevox: VoicevoxConfig{
			Mode:      speech.VoicevoxModeEmbedded,
			Bin:       os.Args[0],
			VVMTier:   "commercial",
			StopGrace: 100 * time.Millisecond,
		},
	}, st, nil, nil)
	defer func() { _ = b.Shutdown(context.Background()) }()

	fp, err := b.VoicevoxSupervisor().BinaryFingerprint()
	if err != nil {
		t.Fatalf("BinaryFingerprint: %v", err)
	}
	meta := store.CatalogMeta{
		VVMTier:        "commercial",
		BinFingerprint: fp,
		SyncedAt:       time.Now().UTC(),
	}
	if err := b.Catalog().UpdateFromSpeakersWithMeta(ctx, []speech.Style{
		{ID: 3, SpeakerName: "ずんだもん", StyleName: "ノーマル", SpeakerUUID: "z"},
	}, meta); err != nil {
		t.Fatalf("seed catalog meta: %v", err)
	}

	// Matching (vvm_tier, bin_fingerprint) must skip spawning --dump-speakers entirely.
	if err := b.SyncEmbeddedCatalogOnStartup(ctx); err != nil {
		t.Fatalf("expected unchanged catalog metadata to skip --dump-speakers, got %v", err)
	}

	// Changing vvm_tier must trigger DumpSpeakers execution (which fails here because os.Args[0] is not voicevox-go).
	meta.VVMTier = "full"
	if err := st.UpsertCatalogMeta(ctx, meta); err != nil {
		t.Fatalf("UpsertCatalogMeta: %v", err)
	}
	if err := b.SyncEmbeddedCatalogOnStartup(ctx); err == nil {
		t.Fatal("expected SyncEmbeddedCatalogOnStartup to invoke --dump-speakers when vvm_tier changed")
	}
}

func TestDelayedPrewarmSkippedWhenDisconnectedAndRollsBackLease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close(ctx)

	type prewarmReq struct {
		StyleIDs  []int `json:"style_ids"`
		Unclaimed bool  `json:"unclaimed"`
	}
	var (
		totalHits    atomic.Int32
		prewarmMu    sync.Mutex
		prewarmCalls []prewarmReq
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		totalHits.Add(1)
		switch r.URL.Path {
		case "/version":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`"0.17.1"`))
		case "/v1/prewarm":
			var req prewarmReq
			_ = json.NewDecoder(r.Body).Decode(&req)
			prewarmMu.Lock()
			prewarmCalls = append(prewarmCalls, req)
			prewarmMu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: srv.URL}}, st, nil, nil)
	b.pipeline.SetVoiceManager(fakeVoiceMgr{}, snowflake.ID(999))
	defer func() { _ = b.Shutdown(ctx) }()

	guildID := snowflake.ID(100)
	guildID2 := snowflake.ID(101)
	vcID := snowflake.ID(200)
	tcID := snowflake.ID(300)
	userVV := snowflake.ID(2)

	_ = st.UpsertGuildSettings(ctx, store.GuildSettings{
		GuildID: guildID.String(), DefaultProvider: speech.ProviderOpenJTalk, DefaultVoiceID: "mei_normal",
		StyleID: 3, SpeedScale: 1.0, VolumePercent: 100, MaxChars: 90, AutoReadTextInVoice: false,
	})
	_ = st.UpsertUserPref(ctx, store.UserPref{
		GuildID: guildID.String(), UserID: userVV.String(), Provider: speech.ProviderVoicevox, StyleID: 14, SpeedScale: 1.0,
	})

	// 1. Disconnected delayed /join prewarm must skip HTTP and leave cooldown unlocked.
	b.runJoinPrewarm(guildID, 14)
	b.handleJoinPrewarm(guildID, userVV)
	time.Sleep(50 * time.Millisecond)
	if got := totalHits.Load(); got != 0 {
		t.Fatalf("expected 0 HTTP hits when disconnected during join prewarm, got %d", got)
	}
	probeLease, ok := b.prewarm.TryAcquirePrewarm(14)
	if !ok {
		t.Fatal("expected prewarm cooldown unlocked after disconnected join prewarm")
	}
	b.prewarm.Rollback(probeLease)

	// 2. Single active VC: runJoinPrewarm always sends unclaimed=true so VV_UNCLAIMED_PREWARM_TTL applies.
	ready := make(chan error, 1)
	if err := b.pipeline.Join(ctx, guildID, vcID, tcID, map[snowflake.ID]struct{}{userVV: {}}, func(err error) { ready <- err }); err != nil {
		t.Fatalf("Join: %v", err)
	}
	<-ready
	b.runJoinPrewarm(guildID, 14)

	// 3. Multi-VC (activeVCs > 1): runJoinPrewarm also sends unclaimed=true so joining never evicts MinDwell slots.
	ready2 := make(chan error, 1)
	if err := b.pipeline.Join(ctx, guildID2, vcID+1, tcID+1, map[snowflake.ID]struct{}{userVV: {}}, func(err error) { ready2 <- err }); err != nil {
		t.Fatalf("Join guild 2: %v", err)
	}
	<-ready2
	b.runJoinPrewarm(guildID2, 22)

	prewarmMu.Lock()
	if len(prewarmCalls) != 2 {
		prewarmMu.Unlock()
		t.Fatalf("expected 2 /v1/prewarm calls, got %+v", prewarmCalls)
	}
	if !prewarmCalls[0].Unclaimed || prewarmCalls[0].StyleIDs[0] != 14 {
		prewarmMu.Unlock()
		t.Fatalf("expected single-VC join prewarm unclaimed=true style=14, got %+v", prewarmCalls[0])
	}
	if !prewarmCalls[1].Unclaimed || prewarmCalls[1].StyleIDs[0] != 22 {
		prewarmMu.Unlock()
		t.Fatalf("expected multi-VC join prewarm unclaimed=true style=22, got %+v", prewarmCalls[1])
	}
	prewarmMu.Unlock()

	// 4. DisableJoinPrewarm=true skips /join prewarm completely even when connected.
	// Use an isolated server so async residency policy updates from bot `b` cannot race with this check.
	var noPrewarmHits atomic.Int32
	noPrewarmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		noPrewarmHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer noPrewarmSrv.Close()

	bNoPrewarm := NewBot(Config{
		DisableJoinPrewarm: true,
		Voicevox:           VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: noPrewarmSrv.URL},
	}, st, nil, nil)
	defer func() { _ = bNoPrewarm.Shutdown(context.Background()) }()
	bNoPrewarm.pipeline.SetVoiceManager(fakeVoiceMgr{}, snowflake.ID(999))
	readyNoPrewarm := make(chan error, 1)
	if err := bNoPrewarm.pipeline.Join(ctx, guildID, vcID, tcID, map[snowflake.ID]struct{}{userVV: {}}, func(err error) { readyNoPrewarm <- err }); err != nil {
		t.Fatalf("Join bNoPrewarm: %v", err)
	}
	<-readyNoPrewarm
	bNoPrewarm.handleJoinPrewarm(guildID, userVV)
	time.Sleep(50 * time.Millisecond)
	if got := noPrewarmHits.Load(); got != 0 {
		t.Fatalf("expected DisableJoinPrewarm=true to send 0 HTTP calls, got %d", got)
	}
}

func TestInFlightPrewarmCanceledOnGuildLeaveAndZeroVC(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close(ctx)

	var (
		mu       sync.Mutex
		started  = make(map[int]chan struct{})
		canceled = make(map[int]chan struct{})
	)
	for _, id := range []int{11, 22} {
		started[id] = make(chan struct{}, 1)
		canceled[id] = make(chan struct{})
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`"0.17.1"`))
		case "/v1/prewarm":
			var req struct {
				StyleIDs []int `json:"style_ids"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			id := req.StyleIDs[0]
			mu.Lock()
			sCh := started[id]
			cCh := canceled[id]
			mu.Unlock()
			select {
			case sCh <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			close(cCh)
		case "/v1/unload":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: srv.URL}}, st, nil, nil)
	b.pipeline.SetVoiceManager(fakeVoiceMgr{}, snowflake.ID(999))
	defer func() { _ = b.Shutdown(ctx) }()

	g1, g2 := snowflake.ID(101), snowflake.ID(102)
	r1 := make(chan error, 1)
	r2 := make(chan error, 1)
	_ = b.pipeline.Join(ctx, g1, 201, 301, map[snowflake.ID]struct{}{1: {}}, func(err error) { r1 <- err })
	_ = b.pipeline.Join(ctx, g2, 202, 302, map[snowflake.ID]struct{}{2: {}}, func(err error) { r2 <- err })
	<-r1
	<-r2

	done1 := make(chan struct{})
	go func() {
		defer close(done1)
		b.runJoinPrewarm(g1, 11)
	}()
	done2 := make(chan struct{})
	go func() {
		defer close(done2)
		b.runJoinPrewarm(g2, 22)
	}()

	select {
	case <-started[11]:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for guild 1 prewarm start")
	}
	select {
	case <-started[22]:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for guild 2 prewarm start")
	}

	// Leaving guild 1 cancels ONLY guild 1's prewarm and rolls back its prewarm lease.
	if !b.pipeline.Leave(ctx, g1) {
		t.Fatal("Leave(g1) returned false")
	}
	select {
	case <-canceled[11]:
	case <-time.After(time.Second):
		t.Fatal("expected guild 1 prewarm canceled on Leave(g1)")
	}
	select {
	case <-done1:
	case <-time.After(time.Second):
		t.Fatal("expected runJoinPrewarm(g1) to return after cancel")
	}
	select {
	case <-canceled[22]:
		t.Fatal("guild 2 prewarm must NOT be canceled when only guild 1 leaves")
	case <-time.After(50 * time.Millisecond):
	}
	if probe, ok := b.prewarm.TryAcquirePrewarm(11); !ok {
		t.Fatal("expected guild 1 prewarm lease rolled back after cancel")
	} else {
		b.prewarm.Rollback(probe)
	}

	// Leaving guild 2 (0-VC transition) cancels guild 2's prewarm promptly.
	if !b.pipeline.Leave(ctx, g2) {
		t.Fatal("Leave(g2) returned false")
	}
	select {
	case <-canceled[22]:
	case <-time.After(time.Second):
		t.Fatal("expected guild 2 prewarm canceled on 0-VC transition")
	}
	select {
	case <-done2:
	case <-time.After(time.Second):
		t.Fatal("expected runJoinPrewarm(g2) to return after cancel")
	}
}

func TestRunJoinPrewarmDeduplicatesConcurrentCalls(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`"0.17.1"`))
		case "/v1/prewarm":
			if hits.Add(1) == 1 {
				select {
				case entered <- struct{}{}:
				default:
				}
				<-release
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"results":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close(context.Background()) }()

	b := NewBot(Config{Voicevox: VoicevoxConfig{URL: srv.URL}}, st, nil, nil)
	defer func() { _ = b.Shutdown(context.Background()) }()
	b.pipeline.SetVoiceManager(fakeVoiceMgr{}, snowflake.ID(999))
	ready := make(chan error, 1)
	if err := b.pipeline.Join(context.Background(), 100, 200, 300, map[snowflake.ID]struct{}{1: {}}, func(err error) { ready <- err }); err != nil {
		t.Fatal(err)
	}
	<-ready

	var wg sync.WaitGroup
	// Launch leader first and wait until it holds the prewarm HTTP call, then launch 5 concurrent callers.
	wg.Go(func() {
		b.runJoinPrewarm(100, 77)
	})
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("timed out waiting for first prewarm call")
	}
	for range 5 {
		wg.Go(func() {
			b.runJoinPrewarm(100, 77)
		})
	}
	close(release)
	wg.Wait()
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected concurrent runJoinPrewarm deduplicated to 1 HTTP call, got %d", got)
	}
}

func TestChibiTTSPrewarmSkipsVoicevox(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close(ctx)

	var vvPrewarmHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version", "/v1/prewarm":
			vvPrewarmHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		case "/v1/unload":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	b := NewBot(Config{
		Voicevox: VoicevoxConfig{
			Mode: speech.VoicevoxModeRemote,
			URL:  srv.URL,
		},
		Chibi: ChibiConfig{
			ModelsDir: t.TempDir(),
			StopGrace: 50 * time.Millisecond,
		},
	}, st, nil, nil)
	b.pipeline.SetVoiceManager(fakeVoiceMgr{}, snowflake.ID(999))
	defer func() { _ = b.Shutdown(ctx) }()

	guildID := snowflake.ID(700)
	vcID := snowflake.ID(701)
	tcID := snowflake.ID(702)
	userChibi := snowflake.ID(703)

	if err := st.UpsertGuildSettings(ctx, store.GuildSettings{
		GuildID: guildID.String(), DefaultProvider: speech.ProviderOpenJTalk, DefaultVoiceID: speech.DefaultOpenJTalkVoiceID,
		StyleID: speech.DefaultStyleID, SpeedScale: 1.0, VolumePercent: 100, MaxChars: 90,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertUserPref(ctx, store.UserPref{
		GuildID: guildID.String(), UserID: userChibi.String(), Provider: speech.ProviderChibi, VoiceID: "mio", SpeedScale: 1.0,
	}); err != nil {
		t.Fatal(err)
	}

	ready := make(chan error, 1)
	if err := b.pipeline.Join(ctx, guildID, vcID, tcID, map[snowflake.ID]struct{}{userChibi: {}}, func(err error) { ready <- err }); err != nil {
		t.Fatalf("Join: %v", err)
	}
	<-ready

	if b.Chibi().IsLoaded() {
		t.Fatal("expected ChibiProvider unloaded before first prewarm or synthesis")
	}

	b.handleJoinPrewarm(guildID, userChibi)
	time.Sleep(100 * time.Millisecond)

	if got := vvPrewarmHits.Load(); got != 0 {
		t.Fatalf("expected 0 voicevox-go prewarm/version hits for Chibi user, got %d", got)
	}
	if b.Chibi().IsLoaded() {
		t.Fatal("expected ChibiProvider to remain unloaded when model files are missing")
	}

	// Leaving last VC (0-VC transition) schedules Chibi unload without panicking.
	if !b.pipeline.Leave(ctx, guildID) {
		t.Fatal("expected Leave to return true")
	}
	time.Sleep(80 * time.Millisecond)
	if b.Chibi().IsLoaded() {
		t.Fatal("expected ChibiProvider unloaded after 0-VC transition")
	}
}

func TestSingleEngineModeMutualExclusion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close(ctx)

	var unloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`"0.17.1"`))
		case "/v1/prewarm":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		case "/v1/unload":
			unloads.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Provide a stub non-executable chibi-worker binary so ChibiSupervisor is wired and invokes
	// BeforeStart (EngineArbiter) right before spawn without launching any child process.
	workerBin := filepath.Join(t.TempDir(), "chibi-worker-stub")
	if err := os.WriteFile(workerBin, []byte("stub"), 0o600); err != nil {
		t.Fatalf("write chibi worker stub: %v", err)
	}

	// SingleEngineMode enabled with long cooldown -> within cooldown, must NOT unload voicevox (prevents thrashing).
	bCooldown := NewBot(Config{
		Voicevox: VoicevoxConfig{
			Mode: speech.VoicevoxModeRemote,
			URL:  srv.URL,
		},
		Chibi: ChibiConfig{
			ModelsDir: t.TempDir(),
			WorkerBin: workerBin,
		},
		Residency: ResidencyConfig{
			SingleEngineMode:     true,
			SingleEngineCooldown: 10 * time.Second,
		},
	}, st, nil, nil)
	defer func() { _ = bCooldown.Shutdown(ctx) }()

	if err := bCooldown.voicevox.Prewarm(ctx, []int{3}, false); err != nil {
		t.Fatalf("voicevox Prewarm: %v", err)
	}
	_ = bCooldown.Chibi().Prewarm(ctx)
	if got := unloads.Load(); got != 0 {
		t.Fatalf("expected 0 unloads within cooldown, got %d", got)
	}

	// SingleEngineMode enabled with immediate (1ns) cooldown -> Chibi cold load BeforeLoad hook unloads idle voicevox.
	bEvict := NewBot(Config{
		Voicevox: VoicevoxConfig{
			Mode: speech.VoicevoxModeRemote,
			URL:  srv.URL,
		},
		Chibi: ChibiConfig{
			ModelsDir: t.TempDir(),
			WorkerBin: workerBin,
		},
		Residency: ResidencyConfig{
			SingleEngineMode:     true,
			SingleEngineCooldown: time.Nanosecond,
		},
	}, st, nil, nil)
	defer func() { _ = bEvict.Shutdown(ctx) }()

	if err := bEvict.voicevox.Prewarm(ctx, []int{3}, false); err != nil {
		t.Fatalf("voicevox Prewarm (evict): %v", err)
	}
	_ = bEvict.Chibi().Prewarm(ctx)
	if got := unloads.Load(); got != 1 {
		t.Fatalf("expected 1 unload after cooldown, got %d", got)
	}

	// SingleEngineMode disabled: never unloads voicevox when Chibi attempts cold load.
	unloads.Store(0)
	bOff := NewBot(Config{
		Voicevox: VoicevoxConfig{
			Mode: speech.VoicevoxModeRemote,
			URL:  srv.URL,
		},
		Chibi: ChibiConfig{
			ModelsDir: t.TempDir(),
			WorkerBin: workerBin,
		},
		Residency: ResidencyConfig{
			SingleEngineMode:     false,
			SingleEngineCooldown: time.Nanosecond,
		},
	}, st, nil, nil)
	defer func() { _ = bOff.Shutdown(ctx) }()

	if err := bOff.voicevox.Prewarm(ctx, []int{3}, false); err != nil {
		t.Fatalf("voicevox Prewarm (disabled): %v", err)
	}
	time.Sleep(30 * time.Millisecond)
	_ = bOff.Chibi().Prewarm(ctx)
	if got := unloads.Load(); got != 0 {
		t.Fatalf("expected 0 unloads when SingleEngineMode is disabled, got %d", got)
	}
}

func TestDynamicSingleEngineModeAndSessionLeftHook(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close(ctx)

	var unloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`"0.17.1"`))
		case "/v1/prewarm":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		case "/v1/pool/policy":
			w.WriteHeader(http.StatusNotFound)
		case "/v1/unload":
			unloads.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	b := NewBot(Config{
		Voicevox: VoicevoxConfig{
			Mode: speech.VoicevoxModeRemote,
			URL:  srv.URL,
		},
		Chibi: ChibiConfig{ModelsDir: t.TempDir()},
		Residency: ResidencyConfig{
			SingleEngineMode:     true,
			SingleEngineCooldown: 10 * time.Millisecond,
		},
	}, st, nil, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	if err := b.voicevox.Prewarm(ctx, []int{3}, false); err != nil {
		t.Fatalf("voicevox Prewarm: %v", err)
	}
	time.Sleep(25 * time.Millisecond)

	// Simulate 2 active VCs -> mutual exclusion turns OFF.
	b.Residency().OnSessionsChanged(2)
	if b.Residency().ShouldEnforceSingleEngine() {
		t.Fatal("expected single-engine OFF at 2 VCs")
	}
	_ = b.Chibi().Prewarm(ctx)
	if got := unloads.Load(); got != 0 {
		t.Fatalf("expected 0 unloads with 2 active VCs, got %d", got)
	}

	// Join 2 guilds via Pipeline and leave 1 -> onSessionLeft notifies ResidencyController.
	b.Pipeline().SetVoiceManager(fakeVoiceMgr{}, snowflake.ID(999))
	_ = b.Pipeline().Join(ctx, snowflake.ID(1), snowflake.ID(10), snowflake.ID(100), map[snowflake.ID]struct{}{snowflake.ID(42): {}}, nil)
	_ = b.Pipeline().Join(ctx, snowflake.ID(2), snowflake.ID(20), snowflake.ID(200), map[snowflake.ID]struct{}{snowflake.ID(43): {}}, nil)
	if b.Residency().ShouldEnforceSingleEngine() {
		t.Fatal("expected single-engine OFF after joining 2 guilds")
	}
	b.Pipeline().Leave(ctx, snowflake.ID(2))
	if !b.Residency().ShouldEnforceSingleEngine() {
		t.Fatal("expected single-engine re-enabled after dropping back to 1 guild via Leave")
	}
}
