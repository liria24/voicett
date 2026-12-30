package speech

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave"
	"github.com/disgoorg/snowflake/v2"
	"github.com/gorilla/websocket"
)

func TestPipelineLeaveDuringReattachWindowSendsOpcode4(t *testing.T) {
	t.Parallel()
	// Leave racing in Attempt 1 -> Attempt 2 window (conn == nil, awaitingHandoff == false)
	// must still send Opcode 4 Leave so the bot is never stranded in VC.
	p := NewPipeline(callbackSynth{fn: func(_ context.Context, _ SynthesisRequest) ([]byte, bool, error) {
		return makeDummyOpusLE32(1), false, nil
	}}, nil)
	p.directAttachTimeout = 500 * time.Millisecond
	p.sameChannelOpenTimeout = 500 * time.Millisecond

	attempt1Started := make(chan struct{})
	attempt1Failed := make(chan struct{})
	var createCount atomic.Int32
	var connsMu sync.Mutex
	var allConns []*handoffFakeVoiceConn

	mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn {
		n := createCount.Add(1)
		var c *handoffFakeVoiceConn
		c = &handoffFakeVoiceConn{
			gw:   &handoffRecordingGateway{},
			udp:  &handoffRecordingUDP{},
			dave: &handoffRecordingDave{},
		}
		if n == 1 {
			c.onServerUpd = func(gateway.EventVoiceServerUpdate) {
				close(attempt1Started)
				go func() {
					// Fail Attempt 1 transiently (local close -> conn becomes nil while awaitingHandoff is already false).
					p.notifyHandoffProbe(c, errors.New("transient direct attach timeout"))
					close(attempt1Failed)
				}()
			}
		} else {
			// Slow Attempt 2 Open so Leave races right inside or right before Attempt 2.
			c.onOpen = func(ctx context.Context, _ snowflake.ID) error {
				<-ctx.Done()
				return ctx.Err()
			}
		}
		connsMu.Lock()
		allConns = append(allConns, c)
		connsMu.Unlock()
		return c
	}}
	p.SetVoiceManager(mgr, snowflake.ID(999))

	guildID := snowflake.ID(501)
	p.RestoreHandoffSessions([]HandoffSessionState{{
		GuildID:        guildID,
		VoiceChannelID: 601,
		TextChannelID:  701,
		VoiceSessionID: "vs-1",
		VoiceEndpoint:  "ep.example:443",
		VoiceToken:     "tok-1",
		VCMemberIDs:    []snowflake.ID{42},
	}})

	reattachDone := make(chan struct{})
	go func() {
		defer close(reattachDone)
		_, _ = p.ReattachHandoffVoice(context.Background(), guildID)
	}()

	<-attempt1Started
	<-attempt1Failed
	// Immediately leave while transitioning from Attempt 1 -> Attempt 2!
	p.Leave(context.Background(), guildID)
	<-reattachDone

	waitUntil(t, 2*time.Second, "Opcode 4 Leave sent across handoff race window", func() bool {
		connsMu.Lock()
		defer connsMu.Unlock()
		totalCloses := int32(0)
		for _, c := range allConns {
			totalCloses += c.closeCalls.Load()
		}
		return totalCloses >= 1
	})

	// Verify guildConnMu cleaned up once session ended and goroutines finished (PIPE-23).
	waitUntil(t, 2*time.Second, "guildConnMu entry cleaned up", func() bool {
		p.mu.RLock()
		_, exists := p.guildConnMu[guildID]
		p.mu.RUnlock()
		return !exists
	})
}

func TestPipelineWrappedCloseNilErrNotifiesFailure(t *testing.T) {
	t.Parallel()
	p := NewPipeline(callbackSynth{fn: func(_ context.Context, _ SynthesisRequest) ([]byte, bool, error) {
		return makeDummyOpusLE32(1), false, nil
	}}, nil)

	var capturedClose voice.CloseHandlerFunc
	baseGW := func(_ godave.Session, _ voice.EventHandlerFunc, closeHandlerFunc voice.CloseHandlerFunc, _ ...voice.GatewayConfigOpt) voice.Gateway {
		capturedClose = closeHandlerFunc
		return &handoffRecordingGateway{}
	}

	connFactory := newRecoveringConnCreateFuncWithGateway(p, baseGW)
	conn := connFactory(1, 2, func(context.Context, snowflake.ID, *snowflake.ID, bool, bool) error { return nil }, func() {})
	probeCh := p.registerHandoffProbe(conn)
	defer p.unregisterHandoffProbe(conn)

	if capturedClose == nil {
		t.Fatal("expected wrappedClose handler registered")
	}
	// Simulate nil-err close before OpcodeSessionDescription.
	capturedClose(nil, nil)

	select {
	case err := <-probeCh:
		if err == nil {
			t.Fatal("expected non-nil probe error when voice gateway closes with err == nil")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for probe notification")
	}
}

func TestPipelineDrainingPreventsAsyncOpcode4AndClearsVoiceToken(t *testing.T) {
	t.Parallel()
	p := NewPipeline(callbackSynth{fn: func(_ context.Context, _ SynthesisRequest) ([]byte, bool, error) {
		return makeDummyOpusLE32(1), false, nil
	}}, nil)
	p.recoverBackoffs = []time.Duration{80 * time.Millisecond}
	p.disconnectAckWait = 10 * time.Millisecond

	oldConn := &handoffFakeVoiceConn{
		gw:   &handoffRecordingGateway{},
		udp:  &handoffRecordingUDP{},
		dave: &handoffRecordingDave{},
	}
	var openCount atomic.Int32
	mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn {
		if openCount.Add(1) == 1 {
			return oldConn
		}
		return &handoffFakeVoiceConn{
			onOpen: func(context.Context, snowflake.ID) error {
				t.Errorf("unexpected Opcode 4 Join during drain")
				return nil
			},
		}
	}}
	p.SetVoiceManager(mgr, snowflake.ID(999))

	guildID := snowflake.ID(503)
	ready := make(chan error, 1)
	if err := p.Join(context.Background(), guildID, 603, 703, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err }); err != nil {
		t.Fatal(err)
	}
	<-ready

	p.mu.Lock()
	p.sessions[guildID].voiceToken = "stale-tok"
	p.mu.Unlock()

	// Trigger recovery on 4006 -> sends Opcode 4 Leave on oldConn, then waits 80ms backoff.
	if !p.RecoverVoiceConn(guildID, oldConn, &websocket.CloseError{Code: 4006, Text: "invalid"}) {
		t.Fatal("expected RecoverVoiceConn to claim recovery")
	}
	waitUntil(t, time.Second, "oldConn closed with Opcode 4 Leave", func() bool {
		return oldConn.closeCalls.Load() == 1
	})

	// Enter drain while recovery is in its backoff sleep!
	p.BeginDrain()
	time.Sleep(120 * time.Millisecond)

	// No second conn.Open must have occurred, and voiceToken must have been cleared after Opcode 4 Leave.
	if openCount.Load() != 1 {
		t.Fatalf("expected no recovery conn created after BeginDrain, got %d", openCount.Load())
	}
	snaps := p.SnapshotForHandoff()
	if len(snaps) != 1 || snaps[0].VoiceToken != "" {
		t.Fatalf("expected VoiceToken cleared after Opcode 4 Leave + drain, got %+v", snaps)
	}
	p.ShutdownForHandoff(context.Background())
}

func TestPipelineCallerCancelBeforeRetryCleansUpOrphanedSession(t *testing.T) {
	t.Parallel()
	p := NewPipeline(callbackSynth{fn: func(_ context.Context, _ SynthesisRequest) ([]byte, bool, error) {
		return makeDummyOpusLE32(1), false, nil
	}}, nil)
	p.directAttachTimeout = 500 * time.Millisecond
	p.sameChannelOpenTimeout = 500 * time.Millisecond
	p.switchAckWait = 40 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var createCount atomic.Int32
	mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn {
		var c *handoffFakeVoiceConn
		c = &handoffFakeVoiceConn{
			gw:   &handoffRecordingGateway{},
			udp:  &handoffRecordingUDP{},
			dave: &handoffRecordingDave{},
		}
		if createCount.Add(1) == 1 {
			c.onServerUpd = func(gateway.EventVoiceServerUpdate) {
				go func(conn *handoffFakeVoiceConn) {
					// Send 4006 first so Attempt 1 enters closeConnAndWaitDisconnectAck (skipSameChannel=true),
					// then cancel caller ctx deterministically before Attempt 3 checks ctx.Err() != nil.
					p.notifyHandoffProbe(conn, &websocket.CloseError{Code: 4006, Text: "invalid"})
					for conn.closeCalls.Load() == 0 {
						time.Sleep(time.Millisecond)
					}
					cancel()
				}(c)
			}
		}
		return c
	}}
	p.SetVoiceManager(mgr, snowflake.ID(999))

	guildID := snowflake.ID(504)
	p.RestoreHandoffSessions([]HandoffSessionState{{
		GuildID:        guildID,
		VoiceChannelID: 604,
		TextChannelID:  704,
		VoiceSessionID: "vs-4",
		VoiceEndpoint:  "ep.example:443",
		VoiceToken:     "tok-4",
		VCMemberIDs:    []snowflake.ID{42},
	}})

	seamless, err := p.ReattachHandoffVoice(ctx, guildID)
	if seamless || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected (false, context.Canceled), got (%v, %v)", seamless, err)
	}
	if _, _, ok := p.MonitoredChannels(guildID); ok {
		t.Fatal("expected orphaned session cleaned up when caller ctx cancelled before Attempt 3")
	}
}

func TestPipelineParallelShutdown(t *testing.T) {
	t.Parallel()
	p := NewPipeline(callbackSynth{fn: func(_ context.Context, _ SynthesisRequest) ([]byte, bool, error) {
		return makeDummyOpusLE32(1), false, nil
	}}, nil)

	const numGuilds = 4
	allClosing := make(chan struct{}, numGuilds)
	release := make(chan struct{})
	var inClose atomic.Int32
	var maxConcurrent atomic.Int32
	mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn {
		return &slowCloseConn{
			onClose: func() {
				cur := inClose.Add(1)
				for {
					prev := maxConcurrent.Load()
					if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
						break
					}
				}
				allClosing <- struct{}{}
				<-release
				inClose.Add(-1)
			},
		}
	}}
	p.SetVoiceManager(mgr, snowflake.ID(999))

	for i := 1; i <= numGuilds; i++ {
		ready := make(chan error, 1)
		_ = p.Join(context.Background(), snowflake.ID(800+i), snowflake.ID(900+i), snowflake.ID(1000+i), map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err })
		<-ready
	}

	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		p.Shutdown(context.Background())
	}()

	// All 4 guild connections must enter Close concurrently before any single Close returns.
	for i := range numGuilds {
		select {
		case <-allClosing:
		case <-time.After(2 * time.Second):
			close(release)
			t.Fatalf("Shutdown did not invoke Close concurrently (%d/%d arrived)", i, numGuilds)
		}
	}
	close(release)
	select {
	case <-shutdownDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Shutdown did not finish after releasing barrier")
	}
	if maxConcurrent.Load() != numGuilds {
		t.Fatalf("expected all %d closes concurrent during Shutdown, maxConcurrent=%d", numGuilds, maxConcurrent.Load())
	}
}

type slowCloseConn struct {
	handoffFakeVoiceConn
	onClose func()
}

func (c *slowCloseConn) Close(_ context.Context) {
	if c.onClose != nil {
		c.onClose()
	}
}

func TestPipelineAwaitingHandoffMoveClearsOldVCMembers(t *testing.T) {
	t.Parallel()
	p := NewPipeline(callbackSynth{fn: func(_ context.Context, _ SynthesisRequest) ([]byte, bool, error) {
		return makeDummyOpusLE32(1), false, nil
	}}, nil)
	p.SetVoiceManager(&handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn { return &handoffFakeVoiceConn{} }}, snowflake.ID(999))

	p.RestoreHandoffSessions([]HandoffSessionState{{
		GuildID:        155,
		VoiceChannelID: 255,
		TextChannelID:  355,
		VCMemberIDs:    []snowflake.ID{42, 43},
	}})

	newVC := snowflake.ID(256)
	p.HandleVoiceStateUpdate(discord.VoiceState{GuildID: 155, UserID: 999, ChannelID: &newVC}, true)

	p.mu.RLock()
	_, oldStillPresent := p.sessions[155].vcMembers[255]
	p.mu.RUnlock()
	if oldStillPresent {
		t.Fatal("expected stale vcMembers[oldVC] deleted on forced move while awaitingHandoff")
	}
	p.ShutdownForHandoff(context.Background())
}

func TestPipelineRejoinCancelsStaleOpenAndForcedMoveEmptyUnload(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	blob := makeDummyOpusLE32(2)
	p := NewPipeline(&blockingSynth{blob: blob}, nil)
	p.silenceFn = func() time.Duration { return 0 }

	var unloadCount atomic.Int32
	p.SetOnAllSessionsClosed(func(_ context.Context) {
		unloadCount.Add(1)
	})

	gate1 := make(chan struct{})
	conn1 := &fakeVoiceConn{openCh: make(chan snowflake.ID, 4), closeCh: make(chan struct{}, 4), openGate: gate1}
	conn2 := &fakeVoiceConn{openCh: make(chan snowflake.ID, 4), closeCh: make(chan struct{}, 4)}
	var connSeq atomic.Int32
	mgr := &fakeVoiceMgr{factory: func(_ snowflake.ID) voice.Conn {
		if connSeq.Add(1) == 1 {
			return conn1
		}
		return conn2
	}}
	botID := snowflake.ID(900)
	p.SetVoiceManager(mgr, botID)

	guildID := snowflake.ID(1)
	vc1 := snowflake.ID(10)
	vc2 := snowflake.ID(20)
	vcEmpty := snowflake.ID(40)
	vcStage := snowflake.ID(30)
	tc1 := snowflake.ID(100)

	ins := &fakeInspector{
		stageChannels: map[snowflake.ID]bool{vcStage: true},
		memberCounts:  map[snowflake.ID]int{vc1: 1, vc2: 2, vcEmpty: 0, vcStage: 1},
	}
	p.SetInspector(ins)

	// PR7-H4: Start Join to vc1 that blocks in conn1.Open; immediately replace with Join to vc2.
	ready1 := make(chan error, 1)
	if err := p.Join(ctx, guildID, vc1, tc1, nil, func(err error) { ready1 <- err }); err != nil {
		t.Fatalf("Join 1: %v", err)
	}
	<-conn1.openCh

	ready2 := make(chan error, 1)
	if err := p.Join(ctx, guildID, vc2, tc1, nil, func(err error) { ready2 <- err }); err != nil {
		t.Fatalf("Join 2: %v", err)
	}
	// Stale conn1.Open MUST cancel immediately and MUST NOT tear down new vc2 session or trigger unload.
	if err1 := <-ready1; !errors.Is(err1, context.Canceled) {
		t.Fatalf("PR7-H4: expected stale open cancelled, got %v", err1)
	}
	<-conn2.openCh
	if err2 := <-ready2; err2 != nil {
		t.Fatalf("Join 2 failed: %v", err2)
	}
	if gotVC, _, ok := p.MonitoredChannels(guildID); !ok || gotVC != vc2 || unloadCount.Load() != 0 {
		t.Fatalf("PR7-H4: stale open damaged active session: vc=%s ok=%v unloads=%d", gotVC, ok, unloadCount.Load())
	}

	// M-3: Forced move to empty VC auto-leaves immediately AND fires onAllSessionsClosed!
	p.HandleVoiceStateUpdate(discord.VoiceState{GuildID: guildID, UserID: botID, ChannelID: &vcEmpty}, true)
	<-conn2.closeCh
	waitForAtomic(t, &unloadCount, 1)
	if _, _, ok := p.MonitoredChannels(guildID); ok {
		t.Fatal("M-3: expected auto-leave when moved to empty VC")
	}

	// Forced move to Stage channel + Skip cancellation.
	conn3 := &fakeVoiceConn{openCh: make(chan snowflake.ID, 4), closeCh: make(chan struct{}, 4)}
	mgr.mu.Lock()
	mgr.factory = func(_ snowflake.ID) voice.Conn { return conn3 }
	mgr.mu.Unlock()
	r3 := make(chan error, 1)
	_ = p.Join(ctx, guildID, vc1, tc1, nil, func(err error) { r3 <- err })
	<-conn3.openCh
	<-r3
	p.HandleVoiceStateUpdate(discord.VoiceState{GuildID: guildID, UserID: botID, ChannelID: &vcStage}, true)
	<-conn3.closeCh
	waitForAtomic(t, &unloadCount, 2)

	// Skip cancels in-flight synthesis immediately.
	bs := &blockingSynth{started: make(chan struct{}, 1), cancelled: make(chan struct{})}
	pSkip := NewPipeline(bs, nil)
	connSkip := &fakeVoiceConn{openCh: make(chan snowflake.ID, 4), closeCh: make(chan struct{}, 4)}
	pSkip.SetVoiceManager(&fakeVoiceMgr{conn: connSkip}, botID)
	rSkip := make(chan error, 1)
	_ = pSkip.Join(ctx, guildID, vc1, tc1, map[snowflake.ID]struct{}{500: {}}, func(err error) { rSkip <- err })
	<-connSkip.openCh
	<-rSkip
	if _, err := pSkip.EnqueueTextWithMessageID(guildID, tc1, 0, "テスト", SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal"}, nil, 90, true); err != nil {
		t.Fatalf("EnqueueText: %v", err)
	}
	<-bs.started
	pSkip.Skip(guildID)
	select {
	case <-bs.cancelled:
	case <-time.After(time.Second):
		t.Fatal("expected /skip to cancel in-flight synthesis")
	}
	pSkip.Shutdown(context.Background())
}

func TestPipelineShutdownSkipsCallbacksAndJoinIfNotConnected(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := NewPipeline(&blockingSynth{blob: makeDummyOpusLE32(1)}, nil)
	p.silenceFn = func() time.Duration { return 0 }

	var closedCalls, leftCalls atomic.Int32
	p.SetOnAllSessionsClosed(func(_ context.Context) { closedCalls.Add(1) })
	p.SetOnSessionLeft(func(_ snowflake.ID) { leftCalls.Add(1) })

	conn := &fakeVoiceConn{openCh: make(chan snowflake.ID, 4), closeCh: make(chan struct{}, 4)}
	p.SetVoiceManager(&fakeVoiceMgr{conn: conn}, snowflake.ID(900))

	ready := make(chan error, 1)
	joined, err := p.JoinIfNotConnected(ctx, 1, 10, 100, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err })
	if err != nil || !joined {
		t.Fatalf("first JoinIfNotConnected failed: joined=%v err=%v", joined, err)
	}
	<-conn.openCh
	<-ready

	// Second JoinIfNotConnected on the same guild must NOT overwrite the existing session.
	joined2, err := p.JoinIfNotConnected(ctx, 1, 20, 200, nil, nil)
	if err != nil || joined2 {
		t.Fatalf("expected duplicate JoinIfNotConnected skipped, got joined=%v err=%v", joined2, err)
	}
	if vc, tc, ok := p.MonitoredChannels(1); !ok || vc != 10 || tc != 100 {
		t.Fatalf("existing session was modified: vc=%d tc=%d ok=%v", vc, tc, ok)
	}

	snaps := p.ActiveSessions()
	if len(snaps) != 1 || snaps[0].GuildID != 1 || snaps[0].VoiceChannelID != 10 || snaps[0].TextChannelID != 100 {
		t.Fatalf("unexpected ActiveSessions snapshot: %+v", snaps)
	}

	p.Shutdown(ctx)
	<-conn.closeCh
	if closedCalls.Load() != 0 || leftCalls.Load() != 0 {
		t.Fatalf("Shutdown must NOT fire onAllSessionsClosed (%d) or onSessionLeft (%d)", closedCalls.Load(), leftCalls.Load())
	}
}

func TestPipelineDisconnectClosesWorkerUDPAndGatewayBeforeConnClose(t *testing.T) {
	t.Parallel()
	var (
		mu       sync.Mutex
		events   []string
		closeRem time.Duration
		hadDL    bool
	)
	record := func(ev string) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}

	synth := &orderRecordingSynth{
		started: make(chan struct{}, 1),
		record:  record,
	}
	p := NewPipeline(synth, nil)
	p.silenceFn = func() time.Duration { return 0 }

	conn := &fakeVoiceConn{
		openCh:  make(chan snowflake.ID, 1),
		closeCh: make(chan struct{}, 1),
		udp:     &spyVoiceUDP{record: record},
		gateway: &spyVoiceGateway{record: record},
		onClose: func(ctx context.Context) {
			if dl, ok := ctx.Deadline(); ok {
				mu.Lock()
				hadDL = true
				closeRem = time.Until(dl)
				mu.Unlock()
			}
			record("conn.Close")
		},
	}
	p.SetVoiceManager(&fakeVoiceMgr{conn: conn}, snowflake.ID(900))

	ctx := context.Background()
	ready := make(chan error, 1)
	if err := p.Join(ctx, 1, 10, 100, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err }); err != nil {
		t.Fatalf("Join: %v", err)
	}
	<-conn.openCh
	if err := <-ready; err != nil {
		t.Fatalf("Join ready: %v", err)
	}

	if _, err := p.EnqueueTextWithMessageID(1, 100, 0, "切断テスト", SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal"}, nil, 90, true); err != nil {
		t.Fatalf("EnqueueText: %v", err)
	}
	select {
	case <-synth.started:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for synthesis start")
	}

	if !p.Leave(ctx, 1) {
		t.Fatal("Leave returned false")
	}
	select {
	case <-conn.closeCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for conn.Close")
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{"synthCanceled", "udp.Close", "gateway.Close", "conn.Close"}
	if strings.Join(events, ",") != strings.Join(want, ",") {
		t.Fatalf("unexpected teardown order: got %v, want %v", events, want)
	}
	if !hadDL || closeRem <= 0 || closeRem > voiceCloseTimeout {
		t.Fatalf("expected conn.Close context deadline within (0, %s], hadDL=%v rem=%s", voiceCloseTimeout, hadDL, closeRem)
	}
}

func TestPipelineRapidForcedMoveKeepsLatestConnAndHandlesNilMgr(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	guildID := snowflake.ID(700)
	botID := snowflake.ID(999)
	vc1 := snowflake.ID(101)
	vc2 := snowflake.ID(102)
	vc3 := snowflake.ID(103)

	var mu sync.Mutex
	var conns []*fakeVoiceConn
	var closeCounts []int
	mgr := &fakeVoiceMgr{
		factory: func(_ snowflake.ID) voice.Conn {
			mu.Lock()
			idx := len(conns)
			closeCounts = append(closeCounts, 0)
			c := &fakeVoiceConn{
				openCh:  make(chan snowflake.ID, 4),
				closeCh: make(chan struct{}, 4),
				onClose: func(_ context.Context) {
					mu.Lock()
					closeCounts[idx]++
					mu.Unlock()
				},
			}
			conns = append(conns, c)
			mu.Unlock()
			return c
		},
	}

	p := NewPipeline(&blockingSynth{}, nil)
	p.SetVoiceManager(mgr, botID)
	defer p.Shutdown(ctx)

	ready := make(chan error, 1)
	if err := p.Join(ctx, guildID, vc1, snowflake.ID(500), map[snowflake.ID]struct{}{snowflake.ID(1): {}}, func(err error) { ready <- err }); err != nil {
		t.Fatalf("Join: %v", err)
	}
	if err := <-ready; err != nil {
		t.Fatalf("Join open: %v", err)
	}
	<-conns[0].openCh

	// Trigger rapid back-to-back forced moves VC1 -> VC2 -> VC3.
	p.HandleVoiceStateUpdate(discord.VoiceState{GuildID: guildID, UserID: botID, ChannelID: &vc2}, true)
	p.HandleVoiceStateUpdate(discord.VoiceState{GuildID: guildID, UserID: botID, ChannelID: &vc3}, true)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(conns)
		var last *fakeVoiceConn
		if n > 0 {
			last = conns[n-1]
		}
		mu.Unlock()
		if last != nil && last.providerSeq.Load() > 0 {
			p.mu.Lock()
			sess := p.sessions[guildID]
			moving := sess != nil && sess.isTransitioning()
			curVC := snowflake.ID(0)
			if sess != nil {
				curVC = sess.voiceChannelID
			}
			p.mu.Unlock()
			if !moving && curVC == vc3 {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}

	mu.Lock()
	total := len(conns)
	if total < 2 {
		mu.Unlock()
		t.Fatalf("expected >= 2 conns created during move sequence, got %d", total)
	}
	// Every earlier conn must be closed exactly once; the latest conn must stay open.
	for i := 0; i < total-1; i++ {
		if closeCounts[i] != 1 {
			mu.Unlock()
			t.Fatalf("expected conn[%d] closed exactly once, got %d", i, closeCounts[i])
		}
	}
	if closeCounts[total-1] != 0 {
		mu.Unlock()
		t.Fatalf("expected latest conn[%d] open, got closeCount=%d", total-1, closeCounts[total-1])
	}
	mu.Unlock()

	// Nil voice manager during forced move must NOT stick sess in a transitioning phase.
	p.SetVoiceManager(nil, botID)
	vc4 := snowflake.ID(104)
	p.HandleVoiceStateUpdate(discord.VoiceState{GuildID: guildID, UserID: botID, ChannelID: &vc4}, true)
	p.mu.Lock()
	if sess := p.sessions[guildID]; sess != nil && sess.isTransitioning() {
		p.mu.Unlock()
		t.Fatal("expected sess.phase to remain ready when VoiceManager is nil")
	}
	p.mu.Unlock()
}

func TestPipelineJoinLeaveRaceClosesConnOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	guildID := snowflake.ID(701)
	vcID := snowflake.ID(201)

	openStarted := make(chan struct{})
	releaseOpen := make(chan struct{})
	var closeCount atomic.Int32
	conn := &fakeVoiceConn{
		openCh:   make(chan snowflake.ID, 1),
		closeCh:  make(chan struct{}, 2),
		openGate: releaseOpen,
		onClose: func(_ context.Context) {
			closeCount.Add(1)
		},
	}
	mgr := &fakeVoiceMgr{
		factory: func(_ snowflake.ID) voice.Conn {
			return conn
		},
	}

	p := NewPipeline(&blockingSynth{}, nil)
	p.SetVoiceManager(mgr, snowflake.ID(999))
	defer p.Shutdown(ctx)

	ready := make(chan error, 1)
	go func() {
		<-conn.openCh
		close(openStarted)
	}()
	if err := p.Join(ctx, guildID, vcID, snowflake.ID(301), map[snowflake.ID]struct{}{snowflake.ID(1): {}}, func(err error) { ready <- err }); err != nil {
		t.Fatalf("Join: %v", err)
	}
	<-openStarted

	// Leave while conn.Open is still blocked.
	if !p.Leave(ctx, guildID) {
		t.Fatal("expected Leave to return true")
	}
	close(releaseOpen)

	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for join ready callback")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && closeCount.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(30 * time.Millisecond)
	if got := closeCount.Load(); got != 1 {
		t.Fatalf("expected raced voice.Conn closed exactly once, got %d", got)
	}
}

func TestPipelineVoiceServerUpdateMigrationAndAllClosedTOCTOU(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	guildID := snowflake.ID(920)
	botID := snowflake.ID(999)
	vcID := snowflake.ID(101)

	p := NewPipeline(&immediateSynth{blob: makeDummyOpusLE32(1)}, nil)
	p.disconnectAckWait = 20 * time.Millisecond
	p.switchAckWait = 20 * time.Millisecond
	p.recoverBackoffs = []time.Duration{0}

	var (
		mu    sync.Mutex
		conns []*fakeVoiceConn
	)
	mgr := &fakeVoiceMgr{factory: func(_ snowflake.ID) voice.Conn {
		c := &fakeVoiceConn{openCh: make(chan snowflake.ID, 2), closeCh: make(chan struct{}, 2)}
		mu.Lock()
		conns = append(conns, c)
		mu.Unlock()
		return c
	}}
	p.SetVoiceManager(mgr, botID)
	defer p.Shutdown(ctx)

	var allClosedCalls atomic.Int32
	p.SetOnAllSessionsClosed(func(context.Context) { allClosedCalls.Add(1) })

	ready := make(chan error, 1)
	if err := p.Join(ctx, guildID, vcID, 500, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err }); err != nil {
		t.Fatalf("Join: %v", err)
	}
	<-ready
	<-conns[0].openCh

	// Initial voice server info is stored without triggering recovery.
	ep1 := "sg1.discord.media:443"
	ep2 := "sg2.discord.media:443"
	p.HandleVoiceServerUpdate(guildID, &ep1, "tok1")
	// Mid-call migration triggers clean recovery (conn2 created and opened on same VC).
	p.HandleVoiceServerUpdate(guildID, &ep2, "tok2")

	waitUntil(t, 2*time.Second, "conn2 opened after voice server migration", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(conns) >= 2 && conns[1].providerSeq.Load() > 0
	})

	// Leave guild 920 and immediately join guild 921; stale onAllSessionsClosed must NOT fire!
	p.Leave(ctx, guildID)
	ready2 := make(chan error, 1)
	if err := p.Join(ctx, snowflake.ID(921), vcID, 500, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready2 <- err }); err != nil {
		t.Fatalf("second Join: %v", err)
	}
	<-ready2
	time.Sleep(60 * time.Millisecond)
	if allClosedCalls.Load() != 0 {
		t.Fatalf("expected stale onAllSessionsClosed suppressed after concurrent Join, got %d", allClosedCalls.Load())
	}

	// Same-VC Join reopens when existing session's stream was closed.
	p.mu.Lock()
	sess921 := p.sessions[snowflake.ID(921)]
	p.mu.Unlock()
	sess921.getStream().Close()
	beforeConns := func() int { mu.Lock(); defer mu.Unlock(); return len(conns) }()
	ready3 := make(chan error, 1)
	if err := p.Join(ctx, snowflake.ID(921), vcID, 500, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready3 <- err }); err != nil {
		t.Fatalf("reopen Join: %v", err)
	}
	<-ready3
	if after := func() int { mu.Lock(); defer mu.Unlock(); return len(conns) }(); after <= beforeConns {
		t.Fatalf("expected same-VC Join with closed stream to open a fresh conn (%d -> %d)", beforeConns, after)
	}
}
