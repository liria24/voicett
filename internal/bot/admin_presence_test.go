package bot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/gateway"
	"github.com/liria24/voicett/internal/store"
)

func strPtr(v string) *string { return &v }

func TestBuildGatewayPresenceOptsAllModesAndClear(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		presence     store.BotPresence
		wantStatus   discord.OnlineStatus
		wantActCount int
		wantActType  discord.ActivityType
		wantText     string
	}{
		{
			name:         "custom online",
			presence:     store.BotPresence{Status: store.PresenceStatusOnline, ActivityType: store.PresenceActivityCustom, ActivityText: "Let me in with /join"},
			wantStatus:   discord.OnlineStatusOnline,
			wantActCount: 1,
			wantActType:  discord.ActivityTypeCustom,
			wantText:     "Let me in with /join",
		},
		{
			name:         "playing idle",
			presence:     store.BotPresence{Status: store.PresenceStatusIdle, ActivityType: store.PresenceActivityPlaying, ActivityText: "VOICEVOX"},
			wantStatus:   discord.OnlineStatusIdle,
			wantActCount: 1,
			wantActType:  discord.ActivityTypeGame,
			wantText:     "VOICEVOX",
		},
		{
			name:         "listening dnd",
			presence:     store.BotPresence{Status: store.PresenceStatusDND, ActivityType: store.PresenceActivityListening, ActivityText: "/join requests"},
			wantStatus:   discord.OnlineStatusDND,
			wantActCount: 1,
			wantActType:  discord.ActivityTypeListening,
			wantText:     "/join requests",
		},
		{
			name:         "watching invisible",
			presence:     store.BotPresence{Status: store.PresenceStatusInvisible, ActivityType: store.PresenceActivityWatching, ActivityText: "voice channels"},
			wantStatus:   discord.OnlineStatusInvisible,
			wantActCount: 1,
			wantActType:  discord.ActivityTypeWatching,
			wantText:     "voice channels",
		},
		{
			name:         "competing online",
			presence:     store.BotPresence{Status: store.PresenceStatusOnline, ActivityType: store.PresenceActivityCompeting, ActivityText: "TTS speed"},
			wantStatus:   discord.OnlineStatusOnline,
			wantActCount: 1,
			wantActType:  discord.ActivityTypeCompeting,
			wantText:     "TTS speed",
		},
		{
			name:         "cleared activity",
			presence:     store.BotPresence{Status: store.PresenceStatusDND, ActivityType: store.PresenceActivityNone, ActivityText: ""},
			wantStatus:   discord.OnlineStatusDND,
			wantActCount: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pu := &gateway.MessageDataPresenceUpdate{
				// Seed an existing activity to verify clear replaces it with a non-nil empty slice.
				Activities: []discord.Activity{{Name: "old", Type: discord.ActivityTypeGame}},
			}
			for _, opt := range buildGatewayPresenceOpts(tc.presence) {
				opt(pu)
			}
			if pu.Status != tc.wantStatus {
				t.Fatalf("status = %q, want %q", pu.Status, tc.wantStatus)
			}
			if len(pu.Activities) != tc.wantActCount {
				t.Fatalf("activities len = %d, want %d", len(pu.Activities), tc.wantActCount)
			}
			if tc.wantActCount == 0 {
				if pu.Activities == nil {
					t.Fatal("expected non-nil empty Activities slice so JSON marshals as []")
				}
				raw, err := json.Marshal(pu)
				if err != nil {
					t.Fatalf("marshal cleared presence: %v", err)
				}
				if !strings.Contains(string(raw), `"activities":[]`) {
					t.Fatalf("expected JSON to contain empty activities array, got %s", string(raw))
				}
				return
			}
			act := pu.Activities[0]
			if act.Type != tc.wantActType {
				t.Fatalf("activity type = %v, want %v", act.Type, tc.wantActType)
			}
			if tc.wantActType == discord.ActivityTypeCustom {
				if act.State == nil || *act.State != tc.wantText {
					t.Fatalf("custom activity state = %v, want %q", act.State, tc.wantText)
				}
			} else if act.Name != tc.wantText {
				t.Fatalf("activity name = %q, want %q", act.Name, tc.wantText)
			}
		})
	}
}

func TestAdminPresenceLifecycleSyncRateLimitAndOverview(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close(ctx)

	now := time.Date(2026, 12, 26, 13, 0, 0, 0, time.UTC)
	b := NewBot(Config{}, st, nil, nil)
	b.nowFn = func() time.Time { return now }
	defer func() { _ = b.Shutdown(ctx) }()

	var (
		connected  = true
		forceErr   error
		pushedList []store.BotPresence
	)
	b.healthy.Store(true)
	b.clientReady.Store(true)
	b.presence.applyFn = func(_ context.Context, p store.BotPresence) (bool, error) {
		if forceErr != nil {
			return false, forceErr
		}
		if !connected {
			return false, nil
		}
		pushedList = append(pushedList, p)
		return true, nil
	}

	// 1. Initial GET returns default presence.
	initResp, err := b.AdminGetPresence(ctx)
	if err != nil {
		t.Fatalf("AdminGetPresence: %v", err)
	}
	if !initResp.IsDefault || !initResp.AppliedLive || initResp.PendingSync {
		t.Fatalf("unexpected initial presence response: %+v", initResp)
	}
	if initResp.Presence.ActivityText != store.DefaultBotPresenceActivityText {
		t.Fatalf("unexpected default text: %q", initResp.Presence.ActivityText)
	}

	// 2. Invalid input returns ErrPresenceBadRequest and does NOT consume rate limit budget.
	for range 6 {
		if _, err := b.AdminUpdatePresence(ctx, AdminPresenceUpdateRequest{
			Status: "bogus",
		}); !errors.Is(err, ErrPresenceBadRequest) {
			t.Fatalf("expected ErrPresenceBadRequest, got %v", err)
		}
	}

	// 3. Valid update persists to SQLite, pushes live, and appears in AdminOverviewSnapshot.
	upd1, err := b.AdminUpdatePresence(ctx, AdminPresenceUpdateRequest{
		Status:       store.PresenceStatusDND,
		ActivityType: strPtr(store.PresenceActivityListening),
		ActivityText: strPtr("メンテナンス中"),
	})
	if err != nil {
		t.Fatalf("AdminUpdatePresence 1: %v", err)
	}
	if !upd1.AppliedLive || upd1.PendingSync || upd1.IsDefault || upd1.LiveWarning != "" {
		t.Fatalf("unexpected update 1 response: %+v", upd1)
	}
	if len(pushedList) != 1 || pushedList[0].ActivityText != "メンテナンス中" {
		t.Fatalf("expected live push, got %+v", pushedList)
	}

	ov, err := b.AdminOverviewSnapshot(ctx)
	if err != nil {
		t.Fatalf("AdminOverviewSnapshot: %v", err)
	}
	if ov.BotPresence == nil || ov.BotPresence.Status != store.PresenceStatusDND || ov.BotPresence.ActivityText != "メンテナンス中" {
		t.Fatalf("unexpected overview bot_presence: %+v", ov.BotPresence)
	}

	// 4. Update while disconnected persists and sets PendingSync=true; syncPendingPresenceOnReady flushes it.
	connected = false
	b.clientReady.Store(false)
	upd2, err := b.AdminUpdatePresence(ctx, AdminPresenceUpdateRequest{
		Status:       store.PresenceStatusIdle,
		ActivityType: strPtr(store.PresenceActivityCustom),
		ActivityText: strPtr(""),
	})
	if err != nil {
		t.Fatalf("AdminUpdatePresence while disconnected: %v", err)
	}
	if upd2.AppliedLive || !upd2.PendingSync || upd2.LiveWarning == "" {
		t.Fatalf("expected pending sync warning while disconnected, got %+v", upd2)
	}
	if upd2.Presence.ActivityType != store.PresenceActivityNone || upd2.Presence.ActivityText != "" {
		t.Fatalf("expected empty text normalized to none, got %+v", upd2.Presence)
	}

	connected = true
	b.clientReady.Store(true)
	b.syncPendingPresence(ctx, nil, false)
	if b.presence.pending.Load() {
		t.Fatal("expected syncPendingPresence to clear pending flag")
	}
	if len(pushedList) != 2 || pushedList[1].Status != store.PresenceStatusIdle || pushedList[1].ActivityType != store.PresenceActivityNone {
		t.Fatalf("expected reconnect push, got %+v", pushedList)
	}

	// 5. Gateway send error preserves DB write, marks PendingSync=true, and returns sanitized warning.
	forceErr = errors.New("internal websocket dial error 10.0.0.1")
	upd3, err := b.AdminUpdatePresence(ctx, AdminPresenceUpdateRequest{
		Status:       store.PresenceStatusOnline,
		ActivityType: strPtr(store.PresenceActivityWatching),
		ActivityText: strPtr("voice channels"),
	})
	if err != nil {
		t.Fatalf("AdminUpdatePresence on send failure should still succeed persistence: %v", err)
	}
	if upd3.AppliedLive || !upd3.PendingSync || strings.Contains(upd3.LiveWarning, "10.0.0.1") {
		t.Fatalf("expected sanitized warning on gateway error, got %+v", upd3)
	}
	forceErr = nil

	// 6. Reset restores default (4th update in window), 5th update succeeds, 6th hits rate limit.
	resetResp, err := b.AdminResetPresence(ctx)
	if err != nil {
		t.Fatalf("AdminResetPresence: %v", err)
	}
	if !resetResp.IsDefault || !resetResp.AppliedLive || resetResp.PendingSync {
		t.Fatalf("unexpected reset response: %+v", resetResp)
	}
	if _, err := b.AdminUpdatePresence(ctx, AdminPresenceUpdateRequest{
		Status:       store.PresenceStatusOnline,
		ActivityType: strPtr(store.PresenceActivityPlaying),
		ActivityText: strPtr("5th update"),
	}); err != nil {
		t.Fatalf("5th update in window should succeed: %v", err)
	}
	if _, err := b.AdminUpdatePresence(ctx, AdminPresenceUpdateRequest{
		Status:       store.PresenceStatusOnline,
		ActivityType: strPtr(store.PresenceActivityPlaying),
		ActivityText: strPtr("6th update"),
	}); !errors.Is(err, ErrPresenceRateLimited) {
		t.Fatalf("expected ErrPresenceRateLimited on 6th update within 20s, got %v", err)
	}

	// 7. Advancing clock past 20s restores budget, and cold startup loadInitialPresence reads persisted value.
	now = now.Add(21 * time.Second)
	if _, err := b.AdminUpdatePresence(ctx, AdminPresenceUpdateRequest{
		Status:       store.PresenceStatusDND,
		ActivityType: strPtr(store.PresenceActivityCompeting),
		ActivityText: strPtr("persisted across restart"),
	}); err != nil {
		t.Fatalf("update after window should succeed: %v", err)
	}

	restarted := NewBot(Config{}, st, nil, nil)
	defer func() { _ = restarted.Shutdown(ctx) }()
	loaded := restarted.loadInitialPresence(ctx)
	if loaded.Status != store.PresenceStatusDND || loaded.ActivityType != store.PresenceActivityCompeting || loaded.ActivityText != "persisted across restart" {
		t.Fatalf("loadInitialPresence after restart = %+v", loaded)
	}
}

func TestAdminPresenceOnResumedHandoffReIdentifyAndNonBlockingReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close(ctx)

	b := NewBot(Config{}, st, nil, nil)
	b.healthy.Store(true)
	b.clientReady.Store(true)
	defer func() { _ = b.Shutdown(ctx) }()

	// 1. Cold-start load captures immutable initialPresence.
	initP := b.loadInitialPresence(ctx)
	if !initP.IsDefault() {
		t.Fatalf("expected default initial presence, got %+v", initP)
	}
	if b.shouldSyncPresenceOnReady() {
		t.Fatal("expected shouldSyncPresenceOnReady=false when initial == current and not pending")
	}

	// 2. Non-blocking reads while a live gateway send is blocked, plus nil optional pointers.
	sendStarted := make(chan struct{})
	releaseSend := make(chan struct{})
	var pushed []store.BotPresence
	b.presence.applyFn = func(_ context.Context, p store.BotPresence) (bool, error) {
		select {
		case <-sendStarted:
		default:
			close(sendStarted)
		}
		<-releaseSend
		pushed = append(pushed, p)
		return true, nil
	}

	updDone := make(chan error, 1)
	go func() {
		_, uErr := b.AdminUpdatePresence(ctx, AdminPresenceUpdateRequest{
			Status: store.PresenceStatusIdle,
			// Nil ActivityType & ActivityText clears activity cleanly.
		})
		updDone <- uErr
	}()

	<-sendStarted
	readDone := make(chan error, 1)
	go func() {
		resp, gErr := b.AdminGetPresence(ctx)
		if gErr != nil {
			readDone <- gErr
			return
		}
		if resp.Presence.Status != store.PresenceStatusIdle || resp.Presence.ActivityType != store.PresenceActivityNone {
			readDone <- errors.New("unexpected presence during in-flight send")
			return
		}
		ov, oErr := b.AdminOverviewSnapshot(ctx)
		if oErr != nil {
			readDone <- oErr
			return
		}
		if ov.BotPresence == nil || ov.BotPresence.Status != store.PresenceStatusIdle {
			readDone <- errors.New("unexpected overview bot_presence during in-flight send")
			return
		}
		readDone <- nil
	}()

	select {
	case rErr := <-readDone:
		if rErr != nil {
			close(releaseSend)
			t.Fatalf("non-blocking read failed: %v", rErr)
		}
	case <-time.After(500 * time.Millisecond):
		close(releaseSend)
		t.Fatal("AdminGetPresence / AdminOverviewSnapshot blocked behind in-flight gateway send")
	}
	close(releaseSend)
	if uErr := <-updDone; uErr != nil {
		t.Fatalf("AdminUpdatePresence: %v", uErr)
	}

	// 3. After post-boot divergence, re-IDENTIFY onReady detects divergence even when pending=false.
	if b.presence.pending.Load() {
		t.Fatal("expected presencePending=false after live apply")
	}
	if !b.shouldSyncPresenceOnReady() {
		t.Fatal("expected shouldSyncPresenceOnReady=true when current presence diverged from initialPresence")
	}
	b.syncPendingPresence(ctx, nil, true)
	if len(pushed) != 2 {
		t.Fatalf("expected re-IDENTIFY onReady sync to push latest presence, got %d pushes", len(pushed))
	}

	// 4. onResumed flushes pending presence asynchronously.
	resumedPushed := make(chan store.BotPresence, 1)
	b.presence.applyFn = func(_ context.Context, p store.BotPresence) (bool, error) {
		resumedPushed <- p
		return true, nil
	}
	b.presence.pending.Store(true)
	b.onResumed(nil)
	select {
	case p := <-resumedPushed:
		if p.Status != store.PresenceStatusIdle {
			t.Fatalf("unexpected onResumed presence: %+v", p)
		}
	case <-time.After(time.Second):
		t.Fatal("expected onResumed to flush pending presence")
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && b.presence.pending.Load() {
		time.Sleep(5 * time.Millisecond)
	}
	if b.presence.pending.Load() {
		t.Fatal("expected presencePending cleared after onResumed flush")
	}

	// 5. HandoffState round-trips PresencePending through handoff.json.
	dir := t.TempDir()
	now := time.Now().UTC()
	if err := WriteHandoffState(dir, HandoffState{
		SavedAt:         now,
		Gateway:         HandoffGatewayState{SessionID: "sess-1", Sequence: 42},
		PresencePending: true,
	}); err != nil {
		t.Fatalf("WriteHandoffState: %v", err)
	}
	consumed, err := ConsumeHandoffState(dir)
	if err != nil || consumed == nil || !consumed.PresencePending {
		t.Fatalf("expected consumed HandoffState.PresencePending=true, got %+v err=%v", consumed, err)
	}
}
