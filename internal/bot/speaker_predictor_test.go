package bot

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

func TestSpeakerPredictorEWMADecayPersistenceAndRanking(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close(ctx) }()

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	pred := newSpeakerPredictor(st, func() time.Time { return now }, nil)

	// Clean FlushAll writes zero rows.
	if err := pred.FlushAll(ctx); err != nil {
		t.Fatalf("clean FlushAll: %v", err)
	}

	// Record 2 utterances for userA at t0, then advance exactly 7 days (1 half-life) and record 1 more.
	pred.RecordUsage("100", "200")
	pred.RecordUsage("100", "200") // score = 2.0
	now = now.Add(7 * 24 * time.Hour)
	pred.RecordUsage("100", "200") // decayed 2.0*0.5 = 1.0, +1.0 = 2.0

	if err := pred.FlushGuild(ctx, "100"); err != nil {
		t.Fatalf("FlushGuild: %v", err)
	}

	// Reload into a fresh predictor instance from SQLite.
	pred2 := newSpeakerPredictor(st, func() time.Time { return now }, nil)
	pred2.EnsureGuildLoaded(ctx, "100")

	callerID := snowflake.ID(101)
	mutedHistID := snowflake.ID(200)
	deafID := snowflake.ID(300)

	members := []vcMemberVoiceState{
		{UserID: callerID, SelfMute: false},
		{UserID: mutedHistID, SelfMute: true},
		{UserID: deafID, SelfDeaf: true},
	}
	ranked := pred2.RankCandidates("100", callerID, members, func(uid snowflake.ID) (speech.SynthesisRequest, string, bool) {
		switch uid {
		case mutedHistID:
			return speech.SynthesisRequest{Provider: speech.ProviderVoicevox, StyleID: 8}, "guild_override", true
		case callerID:
			return speech.SynthesisRequest{Provider: speech.ProviderVoicevox, StyleID: 3}, "guild_default", true
		default:
			return speech.SynthesisRequest{Provider: speech.ProviderVoicevox, StyleID: 14}, "guild_default", true
		}
	})
	if len(ranked) != 3 {
		t.Fatalf("expected 3 ranked candidates, got %d", len(ranked))
	}
	if ranked[0].UserID != mutedHistID {
		t.Fatalf("expected muted+history user first, got %+v", ranked)
	}
	if ranked[1].UserID != callerID {
		t.Fatalf("expected caller second, got %+v", ranked)
	}
	if ranked[2].UserID != deafID || ranked[2].Score >= 0 {
		t.Fatalf("expected deafened user last with negative score, got %+v", ranked[2])
	}

	// Verify EWMA decay helper math explicitly.
	half := decayedEWMAScore(10.0, now.Add(-7*24*time.Hour), now)
	if math.Abs(half-5.0) > 0.001 {
		t.Fatalf("expected 7d half-life decay 10->5, got %v", half)
	}

	// DeleteGuild removes persisted rows.
	pred2.DeleteGuild(ctx, "100")
	rows, err := st.ListGuildUserTTSActivity(ctx, "100", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("expected 0 activity rows after DeleteGuild, got %+v", rows)
	}
}

func TestJoinPredictBatchPrewarmAndSingleEngineGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close(ctx) }()

	type prewarmReq struct {
		StyleIDs  []int `json:"style_ids"`
		Unclaimed bool  `json:"unclaimed"`
	}
	var (
		mu       sync.Mutex
		calls    []prewarmReq
		calledCh = make(chan prewarmReq, 4)
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`"0.17.1"`))
		case "/v1/prewarm":
			var req prewarmReq
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			calls = append(calls, req)
			mu.Unlock()
			calledCh <- req
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"results":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	b := NewBot(Config{
		Voicevox:  VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: srv.URL},
		Residency: ResidencyConfig{SingleEngineMode: true},
	}, st, nil, nil)
	defer func() { _ = b.Shutdown(context.Background()) }()
	b.pipeline.SetVoiceManager(fakeVoiceMgr{}, snowflake.ID(999))

	guildID := snowflake.ID(10001)
	callerID := snowflake.ID(20001)
	listenerID := snowflake.ID(20002)
	pendingID := snowflake.ID(20003)

	_ = st.UpsertGuildSettings(ctx, store.GuildSettings{
		GuildID:         guildID.String(),
		DefaultProvider: speech.ProviderVoicevox,
		StyleID:         3,
		SpeedScale:      1.0,
		AutoAssignVoice: true,
		MaxChars:        100,
		VolumePercent:   100,
	})
	_ = st.UpsertUserPref(ctx, store.UserPref{
		GuildID: guildID.String(), UserID: callerID.String(), Provider: speech.ProviderVoicevox, StyleID: 3, SpeedScale: 1.0,
	})
	_ = st.UpsertUserPref(ctx, store.UserPref{
		GuildID: guildID.String(), UserID: listenerID.String(), Provider: speech.ProviderVoicevox, StyleID: 8, SpeedScale: 1.0,
	})
	// pendingID has NO pref while AutoAssignVoice=true -> guild_auto_pending (must be skipped for VOICEVOX).

	ready := make(chan error, 1)
	if err := b.pipeline.Join(ctx, guildID, 30001, 40001, map[snowflake.ID]struct{}{callerID: {}, listenerID: {}, pendingID: {}}, func(e error) { ready <- e }); err != nil {
		t.Fatal(err)
	}
	<-ready

	b.handleJoinPrewarmWithMembers(guildID, callerID, []vcMemberVoiceState{
		{UserID: callerID, SelfMute: false},
		{UserID: listenerID, SelfMute: true},
		{UserID: pendingID, SelfMute: true},
	})

	select {
	case req := <-calledCh:
		if !req.Unclaimed {
			t.Fatalf("expected unclaimed=true, got %+v", req)
		}
		// listenerID (muted, +5.5) first -> style 8, callerID (+2.5) second -> style 3; pendingID skipped.
		if len(req.StyleIDs) != 2 || req.StyleIDs[0] != 8 || req.StyleIDs[1] != 3 {
			t.Fatalf("expected batch prewarm style_ids=[8, 3], got %+v", req.StyleIDs)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for predictive /join batch prewarm")
	}

	// Wait for runVoicevoxPrewarm to finish processing the HTTP 200 response and record pending predictions.
	deadline := time.Now().Add(time.Second)
	hitRecorded := false
	for time.Now().Before(deadline) {
		if b.prewarmCoord.ObserveSynthesis(guildID, speech.SynthesisRequest{Provider: speech.ProviderVoicevox, StyleID: 8}) {
			hitRecorded = true
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !hitRecorded {
		t.Fatal("expected first synthesis for style 8 to register a prewarm hit")
	}
	if b.prewarmCoord.ObserveSynthesis(guildID, speech.SynthesisRequest{Provider: speech.ProviderVoicevox, StyleID: 8}) {
		t.Fatal("expected second synthesis for style 8 NOT to double-count prewarm hit")
	}

	// Single-engine guard: while VOICEVOX is awake in 1-VC SingleEngineMode, Chibi prewarm is skipped_guard.
	if ok := b.prewarmCoord.runChibiPrewarm(guildID, speech.PrewarmSourceVCJoin); ok {
		t.Fatal("expected Chibi prewarm blocked by SingleEngineMode while VOICEVOX is awake")
	}

	snap, err := b.TelemetrySnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pw := snap.CurrentWindow.Prewarm
	if pw == nil {
		t.Fatal("expected non-nil prewarm telemetry summary")
	}
	jp := pw.BySource[speech.PrewarmSourceJoinPredict]
	if jp.Attempts != 2 || jp.Hits != 1 || jp.HitRate != 0.5 {
		t.Fatalf("unexpected join_predict telemetry: %+v", jp)
	}
	vj := pw.BySource[speech.PrewarmSourceVCJoin]
	if vj.SkippedGuard != 1 {
		t.Fatalf("expected vc_join skipped_guard=1, got %+v", vj)
	}
}

func TestVCStatePrewarmMutedJoinAndRateLimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close(ctx) }()

	var prewarmCount atomic.Int32
	calledCh := make(chan int, 8)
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
			prewarmCount.Add(1)
			if len(req.StyleIDs) > 0 {
				calledCh <- req.StyleIDs[0]
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"results":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	b := NewBot(Config{
		Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: srv.URL},
	}, st, nil, nil)
	defer func() { _ = b.Shutdown(context.Background()) }()
	b.pipeline.SetVoiceManager(fakeVoiceMgr{}, snowflake.ID(999))

	guildID := snowflake.ID(50001)
	vcID := snowflake.ID(60001)
	tcID := snowflake.ID(70001)

	for i, style := range []int{10, 11, 12} {
		uid := snowflake.ID(80001 + i)
		_ = st.UpsertUserPref(ctx, store.UserPref{
			GuildID: guildID.String(), UserID: uid.String(), Provider: speech.ProviderVoicevox, StyleID: style, SpeedScale: 1.0,
		})
	}

	ready := make(chan error, 1)
	if err := b.pipeline.Join(ctx, guildID, vcID, tcID, map[snowflake.ID]struct{}{snowflake.ID(1): {}}, func(e error) { ready <- e }); err != nil {
		t.Fatal(err)
	}
	<-ready

	// 1. Unmuted join -> must NOT prewarm.
	b.onGuildVoiceStateUpdate(&events.GuildVoiceStateUpdate{
		GenericGuildVoiceState: &events.GenericGuildVoiceState{
			VoiceState: discord.VoiceState{GuildID: guildID, UserID: 80001, ChannelID: &vcID, SelfMute: false},
		},
	})
	time.Sleep(40 * time.Millisecond)
	if prewarmCount.Load() != 0 {
		t.Fatalf("expected 0 prewarms on unmuted VC join, got %d", prewarmCount.Load())
	}

	// calledCh fires inside the mock HTTP handler before the client goroutine finishes reading
	// the response and releases specSem; wait for the slot to drain before firing the next
	// sequential event so it isn't dropped by the intentional concurrency=1 burst guard.
	waitSpeculativeSlotIdle := func() {
		t.Helper()
		select {
		case b.prewarmCoord.specSem <- struct{}{}:
			<-b.prewarmCoord.specSem
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for speculative prewarm slot to release")
		}
	}

	// 2. Toggle unmuted -> muted in same VC -> triggers vc_join prewarm #1.
	b.onGuildVoiceStateUpdate(&events.GuildVoiceStateUpdate{
		GenericGuildVoiceState: &events.GenericGuildVoiceState{
			VoiceState: discord.VoiceState{GuildID: guildID, UserID: 80001, ChannelID: &vcID, SelfMute: true},
		},
		OldVoiceState: discord.VoiceState{GuildID: guildID, UserID: 80001, ChannelID: &vcID, SelfMute: false},
	})
	select {
	case sid := <-calledCh:
		if sid != 10 {
			t.Fatalf("expected style 10 prewarmed, got %d", sid)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for mute-toggle vc_join prewarm")
	}
	waitSpeculativeSlotIdle()

	// 3. Muted join by user 2 -> triggers vc_join prewarm #2.
	b.onGuildVoiceStateUpdate(&events.GuildVoiceStateUpdate{
		GenericGuildVoiceState: &events.GenericGuildVoiceState{
			VoiceState: discord.VoiceState{GuildID: guildID, UserID: 80002, ChannelID: &vcID, SelfMute: true},
		},
	})
	select {
	case sid := <-calledCh:
		if sid != 11 {
			t.Fatalf("expected style 11 prewarmed, got %d", sid)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for muted-join vc_join prewarm")
	}
	waitSpeculativeSlotIdle()

	// 4. Third muted join within 5s -> blocked by per-guild vc_join rate limit (2 / 5s).
	b.onGuildVoiceStateUpdate(&events.GuildVoiceStateUpdate{
		GenericGuildVoiceState: &events.GenericGuildVoiceState{
			VoiceState: discord.VoiceState{GuildID: guildID, UserID: 80003, ChannelID: &vcID, SelfMute: true},
		},
	})
	time.Sleep(60 * time.Millisecond)
	if got := prewarmCount.Load(); got != 2 {
		t.Fatalf("expected rate limit to cap vc_join prewarms at 2 within 5s, got %d", got)
	}
}
