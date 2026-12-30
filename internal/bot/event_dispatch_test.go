package bot

import (
	"context"
	"errors"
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

func TestDispatcherCloseAndWaitTimeoutReturnsContiguousCompletedSeq(t *testing.T) {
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

func TestDispatcherDeferredLastSeenAndDedupOnDBCancel(t *testing.T) {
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

func TestDispatcherEarlyDropAdvancesSeqAndRespectsRESTRecovery(t *testing.T) {
	t.Parallel()
	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: "remote"}}, nil, nil, nil)
	defer func() { _ = b.Shutdown(context.Background()) }()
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
	defer func() { _ = b.Shutdown(context.Background()) }()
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

// Verify trackedEventDispatcher tracks interactive handlers via goInteractive and drains them
// in CloseAndWait without stalling Gateway safeSeq progression.
func TestTrackedEventDispatcherDrainsInteractiveHandlersOnClose(t *testing.T) {
	t.Parallel()
	d := newTrackedEventDispatcher(nil, nil)
	started := make(chan struct{})
	release := make(chan struct{})
	var finished atomic.Bool

	d.goInteractive(func() {
		close(started)
		<-release
		finished.Store(true)
	})
	<-started

	// Record a gateway seq; safeSeq returned by CloseAndWait must equal 99 and wait for goInteractive.
	d.recordSeq(99)

	var (
		wg       sync.WaitGroup
		safeSeq  int
		closeErr error
	)
	wg.Go(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		safeSeq, closeErr = d.CloseAndWait(ctx)
	})

	time.Sleep(25 * time.Millisecond)
	if finished.Load() {
		t.Fatal("interactive handler should still be running before release")
	}
	close(release)
	wg.Wait()
	if closeErr != nil {
		t.Fatalf("CloseAndWait: %v", closeErr)
	}
	if safeSeq != 99 {
		t.Fatalf("expected SafeSequence=99 unaffected by interactive handler, got %d", safeSeq)
	}
	if !finished.Load() {
		t.Fatal("CloseAndWait returned before in-flight interactive handler finished")
	}

	// Ensure OnEvent accepts nil safely after close.
	d.OnEvent(nil)
}
