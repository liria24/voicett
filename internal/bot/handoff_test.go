package bot

import (
	"context"
	"os"
	"path/filepath"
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

func TestTrackedEventDispatcherStrictFIFOOrderAndWaitInFlight(t *testing.T) {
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
	// Begin drain so queued tasks stay in queue without worker popping them, letting us inspect exact FIFO order!
	b.pipeline.BeginDrain()

	gid := snowflake.ID(100)
	const total = 15
	for i := 1; i <= total; i++ {
		msgID := snowflake.ID(1000 + i)
		b.dispatcher.OnEvent(&events.GuildMessageCreate{
			GenericGuildMessage: &events.GenericGuildMessage{
				GenericEvent: events.NewGenericEvent(nil, 100+i, 0),
				GuildID:      gid,
				ChannelID:    300,
				MessageID:    msgID,
				Message: discord.Message{
					ID:      msgID,
					Author:  discord.User{ID: 42},
					Content: "メッセージ" + msgID.String(),
				},
			},
		})
	}

	wCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	lastSeq, err := b.dispatcher.CloseAndWait(wCtx)
	if err != nil {
		t.Fatalf("CloseAndWait: %v", err)
	}
	if lastSeq != 100+total {
		t.Fatalf("expected lastAcceptedSeq=%d, got %d", 100+total, lastSeq)
	}

	// Late event arriving after CloseAndWait MUST be rejected cleanly (zero panic/race, not queued).
	lateID := snowflake.ID(2000)
	b.dispatcher.OnEvent(&events.GuildMessageCreate{
		GenericGuildMessage: &events.GenericGuildMessage{
			GenericEvent: events.NewGenericEvent(nil, 999, 0),
			GuildID:      gid,
			ChannelID:    300,
			MessageID:    lateID,
			Message: discord.Message{
				ID:      lateID,
				Author:  discord.User{ID: 42},
				Content: "クローズ後メッセージ",
			},
		},
	})

	snaps := b.pipeline.SnapshotForHandoff()
	if len(snaps) != 1 || len(snaps[0].PendingUtterances) != total {
		t.Fatalf("expected %d queued messages (excluding post-close event), got %+v", total, snaps)
	}
	for i := 0; i < total; i++ {
		want := snowflake.ID(1001 + i)
		if got := snaps[0].PendingUtterances[i].MessageID; got != want {
			t.Fatalf("out-of-order message at idx %d: got %d want %d", i, got, want)
		}
	}
	_ = b.Shutdown(ctx)
}

func TestTrackedEventDispatcherOrdersVoiceKickBeforeResumed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: "http://127.0.0.1:1"}}, st, nil, nil)
	vcConn := &trackingVoiceConn{}
	b.pipeline.SetVoiceManager(&trackingVoiceMgr{conn: vcConn}, 999)

	b.handoff.seedPending(HandoffVoiceSession{GuildID: 100, VoiceChannelID: 200, TextChannelID: 300})
	b.pipeline.RestoreHandoffSessions([]speech.HandoffSessionState{{
		GuildID:        100,
		VoiceChannelID: 200,
		TextChannelID:  300,
		VCMemberIDs:    []snowflake.ID{42},
	}})

	// Dispatch replayed VOICE_STATE_UPDATE(bot kicked) immediately followed by RESUMED.
	// Strict FIFO state queue guarantees the kick tears down guild 100 BEFORE onResumed runs!
	b.dispatcher.OnEvent(&events.GuildVoiceStateUpdate{
		GenericGuildVoiceState: &events.GenericGuildVoiceState{
			GenericEvent: events.NewGenericEvent(nil, 50, 0),
			VoiceState:   discord.VoiceState{GuildID: 100, UserID: 999, ChannelID: nil},
			Member:       discord.Member{User: discord.User{ID: 999, Bot: true}},
		},
	})
	b.dispatcher.OnEvent(&events.Resumed{
		GenericEvent: events.NewGenericEvent(nil, 51, 0),
	})

	if _, err := b.dispatcher.CloseAndWait(ctx); err != nil {
		t.Fatalf("CloseAndWait: %v", err)
	}
	if _, _, ok := b.pipeline.MonitoredChannels(100); ok {
		t.Fatal("expected bot kick ordered before RESUMED so session stays torn down")
	}
	_ = b.Shutdown(ctx)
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
func (c *trackingVoiceConn) Close(_ context.Context)                                 { c.closeCalls.Add(1) }
func (c *trackingVoiceConn) SetOpusFrameProvider(_ voice.OpusFrameProvider)          {}
func (c *trackingVoiceConn) Gateway() voice.Gateway                                  { return nil }
func (c *trackingVoiceConn) UDP() voice.UDPConn                                      { return nil }

type trackingVoiceMgr struct {
	conn       *trackingVoiceConn
	closeCalls atomic.Int32
}

func (m *trackingVoiceMgr) CreateConn(_ snowflake.ID) voice.Conn { return m.conn }
func (m *trackingVoiceMgr) GetConn(_ snowflake.ID) voice.Conn    { return m.conn }
func (m *trackingVoiceMgr) RemoveConn(_ snowflake.ID)            {}
func (m *trackingVoiceMgr) Close(_ context.Context)              { m.closeCalls.Add(1) }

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
func (c *failingOnceVoiceConn) Close(_ context.Context)                        {}
func (c *failingOnceVoiceConn) SetOpusFrameProvider(_ voice.OpusFrameProvider) {}
func (c *failingOnceVoiceConn) Gateway() voice.Gateway                         { return nil }
func (c *failingOnceVoiceConn) UDP() voice.UDPConn                             { return nil }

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
