package bot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

func TestFeatureFlagsLiveRolloutKillSwitchAndTypingPrewarm(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close(ctx) }()

	var prewarmHits atomic.Int32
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
			prewarmHits.Add(1)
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

	var nowUnix atomic.Int64
	nowUnix.Store(time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC).UnixNano())
	b := NewBot(Config{
		Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: srv.URL},
	}, st, nil, nil)
	b.nowFn = func() time.Time { return time.Unix(0, nowUnix.Load()).UTC() }
	defer func() { _ = b.Shutdown(context.Background()) }()
	b.pipeline.SetVoiceManager(fakeVoiceMgr{}, snowflake.ID(999))

	guildID := snowflake.ID(123456789012345678)
	vcID := snowflake.ID(223456789012345678)
	tcID := snowflake.ID(323456789012345678)
	userID := snowflake.ID(423456789012345678)
	deniedUserID := snowflake.ID(523456789012345678)

	_ = st.UpsertUserPref(ctx, store.UserPref{
		GuildID: guildID.String(), UserID: userID.String(), Provider: speech.ProviderVoicevox, StyleID: 14, SpeedScale: 1.0,
	})
	_ = st.UpsertUserPref(ctx, store.UserPref{
		GuildID: guildID.String(), UserID: deniedUserID.String(), Provider: speech.ProviderVoicevox, StyleID: 22, SpeedScale: 1.0,
	})

	ready := make(chan error, 1)
	if err := b.pipeline.Join(ctx, guildID, vcID, tcID, map[snowflake.ID]struct{}{userID: {}, deniedUserID: {}}, func(e error) { ready <- e }); err != nil {
		t.Fatal(err)
	}
	<-ready

	dispatchTyping := func(uid snowflake.ID) {
		b.dispatcher.OnEvent(&events.GuildMemberTypingStart{
			GenericEvent: events.NewGenericEvent(nil, 42, 0),
			ChannelID:    tcID,
			UserID:       uid,
			GuildID:      guildID,
			Member:       discord.Member{User: discord.User{ID: uid, Bot: false}},
		})
	}

	// 1. Default flag (0%, no overrides) -> lock-free early drop, 0 prewarm HTTP calls.
	listResp, err := b.AdminListFeatureFlags(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(listResp.Flags) != 1 || listResp.Flags[0].Key != store.FlagPrewarmTyping || !listResp.Flags[0].IsDefault || !listResp.Flags[0].RuntimeGateActive {
		t.Fatalf("unexpected default flags response: %+v", listResp)
	}
	if b.canFeatureFlagEverMatch(store.FlagPrewarmTyping) {
		t.Fatal("expected default prewarm.typing CanEverMatch=false")
	}
	dispatchTyping(userID)
	time.Sleep(40 * time.Millisecond)
	if prewarmHits.Load() != 0 {
		t.Fatalf("expected 0 prewarm calls at default 0%%, got %d", prewarmHits.Load())
	}

	// 2. Enable via guild allow override (with user deny override for deniedUserID) -> live 0ms propagation.
	updResp, err := b.AdminUpdateFeatureFlag(ctx, store.FlagPrewarmTyping, AdminFeatureFlagUpdateRequest{
		Enabled:        true,
		RolloutPercent: 0,
		RolloutScope:   store.FeatureFlagScopeGuild,
		GuildOverrides: map[string]bool{guildID.String(): true},
		UserOverrides:  map[string]bool{deniedUserID.String(): false},
	})
	if err != nil {
		t.Fatalf("AdminUpdateFeatureFlag: %v", err)
	}
	if updResp.Flags[0].IsDefault {
		t.Fatal("expected IsDefault=false after update")
	}

	// Denied user stays blocked even inside allowed guild.
	dispatchTyping(deniedUserID)
	time.Sleep(40 * time.Millisecond)
	if prewarmHits.Load() != 0 {
		t.Fatalf("expected user deny override to block typing prewarm, got %d hits", prewarmHits.Load())
	}

	// Allowed user triggers typing prewarm immediately.
	dispatchTyping(userID)
	select {
	case sid := <-calledCh:
		if sid != 14 {
			t.Fatalf("expected typing prewarm for style 14, got %d", sid)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for typing prewarm after live flag enable")
	}

	// Repeated typing within 15s is debounced.
	dispatchTyping(userID)
	time.Sleep(40 * time.Millisecond)
	if prewarmHits.Load() != 1 {
		t.Fatalf("expected 15s debounce to suppress second typing prewarm, got %d", prewarmHits.Load())
	}

	// 3. Kill Switch (enabled=false) halts all typing prewarm immediately even after debounce & cooldown expire.
	nowUnix.Add(int64(time.Minute))
	if _, err := b.AdminUpdateFeatureFlag(ctx, store.FlagPrewarmTyping, AdminFeatureFlagUpdateRequest{
		Enabled:        false,
		RolloutPercent: 100,
		RolloutScope:   store.FeatureFlagScopeGuild,
		GuildOverrides: map[string]bool{guildID.String(): true},
	}); err != nil {
		t.Fatal(err)
	}
	if b.canFeatureFlagEverMatch(store.FlagPrewarmTyping) {
		t.Fatal("expected CanEverMatch=false when kill switch is off")
	}
	dispatchTyping(userID)
	time.Sleep(40 * time.Millisecond)
	if prewarmHits.Load() != 1 {
		t.Fatalf("expected kill switch to stop typing prewarm, got %d", prewarmHits.Load())
	}

	// 4. Reload persistence across fresh Bot instance + Reset restores defaults.
	bReloaded := NewBot(Config{DisableTypingPrewarm: true}, st, nil, nil)
	defer func() { _ = bReloaded.Shutdown(context.Background()) }()
	bReloaded.loadFeatureFlags(ctx)
	reloadedResp, err := bReloaded.AdminListFeatureFlags(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if reloadedResp.Flags[0].Config.Enabled != false || reloadedResp.Flags[0].RuntimeGateActive || reloadedResp.Flags[0].RuntimeGateNote == "" {
		t.Fatalf("unexpected reloaded flag state / runtime gate: %+v", reloadedResp.Flags[0])
	}

	resetResp, err := b.AdminResetFeatureFlag(ctx, store.FlagPrewarmTyping)
	if err != nil {
		t.Fatalf("AdminResetFeatureFlag: %v", err)
	}
	if !resetResp.Flags[0].IsDefault || !resetResp.Flags[0].Config.Enabled || resetResp.Flags[0].Config.RolloutPercent != 0 {
		t.Fatalf("unexpected reset flag response: %+v", resetResp.Flags[0])
	}

	// 5. Validation error mapping.
	if _, err := b.AdminUpdateFeatureFlag(ctx, "unknown.flag", AdminFeatureFlagUpdateRequest{Enabled: true, RolloutScope: store.FeatureFlagScopeGuild}); !errors.Is(err, ErrFeatureFlagNotFound) {
		t.Fatalf("expected ErrFeatureFlagNotFound, got %v", err)
	}
	if _, err := b.AdminUpdateFeatureFlag(ctx, store.FlagPrewarmTyping, AdminFeatureFlagUpdateRequest{
		Enabled:        true,
		RolloutPercent: 120,
		RolloutScope:   store.FeatureFlagScopeGuild,
	}); !errors.Is(err, ErrFeatureFlagBadRequest) {
		t.Fatalf("expected ErrFeatureFlagBadRequest for out-of-range rollout, got %v", err)
	}
	if _, err := b.AdminResetFeatureFlag(ctx, "unknown.flag"); !errors.Is(err, ErrFeatureFlagNotFound) {
		t.Fatalf("expected ErrFeatureFlagNotFound on reset, got %v", err)
	}
}
