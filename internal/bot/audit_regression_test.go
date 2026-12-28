package bot

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/authz"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

func TestBot01CloseAndWaitTimeoutReturnsContiguousCompletedSeq(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: "http://127.0.0.1:1"}}, nil, nil, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	// Acquire seq 100 (completed), seq 101 (stuck in-flight), seq 102 (completed).
	if !b.dispatcher.tryAcquire(100) {
		t.Fatal("tryAcquire 100 failed")
	}
	b.dispatcher.release(100)

	if !b.dispatcher.tryAcquire(101) {
		t.Fatal("tryAcquire 101 failed")
	}
	if !b.dispatcher.tryAcquire(102) {
		t.Fatal("tryAcquire 102 failed")
	}
	b.dispatcher.release(102)

	// WaitDrain must NOT cancel handlerDBContext!
	b.pipeline.BeginDrain()
	dbCtx, dbCancel := b.dispatcher.handlerDBContext(time.Second)
	if dbCtx.Err() != nil {
		dbCancel()
		t.Fatalf("handlerDBContext must remain active during WaitDrain, got %v", dbCtx.Err())
	}

	// CloseAndWait times out while seq 101 is still in flight -> must return min(inFlight)-1 == 100,
	// NOT lastAcceptedSeq (102), and cancel handlerDBContext on timeout!
	wCtx, wCancel := context.WithTimeout(ctx, 25*time.Millisecond)
	defer wCancel()
	safeSeq, err := b.dispatcher.CloseAndWait(wCtx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got err=%v", err)
	}
	if safeSeq != 100 {
		t.Fatalf("CloseAndWait timeout safeSeq = %d, want 100 (minInFlight 101 - 1)", safeSeq)
	}
	if dbCtx.Err() == nil {
		t.Fatal("expected handlerDBContext cancelled when CloseAndWait times out")
	}
	dbCancel()
	b.dispatcher.release(101)
}

func TestBot01DeferredLastSeenAndDedupOnDBCancel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: "http://127.0.0.1:1"}}, st, nil, nil)
	b.pipeline.SetVoiceManager(fakeVoiceMgr{}, snowflake.ID(999))
	ready := make(chan error, 1)
	_ = b.pipeline.Join(ctx, 100, 200, 300, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err })
	<-ready

	// Cancel dispatcher's drainDBCtx (simulating CloseAndWait deadline expiring mid-lookup).
	b.dispatcher.drainDBCancel()

	if ok := b.handleIncomingGuildMessageWithID(100, 300, 9001, 42, false, false, "未完了メッセージ"); ok {
		t.Fatal("expected message aborted when handlerDBContext cancelled")
	}
	// Neither lastSeen nor msgDedup may have been polluted by the aborted message!
	if snap := b.lastSeen.GuildSnapshot(100); snap != nil && snap[300] == 9001 {
		t.Fatalf("expected lastSeen NOT recorded on aborted DB lookup, got %+v", snap)
	}
	if b.msgDedup.Has(9001) {
		t.Fatal("expected msgDedup NOT recorded on aborted DB lookup")
	}
	_ = b.Shutdown(ctx)
}

func TestBot02ShutdownPreventsHealthyAndClientReadyTOCTOU(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: "http://127.0.0.1:1"}}, nil, nil, nil)

	startDone := make(chan error, 1)
	startCtx, startCancel := context.WithCancel(ctx)
	defer startCancel()
	go func() {
		startDone <- b.Start(startCtx)
	}()

	// Wait until no-token Start marks healthy=true.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !b.Healthy() {
		time.Sleep(5 * time.Millisecond)
	}
	if !b.Healthy() {
		t.Fatal("expected Healthy()=true after Start")
	}

	if err := b.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if b.Healthy() {
		t.Fatal("expected Healthy()=false after Shutdown")
	}
	// Post-shutdown transitions MUST NOT flip healthy or clientReady back to true.
	if b.setHealthyIfRunning(true) || b.Healthy() {
		t.Fatal("setHealthyIfRunning(true) must fail after Shutdown")
	}
	if b.setClientReadyIfRunning(true) || b.clientReady.Load() {
		t.Fatal("setClientReadyIfRunning(true) must fail after Shutdown")
	}

	startCancel()
	select {
	case err := <-startDone:
		if err != nil {
			t.Fatalf("Start returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Start did not exit after ctx cancel")
	}
}

type blockingMessagesFetcher struct {
	started chan struct{}
	release chan struct{}
	msgs    []discord.Message
}

func (f *blockingMessagesFetcher) GetMessages(_ snowflake.ID, _, _, _ snowflake.ID, _ int, _ ...rest.RequestOpt) ([]discord.Message, error) {
	close(f.started)
	<-f.release
	return append([]discord.Message(nil), f.msgs...), nil
}

func TestBot03RESTRecoveryBuffersLiveMessagesInAscendingOrderAndWarnsAtLimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))

	now := time.Unix(1750000000, 0).UTC()
	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: "http://127.0.0.1:1"}}, st, nil, logger)
	b.nowFn = func() time.Time { return now }
	b.pipeline.SetVoiceManager(fakeVoiceMgr{}, 999)
	b.pipeline.BeginDrain()

	guildID := snowflake.ID(100)
	vcID := snowflake.ID(200)
	tcID := snowflake.ID(300)
	b.pipeline.RestoreHandoffSessions([]speech.HandoffSessionState{{
		GuildID:        guildID,
		VoiceChannelID: vcID,
		TextChannelID:  tcID,
		VCMemberIDs:    []snowflake.ID{42},
	}})

	fetcher := &blockingMessagesFetcher{
		started: make(chan struct{}),
		release: make(chan struct{}),
		msgs: []discord.Message{
			{ID: 5003, ChannelID: tcID, Author: discord.User{ID: 42}, Content: "REST二番目", CreatedAt: now.Add(-10 * time.Second)},
			{ID: 5001, ChannelID: tcID, Author: discord.User{ID: 42}, Content: "REST一番目", CreatedAt: now.Add(-20 * time.Second)},
		},
	}

	hs := HandoffVoiceSession{
		GuildID:          guildID,
		VoiceChannelID:   vcID,
		TextChannelID:    tcID,
		LastSeenMessages: map[snowflake.ID]snowflake.ID{tcID: 5000},
	}

	done := make(chan int, 1)
	go func() {
		done <- b.recoverMissedMessagesREST(ctx, fetcher, guildID, hs)
	}()
	<-fetcher.started

	// Live MESSAGE_CREATE (ID 5002 & 5004) arrives WHILE REST recovery is still running!
	for _, id := range []snowflake.ID{5002, 5004} {
		b.dispatcher.OnEvent(&events.GuildMessageCreate{
			GenericGuildMessage: &events.GenericGuildMessage{
				GenericEvent: events.NewGenericEvent(nil, int(id), 0),
				GuildID:      guildID,
				ChannelID:    tcID,
				MessageID:    id,
				Message:      discord.Message{ID: id, Author: discord.User{ID: 42}, Content: "ライブ" + id.String()},
			},
		})
	}
	close(fetcher.release)
	recovered := <-done
	if recovered != 2 {
		t.Fatalf("expected 2 REST recovered messages, got %d", recovered)
	}

	snaps := b.pipeline.SnapshotForHandoff()
	if len(snaps) != 1 || len(snaps[0].PendingUtterances) != 4 {
		t.Fatalf("expected 4 merged utterances [5001,5002,5003,5004], got %+v", snaps)
	}
	wantIDs := []snowflake.ID{5001, 5002, 5003, 5004}
	for i, want := range wantIDs {
		if got := snaps[0].PendingUtterances[i].MessageID; got != want {
			t.Fatalf("merged order mismatch at idx %d: got %d want %d", i, got, want)
		}
	}

	// Verify Warn log emitted when restRecoveryLimit (50) is reached.
	limitMsgs := make([]discord.Message, restRecoveryLimit)
	for i := range limitMsgs {
		limitMsgs[i] = discord.Message{
			ID:        snowflake.ID(6001 + i),
			ChannelID: tcID,
			Author:    discord.User{ID: 42},
			Content:   "上限テスト",
			CreatedAt: now.Add(-5 * time.Second),
		}
	}
	_ = b.recoverMissedMessagesREST(ctx, &fakeMessagesFetcher{msgs: limitMsgs}, guildID, HandoffVoiceSession{
		GuildID:          guildID,
		VoiceChannelID:   vcID,
		TextChannelID:    tcID,
		LastSeenMessages: map[snowflake.ID]snowflake.ID{tcID: 6000},
	})
	if !strings.Contains(logBuf.String(), "reached limit") {
		t.Fatalf("expected Warn log when restRecoveryLimit=%d is hit, got %q", restRecoveryLimit, logBuf.String())
	}

	// Verify PopActiveSession is guarded when shutting down.
	_ = st.SaveActiveSessions(ctx, []store.ActiveSession{{
		GuildID: "999", VoiceChannelID: "1", TextChannelID: "2", SavedAt: now,
	}})
	b.shuttingDown.Store(true)
	popped, err := b.popActiveSessionIfRunning(ctx, "999")
	if err != nil || popped != nil {
		t.Fatalf("expected popActiveSessionIfRunning nil while shuttingDown, got %+v err=%v", popped, err)
	}
	// Row must still exist in store because Shutdown guard blocked popping it.
	stillSaved, err := st.PopActiveSession(ctx, "999")
	if err != nil || stillSaved == nil {
		t.Fatalf("expected active_session preserved in store when PopActiveSession blocked by Shutdown, got %+v err=%v", stillSaved, err)
	}
	_ = b.Shutdown(ctx)
}

func TestBot04DictRemoveAutocompleteFailClosedAndCacheServed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b := NewBot(Config{}, st, nil, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	if _, err := b.saveDictEntry(ctx, i18n.LocaleJA, "g-ac", "admin", "AlphaWord", "アルファ", false, 100); err != nil {
		t.Fatal(err)
	}
	// Warm dictCache via GetEntries (BOT-P03), then verify autocomplete works for members when allowed.
	choices := b.dictRemoveAutocompleteChoices(ctx, i18n.LocaleJA, "g-ac", "alpha", false)
	if len(choices) != 1 {
		t.Fatalf("expected 1 cached autocomplete choice, got %d", len(choices))
	}

	// BOT-04: Simulate DB error on settings lookup (close store & invalidate settingsCache) ->
	// non-manager MUST fail closed (nil choices), NOT fail-open!
	b.invalidateGuildSettings("g-ac")
	_ = st.Close(ctx)
	closedChoices := b.dictRemoveAutocompleteChoices(ctx, i18n.LocaleJA, "g-ac", "alpha", false)
	if len(closedChoices) != 0 {
		t.Fatalf("expected fail-closed empty autocomplete on cfgErr for non-manager, got %+v", closedChoices)
	}
}

type retryingRest struct {
	rest.Rest
	appAttempts atomic.Int32
	cmdAttempts atomic.Int32
}

func (r *retryingRest) GetCurrentApplication(_ ...rest.RequestOpt) (*discord.Application, error) {
	if r.appAttempts.Add(1) == 1 {
		return nil, errors.New("transient 503")
	}
	return &discord.Application{ID: snowflake.ID(777)}, nil
}

func (r *retryingRest) GetApplicationEmojis(_ snowflake.ID, _ ...rest.RequestOpt) ([]discord.Emoji, error) {
	return nil, nil
}

func (r *retryingRest) CreateApplicationEmoji(_ snowflake.ID, ec discord.EmojiCreate, _ ...rest.RequestOpt) (*discord.Emoji, error) {
	return &discord.Emoji{ID: 1, Name: ec.Name}, nil
}

func (r *retryingRest) SetGlobalCommands(_ snowflake.ID, _ []discord.ApplicationCommandCreate, _ ...rest.RequestOpt) ([]discord.ApplicationCommand, error) {
	if r.cmdAttempts.Add(1) == 1 {
		return nil, errors.New("transient command sync error")
	}
	return nil, nil
}

func (r *retryingRest) Close(_ context.Context) {}

func TestBot05LaneBSyncAppAndCommandsRetriesTransientFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	az := authz.NewAuthorizer(nil)
	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: "http://127.0.0.1:1"}}, nil, az, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	r := &retryingRest{}
	client := &bot.Client{Rest: r}
	b.mu.Lock()
	b.client = client
	b.mu.Unlock()

	b.syncAppAndCommandsWithRetry(ctx, client, []time.Duration{5 * time.Millisecond, 5 * time.Millisecond, 5 * time.Millisecond})

	if !b.appSynced.Load() || b.appID.Load() != 777 {
		t.Fatalf("expected appSynced=true appID=777 after retry, got synced=%v id=%d", b.appSynced.Load(), b.appID.Load())
	}
	if r.appAttempts.Load() < 3 || r.cmdAttempts.Load() < 2 {
		t.Fatalf("expected retries across transient app & command sync failures, got app=%d cmd=%d",
			r.appAttempts.Load(), r.cmdAttempts.Load())
	}
}

func TestBot06OnGuildLeaveInvalidatesCachesAndPrewarms(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	b := NewBot(Config{}, st, nil, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	gid := snowflake.ID(777)
	gStr := gid.String()
	b.guildMeta.UpsertCacheGuild(discord.CacheGuild{Guild: discord.Guild{ID: gid, Name: "Leaving Guild"}})
	b.lastSeen.Record(gid, 10, 500)
	_, _ = b.loadGuildSettings(ctx, gStr)
	_ = b.dictCache.Get(ctx, gStr)

	b.onGuildLeave(&events.GuildLeave{GenericGuild: &events.GenericGuild{GuildID: gid}})

	if _, ok := b.guildMeta.Get(gid); ok {
		t.Fatal("expected guildMeta deleted on guild leave")
	}
	if snap := b.lastSeen.GuildSnapshot(gid); snap != nil {
		t.Fatalf("expected lastSeen deleted on guild leave, got %+v", snap)
	}
	// Verify settingsCache invalidated by mutating DB directly and checking cache misses & reloads.
	updated := b.defaultGuildSettings(gStr)
	updated.VolumePercent = 150
	if err := st.UpsertGuildSettings(ctx, updated); err != nil {
		t.Fatal(err)
	}
	reloaded, err := b.loadGuildSettings(ctx, gStr)
	if err != nil || reloaded.VolumePercent != 150 {
		t.Fatalf("expected settingsCache invalidated on guild leave (want vol=150), got %+v err=%v", reloaded, err)
	}
}

func TestBot08FeedbackCooldownAtomicReservationAndRollback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b := NewBot(Config{}, st, nil, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	// Concurrent submissions from the same user: at most ONE may succeed (atomic reserve under feedbackLimiter.mu).
	var succeeded atomic.Int32
	var throttled atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, msg, subErr := b.submitFeedback(ctx, i18n.LocaleJA, 100, 42, "tester", store.FeedbackCategoryBug, "同時送信クールダウンテスト")
			if subErr != nil {
				t.Errorf("unexpected submit error: %v", subErr)
				return
			}
			if strings.Contains(msg, "送信しました") {
				succeeded.Add(1)
			} else if strings.Contains(msg, "連続送信はできません") {
				throttled.Add(1)
			}
		})
	}
	wg.Wait()
	if succeeded.Load() != 1 || throttled.Load() != 7 {
		t.Fatalf("expected exactly 1 success and 7 throttled, got success=%d throttled=%d", succeeded.Load(), throttled.Load())
	}

	// DB failure rolls back reserved cooldown so the user is not locked out after an error.
	_ = st.Close(ctx)
	if _, _, subErr := b.submitFeedback(ctx, i18n.LocaleJA, 100, 99, "tester2", store.FeedbackCategoryBug, "DBエラー時のロールバック確認"); subErr == nil {
		t.Fatal("expected error against closed store")
	}
	if b.feedbackLimiter.HasActive(99) {
		t.Fatal("expected failed InsertFeedback to roll back reserved cooldown")
	}
}

func TestBot11ValidateVoiceSetParamsHidesInternalAlphaName(t *testing.T) {
	t.Parallel()
	alpha := 0.5
	for _, prov := range []string{speech.ProviderVoicevox, speech.ProviderChibi} {
		_, _, err := validateVoiceSetParams(i18n.LocaleJA, prov, nil, &alpha)
		if err == nil {
			t.Fatalf("expected error rejecting alpha on %s", prov)
		}
		if strings.Contains(strings.ToLower(err.Error()), "alpha") {
			t.Fatalf("user-facing error for %s must not leak internal name 'alpha': %q", prov, err.Error())
		}
	}
}

func TestBotP05RingBufferWrapAndP07StageChannelDirectRestore(t *testing.T) {
	t.Parallel()
	// BOT-P05: Circular ring buffer wraps cleanly across multiple full cycles.
	d := newMessageDedup(4)
	for i := snowflake.ID(1); i <= 10; i++ {
		if !d.Add(i) {
			t.Fatalf("expected ID %d added", i)
		}
	}
	snap := d.Snapshot()
	want := []snowflake.ID{7, 8, 9, 10}
	if len(snap) != len(want) {
		t.Fatalf("ring snapshot len = %d, want %d (%v)", len(snap), len(want), snap)
	}
	for i := range want {
		if snap[i] != want[i] {
			t.Fatalf("ring snapshot[%d] = %d, want %d (all=%v)", i, snap[i], want[i], snap)
		}
	}
	if !d.Has(7) || d.Has(6) {
		t.Fatalf("unexpected ring Has state: Has(7)=%v Has(6)=%v", d.Has(7), d.Has(6))
	}

	// BOT-P07: Direct handoffStageChannel hydration without JSON reflection works with disgo caches + inspector.
	b := NewBot(Config{}, nil, nil, nil)
	defer func() { _ = b.Shutdown(context.Background()) }()
	caches := cache.New(cache.WithCaches(cache.FlagChannels, cache.FlagVoiceStates))
	client := &bot.Client{ApplicationID: 999, Caches: caches}
	b.prepareHandoffRestore(client, &HandoffState{
		Version:   handoffStateVersion,
		SavedAt:   time.Now().UTC(),
		BotUserID: 999,
		StageChannels: []HandoffStageChannel{
			{GuildID: 100, ChannelID: 555},
		},
	})
	ins := disgoVoiceInspector{client: client}
	if !ins.IsStageChannel(555) {
		t.Fatal("expected hydrated handoffStageChannel recognized by IsStageChannel")
	}
	if ins.IsStageChannel(556) {
		t.Fatal("expected unknown channel not recognized as Stage channel")
	}
}
