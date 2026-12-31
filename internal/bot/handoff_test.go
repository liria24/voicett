package bot

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

func TestShutdownSavesSessionsAndAutoReconnectRules(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close(ctx)

	now := time.Unix(1750000000, 0).UTC()
	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: "http://127.0.0.1:1"}}, st, nil, nil)
	b.nowFn = func() time.Time { return now }
	b.pipeline.SetVoiceManager(fakeVoiceMgr{}, snowflake.ID(999))

	ready := make(chan error, 1)
	if err := b.pipeline.Join(ctx, 100, 200, 300, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err }); err != nil {
		t.Fatalf("Join: %v", err)
	}
	<-ready

	// Shutdown must persist active session without deleting it.
	if err := b.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	saved, err := st.ListActiveSessions(ctx)
	if err != nil || len(saved) != 1 || saved[0].GuildID != "100" || saved[0].VoiceChannelID != "200" {
		t.Fatalf("expected active session persisted across Shutdown, got %+v err=%v", saved, err)
	}

	// Fresh Bot simulates restart; auto-reconnect skips if VC is empty and consumes row atomically.
	b2 := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: "http://127.0.0.1:1"}}, st, nil, nil)
	b2.nowFn = func() time.Time { return now.Add(30 * time.Second) }
	b2.pipeline.SetVoiceManager(fakeVoiceMgr{}, snowflake.ID(999))

	joined, err := b2.autoReconnectGuild(ctx, 100, fakeInspector{}, func(_ snowflake.ID) map[snowflake.ID]struct{} { return nil })
	if err != nil || joined {
		t.Fatalf("expected empty VC skipped, got joined=%v err=%v", joined, err)
	}
	if rem, _ := st.ListActiveSessions(ctx); len(rem) != 0 {
		t.Fatalf("expected saved session atomically consumed, got %+v", rem)
	}

	// Stale (>120s) session is skipped.
	_ = st.SaveActiveSessions(ctx, []store.ActiveSession{
		{GuildID: "100", VoiceChannelID: "200", TextChannelID: "300", SavedAt: now},
	})
	b2.nowFn = func() time.Time { return now.Add(121 * time.Second) }
	joined, err = b2.autoReconnectGuild(ctx, 100, fakeInspector{}, func(_ snowflake.ID) map[snowflake.ID]struct{} {
		return map[snowflake.ID]struct{}{42: {}}
	})
	if err != nil || joined {
		t.Fatalf("expected stale (>120s) session skipped, got joined=%v err=%v", joined, err)
	}

	// Fresh session with non-bot member reconnects once and does not overwrite manual /join.
	_ = st.SaveActiveSessions(ctx, []store.ActiveSession{
		{GuildID: "100", VoiceChannelID: "200", TextChannelID: "300", SavedAt: now},
		{GuildID: "101", VoiceChannelID: "201", TextChannelID: "301", SavedAt: now},
	})
	b2.nowFn = func() time.Time { return now.Add(10 * time.Second) }
	ready101 := make(chan error, 1)
	_ = b2.pipeline.Join(ctx, 101, 999, 888, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready101 <- err })
	<-ready101

	if joined, err := b2.autoReconnectGuild(ctx, 101, fakeInspector{}, func(_ snowflake.ID) map[snowflake.ID]struct{} {
		return map[snowflake.ID]struct{}{42: {}}
	}); err != nil || joined {
		t.Fatalf("expected auto-reconnect not to overwrite manual /join, got joined=%v err=%v", joined, err)
	}
	if vc, tc, ok := b2.pipeline.MonitoredChannels(101); !ok || vc != 999 || tc != 888 {
		t.Fatalf("manual /join overwritten: vc=%d tc=%d ok=%v", vc, tc, ok)
	}

	joined, err = b2.autoReconnectGuild(ctx, 100, fakeInspector{}, func(_ snowflake.ID) map[snowflake.ID]struct{} {
		return map[snowflake.ID]struct{}{42: {}}
	})
	if err != nil || !joined {
		t.Fatalf("expected fresh session auto-reconnected, got joined=%v err=%v", joined, err)
	}
	// Explicit Leave deletes any saved session row.
	_ = st.SaveActiveSessions(ctx, []store.ActiveSession{
		{GuildID: "100", VoiceChannelID: "200", TextChannelID: "300", SavedAt: now},
	})
	b2.pipeline.Leave(ctx, 100)
	if rem, _ := st.ListActiveSessions(ctx); len(rem) != 0 {
		t.Fatalf("expected Leave to delete saved active session, got %+v", rem)
	}
	_ = b2.Shutdown(ctx)
}

func TestShutdownPreventsHealthyAndClientReadyTOCTOU(t *testing.T) {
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

func TestRESTRecoveryBuffersLiveMessagesInAscendingOrderAndWarnsAtLimit(t *testing.T) {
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

func TestMessageDedupRingBufferWrapAndStageChannelDirectRestore(t *testing.T) {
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

func TestActiveSessionsPreloadSkipsMissingGuilds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close(ctx)

	now := time.Now().UTC()
	if err := st.SaveActiveSessions(ctx, []store.ActiveSession{
		{GuildID: "1001", VoiceChannelID: "2001", TextChannelID: "3001", SavedAt: now},
	}); err != nil {
		t.Fatalf("SaveActiveSessions: %v", err)
	}

	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: "remote"}}, st, nil, nil)
	defer func() { _ = b.Shutdown(context.Background()) }()
	b.preloadPendingActiveSessions(ctx)

	if !b.hasPendingActiveSession("1001") {
		t.Fatal("expected preloaded guild 1001 to have pending active session")
	}
	if b.hasPendingActiveSession("9999") {
		t.Fatal("expected unsaved guild 9999 to be skipped in O(1)")
	}
	if _, err := b.popActiveSessionIfRunning(ctx, "1001"); err != nil {
		t.Fatalf("popActiveSessionIfRunning: %v", err)
	}
	if b.hasPendingActiveSession("1001") {
		t.Fatal("expected popped guild 1001 removed from pendingRestoreGuilds")
	}
}

func TestBotDisableHandoffOnShutdownSkipsHandoffAndClearsActiveSessions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, dataDir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close(context.Background()) }()

	// Pre-seed an active session row to verify non-handoff shutdown clears it cleanly.
	if err := st.SaveActiveSessions(ctx, []store.ActiveSession{{
		GuildID:        "100",
		VoiceChannelID: "200",
		TextChannelID:  "300",
		SavedAt:        time.Now().UTC(),
	}}); err != nil {
		t.Fatalf("seed active sessions: %v", err)
	}

	b := NewBot(Config{DataDir: dataDir}, st, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	b.DisableHandoffOnShutdown()
	if err := b.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dataDir, handoffFileName)); !os.IsNotExist(err) {
		t.Fatalf("expected no %s written on non-handoff shutdown, stat err=%v", handoffFileName, err)
	}
	rows, err := st.ListActiveSessions(ctx)
	if err != nil {
		t.Fatalf("ListActiveSessions: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("expected active_sessions cleared on non-handoff shutdown, got %+v", rows)
	}
}

func TestHandoffStateAtomicRoundTripAndFreshness(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	now := time.Unix(1750000000, 0).UTC()

	// Missing file returns (nil, nil).
	if h, err := ConsumeHandoffState(dir); err != nil || h != nil {
		t.Fatalf("expected (nil, nil) when missing, got h=%+v err=%v", h, err)
	}

	orig := HandoffState{
		Version:   handoffStateVersion,
		SavedAt:   now,
		BotUserID: snowflake.ID(999),
		Gateway: HandoffGatewayState{
			SessionID: "sess-abc",
			Sequence:  1234,
			ResumeURL: "wss://gateway-us-east1.discord.gg",
		},
		Sessions: []HandoffVoiceSession{
			{
				GuildID:          100,
				VoiceChannelID:   200,
				TextChannelID:    300,
				AutoReadVCChat:   true,
				SelfDeaf:         true,
				VoiceSessionID:   "vs-1",
				VoiceEndpoint:    "voice.example:443",
				VoiceToken:       "vtok-1",
				VCMemberIDs:      []snowflake.ID{42},
				LastSeenMessages: map[snowflake.ID]snowflake.ID{300: 5001},
				PendingUtterances: []speech.UtteranceTask{
					{
						MessageID: 5001,
						ChannelID: 300,
						Request:   speech.SynthesisRequest{Provider: speech.ProviderVoicevox, StyleID: 3, SpeedScale: 1.0, VolumePercent: 100},
						Chunks:    []string{"引き継ぎテスト"},
					},
				},
			},
		},
		ProcessedMessageIDs: []snowflake.ID{5000, 5001},
	}

	if err := WriteHandoffState(dir, orig); err != nil {
		t.Fatalf("WriteHandoffState: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, handoffFileName+".tmp")); !os.IsNotExist(err) {
		t.Fatalf("temp handoff file should be atomically renamed away, err=%v", err)
	}

	got, err := ConsumeHandoffState(dir)
	if err != nil || got == nil {
		t.Fatalf("ConsumeHandoffState: got=%+v err=%v", got, err)
	}
	if got.Gateway.SessionID != "sess-abc" || got.Gateway.Sequence != 1234 || len(got.Sessions) != 1 || len(got.Sessions[0].PendingUtterances) != 1 {
		t.Fatalf("unexpected handoff round-trip: %+v", got)
	}
	if !got.CanResume(now.Add(179 * time.Second)) {
		t.Fatal("expected handoff fresh at 179s")
	}
	if got.CanResume(now.Add(181 * time.Second)) {
		t.Fatal("expected handoff stale at 181s")
	}

	// Second consume must return (nil, nil) (single-use consumption).
	if again, err := ConsumeHandoffState(dir); err != nil || again != nil {
		t.Fatalf("expected second consume (nil, nil), got %+v err=%v", again, err)
	}

	// Corrupt JSON must return error AND delete file so next boot doesn't loop.
	badPath := filepath.Join(dir, handoffFileName)
	if err := os.WriteFile(badPath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ConsumeHandoffState(dir); err == nil {
		t.Fatal("expected error decoding corrupt handoff.json")
	}
	if _, err := os.Stat(badPath); !os.IsNotExist(err) {
		t.Fatal("expected corrupt handoff.json removed on consume")
	}
}

func TestMessageDedupAndLastSeenTracker(t *testing.T) {
	t.Parallel()
	d := newMessageDedup(3)
	if !d.Add(0) || !d.Add(0) {
		t.Fatal("zero message ID must always pass dedup")
	}
	if !d.Add(10) || !d.Add(20) || !d.Add(30) {
		t.Fatal("expected fresh IDs accepted")
	}
	if d.Add(20) {
		t.Fatal("expected duplicate ID 20 rejected")
	}
	// Adding 40 evicts oldest (10).
	if !d.Add(40) {
		t.Fatal("expected ID 40 accepted")
	}
	snap := d.Snapshot()
	if len(snap) != 3 || snap[0] != 20 || snap[1] != 30 || snap[2] != 40 {
		t.Fatalf("unexpected ring snapshot: %v", snap)
	}
	if !d.Add(10) {
		t.Fatal("expected evicted ID 10 accepted again")
	}

	d2 := newMessageDedup(3)
	d2.Seed(d.Snapshot())
	if d2.Add(40) || d2.Add(10) {
		t.Fatal("expected seeded IDs deduplicated")
	}

	ls := newLastSeenTracker()
	ls.Record(1, 10, 500)
	ls.Record(1, 10, 400) // older must not overwrite newer
	ls.Record(1, 10, 600)
	got := ls.GuildSnapshot(1)
	if got[10] != 600 {
		t.Fatalf("expected monotonic max 600, got %+v", got)
	}
	ls.DeleteGuild(1)
	if ls.GuildSnapshot(1) != nil {
		t.Fatal("expected deleted guild snapshot nil")
	}
}

type stubHandoffGateway struct {
	gateway.Gateway
	sessionID string
	seq       int
	resumeURL string

	mu         sync.Mutex
	closeCodes []int
}

func (g *stubHandoffGateway) SessionID() *string {
	if g.sessionID == "" {
		return nil
	}
	s := g.sessionID
	return &s
}

func (g *stubHandoffGateway) LastSequenceReceived() *int {
	if g.seq == 0 {
		return nil
	}
	s := g.seq
	return &s
}

func (g *stubHandoffGateway) ResumeURL() *string {
	if g.resumeURL == "" {
		return nil
	}
	s := g.resumeURL
	return &s
}

func (g *stubHandoffGateway) Close(_ context.Context) {
	g.mu.Lock()
	g.closeCodes = append(g.closeCodes, 1000)
	g.mu.Unlock()
}

func (g *stubHandoffGateway) CloseWithCode(_ context.Context, code int, _ string) {
	g.mu.Lock()
	g.closeCodes = append(g.closeCodes, code)
	g.mu.Unlock()
}

type trackingVoiceConn struct {
	voice.Conn
	closeCalls atomic.Int32
}

func (c *trackingVoiceConn) Open(_ context.Context, _ snowflake.ID, _, _ bool) error { return nil }

func (c *trackingVoiceConn) Close(_ context.Context) { c.closeCalls.Add(1) }

func (c *trackingVoiceConn) SetOpusFrameProvider(_ voice.OpusFrameProvider) {}

func (c *trackingVoiceConn) Gateway() voice.Gateway { return nil }

func (c *trackingVoiceConn) UDP() voice.UDPConn { return nil }

type trackingVoiceMgr struct {
	conn       *trackingVoiceConn
	closeCalls atomic.Int32
}

func (m *trackingVoiceMgr) CreateConn(_ snowflake.ID) voice.Conn { return m.conn }

func (m *trackingVoiceMgr) GetConn(_ snowflake.ID) voice.Conn { return m.conn }

func (m *trackingVoiceMgr) RemoveConn(_ snowflake.ID) {}

func (m *trackingVoiceMgr) Close(_ context.Context) { m.closeCalls.Add(1) }

func TestBotShutdownHandoffUsesCode4000SkipsOpcode4LeaveAndHydratesNewBot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	now := time.Unix(1750000000, 0).UTC()
	b := NewBot(Config{
		DataDir:  dataDir,
		Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: "http://127.0.0.1:1"},
	}, st, nil, nil)
	b.nowFn = func() time.Time { return now }

	vcConn := &trackingVoiceConn{}
	vMgr := &trackingVoiceMgr{conn: vcConn}
	gw := &stubHandoffGateway{
		sessionID: "gw-sess-777",
		seq:       987,
		resumeURL: "wss://resume-us-east.discord.gg",
	}
	caches := cache.New(
		cache.WithCaches(cache.FlagChannels, cache.FlagVoiceStates),
		cache.WithMemberCache(newBotFlagMemberCache()),
	)
	caches.SetSelfUser(discord.OAuth2User{ID: 999, Username: "voicett"})
	vcID := snowflake.ID(200)
	caches.AddVoiceState(discord.VoiceState{GuildID: 100, ChannelID: &vcID, UserID: 42})
	caches.AddVoiceState(discord.VoiceState{GuildID: 100, ChannelID: &vcID, UserID: 77})
	caches.AddMember(discord.Member{GuildID: 100, User: discord.User{ID: 77, Bot: true}})
	otherVC := snowflake.ID(201)
	caches.AddVoiceState(discord.VoiceState{GuildID: 100, ChannelID: &otherVC, UserID: 88})

	client := &bot.Client{
		ApplicationID: 999,
		Gateway:       gw,
		Caches:        caches,
	}
	b.mu.Lock()
	b.client = client
	b.mu.Unlock()
	b.guildMeta.UpsertCacheGuild(discord.CacheGuild{Guild: discord.Guild{ID: 100, Name: "Test Guild"}})
	b.pipeline.SetVoiceManager(vMgr, 999)
	b.pipeline.SetInspector(disgoVoiceInspector{client: client})

	ready := make(chan error, 1)
	_ = b.pipeline.Join(ctx, 100, vcID, 300, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err })
	<-ready

	// Feed bot voice state + server update so voice credentials are recorded for Direct Re-attach.
	b.pipeline.HandleVoiceStateUpdate(discord.VoiceState{
		GuildID: 100, UserID: 999, ChannelID: &vcID, SessionID: "voice-s1", SelfDeaf: true,
	}, true)
	ep := "c-sin01.discord.media:443"
	b.pipeline.HandleVoiceServerUpdate(100, &ep, "voice-tok-1")

	// Simulate message arriving right as drain begins.
	b.pipeline.BeginDrain()
	if ok := b.handleIncomingGuildMessageWithID(100, 300, 8001, 42, false, false, "引き継ぐメッセージ"); !ok {
		t.Fatal("expected message accepted during drain")
	}

	if err := b.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	// Verify Close Code 4000 ONLY (never 1000/1001) and ZERO Opcode 4 leave calls!
	gw.mu.Lock()
	codes := append([]int(nil), gw.closeCodes...)
	gw.mu.Unlock()
	if len(codes) != 1 || codes[0] != speech.HandoffCloseCode {
		t.Fatalf("expected Gateway closed ONLY with code %d, got %v", speech.HandoffCloseCode, codes)
	}
	if vcConn.closeCalls.Load() != 0 || vMgr.closeCalls.Load() != 0 {
		t.Fatalf("handoff shutdown must NEVER call conn.Close or VoiceManager.Close, got conn=%d mgr=%d",
			vcConn.closeCalls.Load(), vMgr.closeCalls.Load())
	}

	// New container boots and consumes handoff.json.
	h, err := ConsumeHandoffState(dataDir)
	if err != nil || h == nil {
		t.Fatalf("ConsumeHandoffState: h=%+v err=%v", h, err)
	}
	if !h.CanResume(now.Add(5 * time.Second)) {
		t.Fatal("expected handoff state resumable")
	}
	if len(h.Sessions) != 1 || h.Sessions[0].VoiceEndpoint != ep || h.Sessions[0].VoiceToken != "voice-tok-1" ||
		h.Sessions[0].VoiceSessionID != "voice-s1" || len(h.Sessions[0].PendingUtterances) != 1 ||
		h.Sessions[0].PendingUtterances[0].MessageID != 8001 {
		t.Fatalf("unexpected persisted session state: %+v", h.Sessions)
	}

	b2 := NewBot(Config{
		DataDir:  dataDir,
		Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: "http://127.0.0.1:1"},
	}, st, nil, nil)
	b2.nowFn = func() time.Time { return now.Add(5 * time.Second) }

	caches2 := cache.New(
		cache.WithCaches(cache.FlagChannels, cache.FlagVoiceStates),
		cache.WithMemberCache(newBotFlagMemberCache()),
	)
	client2 := &bot.Client{
		ApplicationID: 999,
		Caches:        caches2,
		VoiceManager:  voice.NewManager(func(context.Context, snowflake.ID, *snowflake.ID, bool, bool) error { return nil }, 999),
	}
	b2.prepareHandoffRestore(client2, h)

	if client2.ID() != 999 {
		t.Fatalf("expected hydrated SelfUser ID 999, got %d", client2.ID())
	}
	if vs, ok := caches2.VoiceState(100, 42); !ok || vs.ChannelID == nil || *vs.ChannelID != 200 {
		t.Fatalf("expected user 42 voice state hydrated, got vs=%+v ok=%v", vs, ok)
	}
	if vs, ok := caches2.VoiceState(100, 88); !ok || vs.ChannelID == nil || *vs.ChannelID != 201 {
		t.Fatalf("expected other-VC user 88 voice state hydrated for /join, got vs=%+v ok=%v", vs, ok)
	}
	if m, ok := caches2.Member(100, 77); !ok || !m.User.Bot {
		t.Fatalf("expected bot member flag hydrated for user 77, got m=%+v ok=%v", m, ok)
	}
	if meta, ok := b2.guildMeta.Get(100); !ok || meta.Name != "Test Guild" {
		t.Fatalf("expected guildMeta hydrated, got %+v ok=%v", meta, ok)
	}
	// Duplicate replay of 8001 must be rejected by hydrated msgDedup!
	if b2.msgDedup.Add(8001) {
		t.Fatal("expected already-processed message 8001 rejected by hydrated msgDedup")
	}
	_ = b2.Shutdown(ctx)
}

type fakeMessagesFetcher struct {
	mu      sync.Mutex
	calls   int
	afterID snowflake.ID
	msgs    []discord.Message
}

func (f *fakeMessagesFetcher) GetMessages(_ snowflake.ID, _, _, after snowflake.ID, _ int, _ ...rest.RequestOpt) ([]discord.Message, error) {
	f.mu.Lock()
	f.calls++
	f.afterID = after
	out := append([]discord.Message(nil), f.msgs...)
	f.mu.Unlock()
	return out, nil
}

func TestBotInvalidSessionFallbackRESTDifferentialRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	now := time.Unix(1750000000, 0).UTC()
	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: "http://127.0.0.1:1"}}, st, nil, nil)
	b.nowFn = func() time.Time { return now }
	b.pipeline.SetVoiceManager(fakeVoiceMgr{}, 999)

	guildID := snowflake.ID(100)
	vcID := snowflake.ID(200)
	tcID := snowflake.ID(300)

	// Restore session as if handoff.json was loaded, then pause worker drain so we can verify queue order.
	b.pipeline.BeginDrain()
	b.msgDedup.Seed([]snowflake.ID{5000, 5001})
	hs := HandoffVoiceSession{
		GuildID:          guildID,
		VoiceChannelID:   vcID,
		TextChannelID:    tcID,
		AutoReadVCChat:   false,
		LastSeenMessages: map[snowflake.ID]snowflake.ID{tcID: 5000},
		VCMemberIDs:      []snowflake.ID{42},
	}
	b.pipeline.RestoreHandoffSessions([]speech.HandoffSessionState{
		{
			GuildID:        guildID,
			VoiceChannelID: vcID,
			TextChannelID:  tcID,
			AutoReadVCChat: false,
			VCMemberIDs:    []snowflake.ID{42},
			PendingUtterances: []speech.UtteranceTask{
				{
					MessageID: 5001,
					ChannelID: tcID,
					Request:   speech.SynthesisRequest{Provider: speech.ProviderOpenJTalk, VoiceID: "mei_normal"},
					Chunks:    []string{"既存キュー"},
				},
			},
		},
	})

	// Discord REST returns newest-to-oldest:
	// 5004 (fresh), 5003 (bot -> skip), 5002 (fresh), 5001 (dup in msgDedup -> skip), 5005 (stale >5m -> skip)
	fetcher := &fakeMessagesFetcher{
		msgs: []discord.Message{
			{ID: 5004, ChannelID: tcID, Author: discord.User{ID: 42}, Content: "二番目の未読", CreatedAt: now.Add(-10 * time.Second)},
			{ID: 5003, ChannelID: tcID, Author: discord.User{ID: 77, Bot: true}, Content: "ボット発話", CreatedAt: now.Add(-20 * time.Second)},
			{ID: 5002, ChannelID: tcID, Author: discord.User{ID: 42}, Content: "一番目の未読", CreatedAt: now.Add(-30 * time.Second)},
			{ID: 5001, ChannelID: tcID, Author: discord.User{ID: 42}, Content: "重複メッセージ", CreatedAt: now.Add(-40 * time.Second)},
			{ID: 5005, ChannelID: tcID, Author: discord.User{ID: 42}, Content: "古すぎるメッセージ", CreatedAt: now.Add(-6 * time.Minute)},
		},
	}

	recovered := b.recoverMissedMessagesREST(ctx, fetcher, guildID, hs)
	if recovered != 2 {
		t.Fatalf("expected 2 recovered missed messages, got %d", recovered)
	}
	if fetcher.calls != 1 || fetcher.afterID != 5000 {
		t.Fatalf("expected 1 REST call with after=5000, got calls=%d after=%d", fetcher.calls, fetcher.afterID)
	}

	// Live MESSAGE_CREATE for 5004 arriving later must be deduplicated!
	if b.handleIncomingGuildMessageWithID(guildID, tcID, 5004, 42, false, false, "二番目の未読") {
		t.Fatal("expected duplicate live message 5004 deduplicated after REST recovery")
	}

	snaps := b.pipeline.SnapshotForHandoff()
	if len(snaps) != 1 || len(snaps[0].PendingUtterances) != 3 {
		t.Fatalf("expected 3 utterances [5001, 5002, 5004], got %+v", snaps)
	}
	gotIDs := []snowflake.ID{
		snaps[0].PendingUtterances[0].MessageID,
		snaps[0].PendingUtterances[1].MessageID,
		snaps[0].PendingUtterances[2].MessageID,
	}
	if gotIDs[0] != 5001 || gotIDs[1] != 5002 || gotIDs[2] != 5004 {
		t.Fatalf("expected chronological order [5001, 5002, 5004], got %v", gotIDs)
	}

	// Empty LastSeenMessages must still recover first-ever messages using synthetic timestamp snowflake!
	b.handoff.setSavedAt(now.Add(-10 * time.Second))
	firstMsgID := snowflake.New(now.Add(-2 * time.Second))
	emptyLastSeenFetcher := &fakeMessagesFetcher{
		msgs: []discord.Message{
			{ID: firstMsgID, ChannelID: tcID, Author: discord.User{ID: 42}, Content: "初回メッセージ", CreatedAt: now.Add(-2 * time.Second)},
		},
	}
	hsEmpty := hs
	hsEmpty.LastSeenMessages = nil
	hsEmpty.JoinedAt = now.Add(-30 * time.Second)
	if rec2 := b.recoverMissedMessagesREST(ctx, emptyLastSeenFetcher, guildID, hsEmpty); rec2 != 1 {
		t.Fatalf("expected 1 recovered message via synthetic snowflake fallback, got %d (afterID=%d)", rec2, emptyLastSeenFetcher.afterID)
	}
	_ = b.Shutdown(ctx)
}

type failingOnceVoiceConn struct {
	voice.Conn
	openCalls atomic.Int32
	failFirst bool
}

func (c *failingOnceVoiceConn) Open(_ context.Context, _ snowflake.ID, _, _ bool) error {
	if c.openCalls.Add(1) == 1 && c.failFirst {
		return context.DeadlineExceeded
	}
	return nil
}

func (c *failingOnceVoiceConn) Close(_ context.Context) {}

func (c *failingOnceVoiceConn) SetOpusFrameProvider(_ voice.OpusFrameProvider) {}

func (c *failingOnceVoiceConn) Gateway() voice.Gateway { return nil }

func (c *failingOnceVoiceConn) UDP() voice.UDPConn { return nil }

type scriptedVoiceMgr struct {
	mu      sync.Mutex
	factory func(snowflake.ID) voice.Conn
	conns   map[snowflake.ID]voice.Conn
}

func (m *scriptedVoiceMgr) CreateConn(gid snowflake.ID) voice.Conn {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.conns == nil {
		m.conns = make(map[snowflake.ID]voice.Conn)
	}
	if c, ok := m.conns[gid]; ok {
		return c
	}
	c := m.factory(gid)
	m.conns[gid] = c
	return c
}

func (m *scriptedVoiceMgr) GetConn(gid snowflake.ID) voice.Conn {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conns[gid]
}

func (m *scriptedVoiceMgr) RemoveConn(gid snowflake.ID) {
	m.mu.Lock()
	delete(m.conns, gid)
	m.mu.Unlock()
}

func (m *scriptedVoiceMgr) Close(_ context.Context) {}

func waitForBootMode(t *testing.T, b *Bot, want string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if b.BootMode() == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for BootMode=%q, got %q", want, b.BootMode())
}

func TestBotBootModeTransitions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	newTestClient := func() *bot.Client {
		return &bot.Client{
			ApplicationID: 999,
			Caches: cache.New(
				cache.WithCaches(cache.FlagChannels, cache.FlagVoiceStates),
				cache.WithMemberCache(newBotFlagMemberCache()),
			),
			VoiceManager: voice.NewManager(func(context.Context, snowflake.ID, *snowflake.ID, bool, bool) error { return nil }, 999),
		}
	}

	// 1. Idle handoff (0 sessions): cold -> handoff_pending -> handoff_resumed, unaffected by later reconnects.
	b1 := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: "http://127.0.0.1:1"}}, st, nil, nil)
	if b1.BootMode() != BootModeCold || b1.Draining() {
		t.Fatalf("expected initial cold/non-draining, got mode=%q draining=%v", b1.BootMode(), b1.Draining())
	}
	b1.prepareHandoffRestore(newTestClient(), &HandoffState{
		Version:   handoffStateVersion,
		SavedAt:   time.Now().UTC(),
		BotUserID: 999,
	})
	if b1.BootMode() != BootModeHandoffPending {
		t.Fatalf("expected handoff_pending after prepareHandoffRestore, got %q", b1.BootMode())
	}
	b1.onResumed(&events.Resumed{})
	if b1.BootMode() != BootModeHandoffResumed {
		t.Fatalf("expected handoff_resumed after idle onResumed, got %q", b1.BootMode())
	}
	// Later routine reconnect / ready must NOT overwrite resolved boot_mode.
	b1.handleHandoffReadyFallback()
	b1.onResumed(&events.Resumed{})
	if b1.BootMode() != BootModeHandoffResumed {
		t.Fatalf("expected resolved handoff_resumed preserved across later events, got %q", b1.BootMode())
	}
	_ = b1.Shutdown(ctx)

	// 2. Active VC seamless handoff (Attempt 2 same-channel Op4 succeeds) -> handoff_resumed.
	b2 := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: "http://127.0.0.1:1"}}, st, nil, nil)
	b2.prepareHandoffRestore(newTestClient(), &HandoffState{
		Version:   handoffStateVersion,
		SavedAt:   time.Now().UTC(),
		BotUserID: 999,
		Sessions: []HandoffVoiceSession{{
			GuildID:        100,
			VoiceChannelID: 200,
			TextChannelID:  300,
			VCMemberIDs:    []snowflake.ID{42},
		}},
	})
	b2.pipeline.SetVoiceManager(&scriptedVoiceMgr{
		factory: func(snowflake.ID) voice.Conn { return &failingOnceVoiceConn{failFirst: false} },
	}, 999)
	b2.onResumed(&events.Resumed{})
	waitForBootMode(t, b2, BootModeHandoffResumed)
	_ = b2.Shutdown(ctx)

	// 3. Active VC leave+rejoin fallback (Attempt 2 fails -> Attempt 3 succeeds) -> handoff_fallback.
	b3 := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: "http://127.0.0.1:1"}}, st, nil, nil)
	b3.prepareHandoffRestore(newTestClient(), &HandoffState{
		Version:   handoffStateVersion,
		SavedAt:   time.Now().UTC(),
		BotUserID: 999,
		Sessions: []HandoffVoiceSession{{
			GuildID:        101,
			VoiceChannelID: 201,
			TextChannelID:  301,
			VCMemberIDs:    []snowflake.ID{42},
		}},
	})
	var connIdx atomic.Int32
	b3.pipeline.SetVoiceManager(&scriptedVoiceMgr{
		factory: func(snowflake.ID) voice.Conn {
			return &failingOnceVoiceConn{failFirst: connIdx.Add(1) == 1}
		},
	}, 999)
	b3.onResumed(&events.Resumed{})
	waitForBootMode(t, b3, BootModeHandoffFallback)
	_ = b3.Shutdown(ctx)

	// 4. INVALID_SESSION fallback (onReady while handoffPending) -> handoff_fallback.
	// A subsequent routine onResumed must NOT clear remaining handoffFallback / handoffSessions.
	b4 := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: "http://127.0.0.1:1"}}, st, nil, nil)
	b4.prepareHandoffRestore(newTestClient(), &HandoffState{
		Version:   handoffStateVersion,
		SavedAt:   time.Now().UTC(),
		BotUserID: 999,
		Sessions: []HandoffVoiceSession{{
			GuildID:        104,
			VoiceChannelID: 204,
			TextChannelID:  304,
			VCMemberIDs:    []snowflake.ID{42},
		}},
	})
	b4.handleHandoffReadyFallback()
	if b4.BootMode() != BootModeHandoffFallback {
		t.Fatalf("expected handoff_fallback on INVALID_SESSION, got %q", b4.BootMode())
	}
	b4.onResumed(&events.Resumed{})
	if hs, ok := b4.popHandoffFallbackSession(104); !ok || hs.VoiceChannelID != 204 {
		t.Fatalf("expected routine onResumed to preserve pending fallback session 104, got ok=%v hs=%+v", ok, hs)
	}
	_ = b4.Shutdown(ctx)

	// 5. Multi-guild mixed handoff (guild 105 seamless, guild 106 Attempt-3 fallback) -> handoff_fallback.
	b5 := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: "http://127.0.0.1:1"}}, st, nil, nil)
	b5.prepareHandoffRestore(newTestClient(), &HandoffState{
		Version:   handoffStateVersion,
		SavedAt:   time.Now().UTC(),
		BotUserID: 999,
		Sessions: []HandoffVoiceSession{
			{GuildID: 105, VoiceChannelID: 205, TextChannelID: 305, VCMemberIDs: []snowflake.ID{42}},
			{GuildID: 106, VoiceChannelID: 206, TextChannelID: 306, VCMemberIDs: []snowflake.ID{42}},
		},
	})
	var guild106Calls atomic.Int32
	b5.pipeline.SetVoiceManager(&scriptedVoiceMgr{
		factory: func(gid snowflake.ID) voice.Conn {
			if gid == 106 {
				return &failingOnceVoiceConn{failFirst: guild106Calls.Add(1) == 1}
			}
			return &failingOnceVoiceConn{failFirst: false}
		},
	}, 999)
	b5.onResumed(&events.Resumed{})
	waitForBootMode(t, b5, BootModeHandoffFallback)
	_ = b5.Shutdown(ctx)
}

func TestBotShutdownKeepsHealthyDuringUtteranceDrain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: "http://127.0.0.1:1"}}, st, nil, nil)
	b.healthy.Store(true)

	// Block WaitDrain by using a synthetic pipeline with a slow in-flight chunk synthesis.
	synthStarted := make(chan struct{})
	allowFinish := make(chan struct{})
	b.pipeline = speech.NewPipeline(blockingSynth{
		onSynthesize: func(_ context.Context, _ speech.SynthesisRequest) ([]byte, bool, error) {
			select {
			case <-synthStarted:
			default:
				close(synthStarted)
			}
			<-allowFinish
			return nil, false, context.Canceled
		},
	}, nil)
	b.pipeline.SetVoiceManager(fakeVoiceMgr{}, 999)
	ready := make(chan error, 1)
	_ = b.pipeline.Join(ctx, 100, 200, 300, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err })
	<-ready
	_, _ = b.pipeline.EnqueueTextWithMessageID(100, 300, 9001, "ドレインテスト", speech.SynthesisRequest{
		Provider: speech.ProviderOpenJTalk, VoiceID: "mei_normal",
	}, nil, 90, true)
	<-synthStarted

	done := make(chan error, 1)
	go func() {
		done <- b.Shutdown(ctx)
	}()

	// Wait until Shutdown enters draining; b.Healthy() must remain true while draining!
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !b.Draining() {
		time.Sleep(5 * time.Millisecond)
	}
	if !b.Draining() {
		t.Fatal("expected Draining() == true once Shutdown begins")
	}
	if !b.Healthy() {
		t.Fatal("expected Healthy() to remain true while draining active utterance before Gateway close")
	}

	close(allowFinish)
	if err := <-done; err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if !b.Draining() {
		t.Fatal("expected Draining() == true after Shutdown")
	}
	if b.Healthy() {
		t.Fatal("expected Healthy() == false once Gateway cutover/teardown ran")
	}
}

type blockingSynth struct {
	onSynthesize func(context.Context, speech.SynthesisRequest) ([]byte, bool, error)
}

func (s blockingSynth) Synthesize(ctx context.Context, req speech.SynthesisRequest) ([]byte, bool, error) {
	return s.onSynthesize(ctx, req)
}

type fakeChannelMessagesFetcher struct {
	mu      sync.Mutex
	msgs    map[snowflake.ID][]discord.Message
	fetched []struct {
		channelID snowflake.ID
		afterID   snowflake.ID
	}
	calls atomic.Int32
}

func (f *fakeChannelMessagesFetcher) GetMessages(channelID, _, _, afterID snowflake.ID, _ int, _ ...rest.RequestOpt) ([]discord.Message, error) {
	f.mu.Lock()
	f.fetched = append(f.fetched, struct {
		channelID snowflake.ID
		afterID   snowflake.ID
	}{channelID: channelID, afterID: afterID})
	out := f.msgs[channelID]
	f.mu.Unlock()
	f.calls.Add(1)
	return out, nil
}

type signalingVoiceConn struct {
	voice.Conn
	attachOnce sync.Once
	attachedCh chan struct{}
}

func (c *signalingVoiceConn) Open(_ context.Context, _ snowflake.ID, _, _ bool) error { return nil }
func (c *signalingVoiceConn) Close(_ context.Context)                                 {}
func (c *signalingVoiceConn) SetOpusFrameProvider(_ voice.OpusFrameProvider) {
	c.attachOnce.Do(func() { close(c.attachedCh) })
}
func (c *signalingVoiceConn) Gateway() voice.Gateway { return nil }
func (c *signalingVoiceConn) UDP() voice.UDPConn     { return nil }

type signalingVoiceMgr struct {
	conn *signalingVoiceConn
}

func (m *signalingVoiceMgr) CreateConn(_ snowflake.ID) voice.Conn { return m.conn }
func (m *signalingVoiceMgr) GetConn(_ snowflake.ID) voice.Conn    { return m.conn }
func (m *signalingVoiceMgr) RemoveConn(_ snowflake.ID)            {}
func (m *signalingVoiceMgr) Close(_ context.Context)              {}

func TestHandoffFallbackCleanupRecoveryAndPresenceUpdate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. DrainUnresolvedFallback respects shuttingDown guard and clears pending sessions when active.
	coord := newHandoffCoordinator()
	coord.seedPending(HandoffVoiceSession{GuildID: 1001, VoiceChannelID: 2001, TextChannelID: 3001})
	_, _ = coord.TriggerFallback(func() {})
	if drained := coord.DrainUnresolvedFallback(func() bool { return true }); drained != nil {
		t.Fatalf("DrainUnresolvedFallback during shutdown expected nil, got %v", drained)
	}
	drained := coord.DrainUnresolvedFallback(func() bool { return false })
	if len(drained) != 1 || drained[0] != 1001 {
		t.Fatalf("DrainUnresolvedFallback expected [1001], got %v", drained)
	}
	if _, ok := coord.PopFallback(1001); ok {
		t.Fatal("drained fallback session must no longer pop")
	}

	// 2. cleanupUnresolvedHandoffFallbacks discards pending sessions on pipeline.
	fix := newTestBotFixture(t, nil, nil, nil)
	sigConn := &signalingVoiceConn{attachedCh: make(chan struct{})}
	fix.bot.pipeline.SetVoiceManager(&signalingVoiceMgr{conn: sigConn}, 999999)

	fix.bot.pipeline.RestoreHandoffSessions([]speech.HandoffSessionState{{
		GuildID: 1002, VoiceChannelID: 2002, TextChannelID: 3002, VCMemberIDs: []snowflake.ID{42},
	}})
	fix.bot.handoff.seedPending(HandoffVoiceSession{GuildID: 1002, VoiceChannelID: 2002, TextChannelID: 3002})
	_, _ = fix.bot.handoff.TriggerFallback(func() {})
	fix.bot.cleanupUnresolvedHandoffFallbacks()
	if _, ok := fix.bot.popHandoffFallbackSession(1002); ok {
		t.Fatal("expected cleanupUnresolvedHandoffFallbacks to clear fallback session")
	}
	if _, _, connected := fix.bot.pipeline.MonitoredChannels(1002); connected {
		t.Fatal("expected cleanupUnresolvedHandoffFallbacks to discard guild 1002 from pipeline")
	}

	// 3a. Stage VC and empty VC both discard handoff session cleanly without invoking REST recovery.
	fetcher := &fakeChannelMessagesFetcher{
		msgs: map[snowflake.ID][]discord.Message{
			3004: {{
				ID:        5001,
				ChannelID: 3004,
				Author:    discord.User{ID: 42},
				Content:   "復旧テスト",
				CreatedAt: time.Now().UTC(),
			}},
		},
	}
	fix.bot.pipeline.RestoreHandoffSessions([]speech.HandoffSessionState{
		{GuildID: 1003, VoiceChannelID: 2003, TextChannelID: 3003, VCMemberIDs: []snowflake.ID{42}},
		{GuildID: 1005, VoiceChannelID: 2005, TextChannelID: 3005, VCMemberIDs: []snowflake.ID{42}},
	})
	fix.bot.dispatcher.BeginGuildRESTRecovery(1003)
	fix.bot.handleGuildReadyHandoffFallback(ctx, 1003, HandoffVoiceSession{GuildID: 1003, VoiceChannelID: 2003, TextChannelID: 3003}, fakeInspector{stage: map[snowflake.ID]bool{2003: true}}, map[snowflake.ID]struct{}{42: {}}, fetcher)
	if _, _, connected := fix.bot.pipeline.MonitoredChannels(1003); connected {
		t.Fatal("stage channel fallback must discard handoff session from pipeline")
	}
	fix.bot.dispatcher.BeginGuildRESTRecovery(1005)
	fix.bot.handleGuildReadyHandoffFallback(ctx, 1005, HandoffVoiceSession{GuildID: 1005, VoiceChannelID: 2005, TextChannelID: 3005}, fakeInspector{}, nil, fetcher)
	if _, _, connected := fix.bot.pipeline.MonitoredChannels(1005); connected {
		t.Fatal("empty VC fallback must discard handoff session from pipeline")
	}
	if fetcher.calls.Load() != 0 || fix.bot.dispatcher.restRecoveringCount.Load() != 0 {
		t.Fatalf("stage/empty fallbacks must skip REST fetch and release buffers: calls=%d recovering=%d", fetcher.calls.Load(), fix.bot.dispatcher.restRecoveringCount.Load())
	}

	// 3b. Populated VC reconnects voice AND completes REST differential recovery before test teardown.
	hsLive := HandoffVoiceSession{
		GuildID:          1004,
		VoiceChannelID:   2004,
		TextChannelID:    3004,
		LastSeenMessages: map[snowflake.ID]snowflake.ID{3004: 5000},
	}
	fix.bot.pipeline.RestoreHandoffSessions([]speech.HandoffSessionState{{
		GuildID:        1004,
		VoiceChannelID: 2004,
		TextChannelID:  3004,
		AutoReadVCChat: false,
		VCMemberIDs:    []snowflake.ID{42},
	}})
	fix.bot.dispatcher.BeginGuildRESTRecovery(1004)
	fix.bot.handleGuildReadyHandoffFallback(ctx, 1004, hsLive, fakeInspector{}, map[snowflake.ID]struct{}{42: {}}, fetcher)

	// Wait for BOTH detached goroutines: (a) ReconnectFallbackHandoffVoice attach, (b) FinishGuildRESTRecovery completion.
	select {
	case <-sigConn.attachedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ReconnectFallbackHandoffVoice to attach voice conn")
	}
	// FinishGuildRESTRecovery decrements restRecoveringCount before executing mergeFn, then deletes
	// d.msgQueues[1004] in its defer once mergeFn (and handleIncomingGuildMessageWithID -> lastSeen.Record) finishes.
	restRecoveryDone := func() bool {
		if fetcher.calls.Load() == 0 || fix.bot.dispatcher.restRecoveringCount.Load() != 0 {
			return false
		}
		fix.bot.dispatcher.msgMu.Lock()
		_, stillRunning := fix.bot.dispatcher.msgQueues[1004]
		fix.bot.dispatcher.msgMu.Unlock()
		return !stillRunning
	}
	deadline := time.Now().Add(2 * time.Second)
	for !restRecoveryDone() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !restRecoveryDone() {
		t.Fatalf("REST recovery goroutine did not complete cleanly: calls=%d recovering=%d", fetcher.calls.Load(), fix.bot.dispatcher.restRecoveringCount.Load())
	}
	fetcher.mu.Lock()
	var saw3004 bool
	for _, f := range fetcher.fetched {
		if f.channelID == 3004 && f.afterID == 5000 {
			saw3004 = true
		}
	}
	fetcher.mu.Unlock()
	if !saw3004 {
		t.Fatalf("expected GetMessages(channel=3004, after=5000), got %+v", fetcher.fetched)
	}
	if seen := fix.bot.lastSeen.GuildSnapshot(1004); seen[3004] != 5001 {
		t.Fatalf("expected recovered message 5001 recorded in lastSeen, got %+v", seen)
	}

	// 4. buildGatewayPresenceUpdate constructs standalone presence payloads across statuses and activities.
	wantActivityTypes := map[string]discord.ActivityType{
		store.PresenceActivityPlaying:   discord.ActivityTypeGame,
		store.PresenceActivityListening: discord.ActivityTypeListening,
		store.PresenceActivityWatching:  discord.ActivityTypeWatching,
		store.PresenceActivityCompeting: discord.ActivityTypeCompeting,
		store.PresenceActivityCustom:    discord.ActivityTypeCustom,
	}
	for _, st := range []string{store.PresenceStatusOnline, store.PresenceStatusIdle, store.PresenceStatusDND, store.PresenceStatusInvisible} {
		for _, act := range []string{store.PresenceActivityNone, store.PresenceActivityPlaying, store.PresenceActivityListening, store.PresenceActivityWatching, store.PresenceActivityCompeting, store.PresenceActivityCustom} {
			p := store.BotPresence{Status: st, ActivityType: act, ActivityText: "読み上げ中"}
			upd := buildGatewayPresenceUpdate(p)
			if string(upd.Status) != st {
				t.Fatalf("buildGatewayPresenceUpdate(%s/%s) status=%q, want %q", st, act, upd.Status, st)
			}
			if act == store.PresenceActivityNone {
				if len(upd.Activities) != 0 {
					t.Fatalf("PresenceActivityNone must produce 0 activities, got %+v", upd.Activities)
				}
				continue
			}
			if len(upd.Activities) != 1 || upd.Activities[0].Type != wantActivityTypes[act] {
				t.Fatalf("buildGatewayPresenceUpdate(%s/%s) activities=%+v, want type %v", st, act, upd.Activities, wantActivityTypes[act])
			}
			if act == store.PresenceActivityCustom {
				if upd.Activities[0].State == nil || *upd.Activities[0].State != "読み上げ中" {
					t.Fatalf("custom activity expected State=読み上げ中, got %+v", upd.Activities[0])
				}
			} else if upd.Activities[0].Name != "読み上げ中" {
				t.Fatalf("%s activity expected Name=読み上げ中, got %+v", act, upd.Activities[0])
			}
		}
	}
}
