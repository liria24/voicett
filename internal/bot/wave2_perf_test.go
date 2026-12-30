package bot

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/store"
)

func TestDispatcherEarlyDropAdvancesSeqAndRespectsRESTRecovery(t *testing.T) {
	t.Parallel()
	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: "remote"}}, nil, nil, nil)
	b.pipeline.SetVoiceManager(nil, snowflake.ID(9999))

	// Unmonitored MESSAGE_CREATE should be dropped lock-free without allocating a guildMsgQueue
	// while still advancing tracked lastAcceptedSeq.
	ev := &events.GuildMessageCreate{
		GenericGuildMessage: &events.GenericGuildMessage{
			GenericEvent: events.NewGenericEvent(nil, 42, 0),
			ChannelID:    snowflake.ID(200),
			GuildID:      snowflake.ID(100),
		},
	}
	b.dispatcher.OnEvent(ev)

	b.dispatcher.msgMu.Lock()
	qLen := len(b.dispatcher.msgQueues)
	b.dispatcher.msgMu.Unlock()
	if qLen != 0 {
		t.Fatalf("expected 0 msgQueues allocated for unmonitored message, got %d", qLen)
	}

	// Non-bot GuildVoiceStateUpdate for an unmonitored guild should also be early-dropped.
	vsu := &events.GuildVoiceStateUpdate{
		GenericGuildVoiceState: &events.GenericGuildVoiceState{
			GenericEvent: events.NewGenericEvent(nil, 43, 0),
			VoiceState: discord.VoiceState{
				GuildID: snowflake.ID(100),
				UserID:  snowflake.ID(5555),
			},
		},
	}
	b.dispatcher.OnEvent(vsu)

	// During BeginGuildRESTRecovery, live MESSAGE_CREATE events MUST bypass earlydrop and buffer.
	b.dispatcher.BeginGuildRESTRecovery(snowflake.ID(100))
	liveEv := &events.GuildMessageCreate{
		GenericGuildMessage: &events.GenericGuildMessage{
			GenericEvent: events.NewGenericEvent(nil, 44, 0),
			ChannelID:    snowflake.ID(200),
			GuildID:      snowflake.ID(100),
			Message:      discord.Message{ID: snowflake.ID(7001), Content: "buffered"},
		},
	}
	b.dispatcher.OnEvent(liveEv)

	var gotBuffered []*events.GuildMessageCreate
	b.dispatcher.FinishGuildRESTRecovery(snowflake.ID(100), func(bufferedLive []*events.GuildMessageCreate) {
		gotBuffered = append(gotBuffered, bufferedLive...)
	})
	if len(gotBuffered) != 1 || gotBuffered[0].Message.ID != snowflake.ID(7001) {
		t.Fatalf("expected buffered live message during REST recovery, got %+v", gotBuffered)
	}
	if b.dispatcher.restRecoveringCount.Load() != 0 {
		t.Fatalf("expected restRecoveringCount=0 after FinishGuildRESTRecovery, got %d", b.dispatcher.restRecoveringCount.Load())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	lastSeq, err := b.dispatcher.CloseAndWait(ctx)
	if err != nil {
		t.Fatalf("CloseAndWait: %v", err)
	}
	if lastSeq != 44 {
		t.Fatalf("CloseAndWait lastSeq = %d, want 44", lastSeq)
	}

	// Post-close earlydrop event must NOT advance lastAcceptedSeq.
	lateEv := &events.GuildMessageCreate{
		GenericGuildMessage: &events.GenericGuildMessage{
			GenericEvent: events.NewGenericEvent(nil, 99, 0),
			ChannelID:    snowflake.ID(200),
			GuildID:      snowflake.ID(100),
		},
	}
	b.dispatcher.OnEvent(lateEv)
	b.dispatcher.mu.Lock()
	afterCloseSeq := b.dispatcher.lastAcceptedSeq
	b.dispatcher.mu.Unlock()
	if afterCloseSeq != 44 {
		t.Fatalf("expected post-close seq frozen at 44, got %d", afterCloseSeq)
	}
}

func TestDispatcherVoiceQueuesBarrierOrdering(t *testing.T) {
	t.Parallel()
	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: "remote"}}, nil, nil, nil)
	b.pipeline.SetVoiceManager(nil, snowflake.ID(9999))

	// Enqueue voice updates for two distinct guilds followed by a Resumed barrier,
	// then another voice update, and verify CloseAndWait drains all cleanly without races.
	for i := 1; i <= 4; i++ {
		gid := snowflake.ID(100 + (i % 2))
		b.dispatcher.OnEvent(&events.GuildVoiceStateUpdate{
			GenericGuildVoiceState: &events.GenericGuildVoiceState{
				GenericEvent: events.NewGenericEvent(nil, i, 0),
				VoiceState: discord.VoiceState{
					GuildID: gid,
					UserID:  snowflake.ID(9999), // bot self -> bypasses earlydrop
				},
			},
		})
	}
	b.dispatcher.OnEvent(&events.Resumed{
		GenericEvent: events.NewGenericEvent(nil, 5, 0),
	})
	b.dispatcher.OnEvent(&events.VoiceServerUpdate{
		GenericEvent: events.NewGenericEvent(nil, 6, 0),
		GuildID:      snowflake.ID(101),
	})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	lastSeq, err := b.dispatcher.CloseAndWait(ctx)
	if err != nil {
		t.Fatalf("CloseAndWait: %v", err)
	}
	if lastSeq != 6 {
		t.Fatalf("CloseAndWait lastSeq = %d, want 6", lastSeq)
	}
}

func TestGCTunerSmallScaleIdleAndBurstTransitions(t *testing.T) {
	t.Parallel()
	now := time.Unix(1750000000, 0).UTC()
	var clockMu sync.Mutex
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	var callsMu sync.Mutex
	var calls []int
	tuner := newGCTunerWithHooks(true, 100, 400, func(pct int) int {
		callsMu.Lock()
		calls = append(calls, pct)
		callsMu.Unlock()
		return pct
	}, clock)

	// Small-scale 1 VC -> stays at default 100 (0 transitions).
	tuner.OnSessionsChanged(1)
	if len(calls) != 0 {
		t.Fatalf("expected 0 GOGC changes for 1 VC small-scale, got %v", calls)
	}

	// 2+ VCs -> boosts to 400.
	tuner.OnSessionsChanged(2)
	if len(calls) != 1 || calls[0] != 400 {
		t.Fatalf("expected boost to 400 at 2 VCs, got %v", calls)
	}

	// Dropping 2 -> 1 VC restores GOGC to 100 so small-scale memory doesn't stay stuck at 400%.
	tuner.OnSessionsChanged(1)
	if len(calls) != 2 || calls[1] != 100 {
		t.Fatalf("expected restore to 100 when dropping 2 -> 1 VC, got %v", calls)
	}

	// Re-boost via 2 VCs then OnIdle -> restores to 100.
	tuner.OnSessionsChanged(2)
	tuner.OnIdle()
	if len(calls) != 4 || calls[2] != 400 || calls[3] != 100 {
		t.Fatalf("expected boost(400) + OnIdle restore(100), got %v", calls)
	}

	// High Gateway event rate at 0 VCs (e.g. startup GUILD_CREATE storm) must NOT boost GOGC (Sleep-Safe).
	for i := 0; i < 256; i++ {
		tuner.ObserveEvent()
	}
	advance(100 * time.Millisecond) // 256 events / 0.1s = 2560 eps
	for i := 0; i < 256; i++ {
		tuner.ObserveEvent()
	}
	if len(calls) != 4 {
		t.Fatalf("expected 0-VC event burst NOT to boost GOGC, got %v", calls)
	}

	// High Gateway event rate while at least 1 VC is active boosts to 400, then quiet restores to 100.
	tuner.OnSessionsChanged(1)
	for i := 0; i < 256; i++ {
		tuner.ObserveEvent()
	}
	advance(100 * time.Millisecond)
	for i := 0; i < 256; i++ {
		tuner.ObserveEvent()
	}
	if len(calls) != 5 || calls[4] != 400 {
		t.Fatalf("expected 1-VC burst event rate to boost GOGC to 400, got %v", calls)
	}
	advance(20 * time.Second) // 256 events / 20s = 12.8 eps
	for i := 0; i < 256; i++ {
		tuner.ObserveEvent()
	}
	if len(calls) != 6 || calls[5] != 100 {
		t.Fatalf("expected low event rate at 1 VC to restore GOGC to 100, got %v", calls)
	}

	// Disabled tuner (explicit GOGC env) never invokes SetGCPercent.
	var disabledCalls atomic.Int32
	disabled := newGCTunerWithHooks(false, 100, 400, func(int) int {
		disabledCalls.Add(1)
		return 100
	}, clock)
	disabled.OnSessionsChanged(10)
	disabled.OnIdle()
	if disabledCalls.Load() != 0 {
		t.Fatalf("expected disabled gcTuner to make 0 calls, got %d", disabledCalls.Load())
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
