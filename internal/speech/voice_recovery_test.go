package speech

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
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

func TestShouldRecoverVoiceGatewayClose(t *testing.T) {
	t.Parallel()
	recoverable := []struct {
		name string
		err  error
	}{
		{"4006 direct", &websocket.CloseError{Code: 4006, Text: "Session is no longer valid."}},
		{"4006 wrapped", fmt.Errorf("failed to open voice gateway connection: %w", &websocket.CloseError{Code: 4006, Text: "Session is no longer valid."})},
		{"4009", &websocket.CloseError{Code: 4009, Text: "Session timeout"}},
		{"4011", &websocket.CloseError{Code: 4011, Text: "Server not found"}},
		{"4015", &websocket.CloseError{Code: 4015, Text: "Voice server crashed"}},
		{"1006", &websocket.CloseError{Code: 1006, Text: "abnormal closure"}},
		{"EOF", io.EOF},
		{"generic timeout", errors.New("dial timeout")},
	}
	for _, tc := range recoverable {
		if !ShouldRecoverVoiceGatewayClose(tc.err) {
			t.Fatalf("expected recoverable for %s (%v)", tc.name, tc.err)
		}
	}

	nonRecoverable := []struct {
		name string
		err  error
	}{
		{"nil", nil},
		{"context.Canceled", context.Canceled},
		{"net.ErrClosed", net.ErrClosed},
		{"ErrGatewayPayload", discord.ErrGatewayPayload},
		{"4014 direct", &websocket.CloseError{Code: 4014, Text: "Disconnected"}},
		{"4014 wrapped", fmt.Errorf("wrapped: %w", &websocket.CloseError{Code: 4014, Text: "Disconnected"})},
		{"4022", &websocket.CloseError{Code: 4022, Text: "Call terminated"}},
		{"4004", &websocket.CloseError{Code: 4004, Text: "Auth failed"}},
		{"4016", &websocket.CloseError{Code: 4016, Text: "Unknown encryption mode"}},
		{"4017", &websocket.CloseError{Code: 4017, Text: "DAVE required"}},
		{"4021", &websocket.CloseError{Code: 4021, Text: "Rate limited"}},
		{"ErrGatewayAlreadyConnected", discord.ErrGatewayAlreadyConnected},
	}
	for _, tc := range nonRecoverable {
		if ShouldRecoverVoiceGatewayClose(tc.err) {
			t.Fatalf("expected non-recoverable for %s (%v)", tc.name, tc.err)
		}
	}
}

func TestPipelineRecoverVoiceConnFreshSessionAndPlayback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	guildID := snowflake.ID(810)
	botID := snowflake.ID(999)
	vcID := snowflake.ID(101)
	tcID := snowflake.ID(501)

	synth := &immediateSynth{
		called: make(chan string, 2),
		blob:   makeDummyOpusLE32(1),
	}
	p := NewPipeline(synth, nil)
	p.silenceFn = func() time.Duration { return 0 }
	p.disconnectAckWait = 250 * time.Millisecond
	p.recoverBackoffs = []time.Duration{0, 10 * time.Millisecond, 10 * time.Millisecond}

	var leftCalls, allClosedCalls atomic.Int32
	p.SetOnSessionLeft(func(snowflake.ID) { leftCalls.Add(1) })
	p.SetOnAllSessionsClosed(func(context.Context) { allClosedCalls.Add(1) })

	var (
		mu       sync.Mutex
		events   []string
		connIdx  int
		conns    []*fakeVoiceConn
		conn1Cls = make(chan struct{}, 1)
	)
	record := func(ev string) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}
	mgr := &fakeVoiceMgr{
		factory: func(_ snowflake.ID) voice.Conn {
			mu.Lock()
			connIdx++
			idx := connIdx
			c := &fakeVoiceConn{
				openCh:  make(chan snowflake.ID, 4),
				closeCh: make(chan struct{}, 4),
				onClose: func(_ context.Context) {
					record(fmt.Sprintf("conn%d.Close", idx))
					if idx == 1 {
						select {
						case conn1Cls <- struct{}{}:
						default:
						}
					}
				},
			}
			conns = append(conns, c)
			events = append(events, fmt.Sprintf("conn%d.Create", idx))
			mu.Unlock()
			return c
		},
	}
	p.SetVoiceManager(mgr, botID)
	defer p.Shutdown(ctx)

	ready := make(chan error, 1)
	if err := p.Join(ctx, guildID, vcID, tcID, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err }); err != nil {
		t.Fatalf("Join: %v", err)
	}
	if err := <-ready; err != nil {
		t.Fatalf("Join ready: %v", err)
	}
	conn1 := conns[0]
	<-conn1.openCh

	cause := fmt.Errorf("failed to open voice gateway connection: %w", &websocket.CloseError{Code: 4006, Text: "Session is no longer valid."})
	if !p.RecoverVoiceConn(guildID, conn1, cause) {
		t.Fatal("expected RecoverVoiceConn to handle 4006")
	}

	select {
	case <-conn1Cls:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for conn1.Close")
	}

	// Ensure conn2 waits for disconnect ACK before being created.
	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	createdBeforeAck := len(conns)
	mu.Unlock()
	if createdBeforeAck != 1 {
		t.Fatalf("expected conn2 to wait for disconnect ACK, got %d conns", createdBeforeAck)
	}

	// Echo VOICE_STATE_UPDATE(channel_id=nil) to unblock fresh join without tearing down session.
	p.HandleVoiceStateUpdate(discord.VoiceState{GuildID: guildID, UserID: botID, ChannelID: nil}, true)

	deadline := time.Now().Add(2 * time.Second)
	var conn2 *fakeVoiceConn
	for time.Now().Before(deadline) {
		mu.Lock()
		if len(conns) >= 2 {
			conn2 = conns[1]
		}
		mu.Unlock()
		if conn2 != nil && conn2.providerSeq.Load() > 0 {
			p.mu.Lock()
			sess := p.sessions[guildID]
			moving := sess != nil && sess.isTransitioning()
			p.mu.Unlock()
			if !moving {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if conn2 == nil {
		t.Fatal("expected conn2 created after disconnect ACK")
	}
	select {
	case gotVC := <-conn2.openCh:
		if gotVC != vcID {
			t.Fatalf("expected conn2 opened on VC %d, got %d", vcID, gotVC)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for conn2.Open")
	}
	if conn2.providerSeq.Load() == 0 {
		t.Fatal("expected SetOpusFrameProvider called on conn2")
	}
	if leftCalls.Load() != 0 || allClosedCalls.Load() != 0 {
		t.Fatalf("expected no leave/empty callbacks during recovery, got left=%d allClosed=%d", leftCalls.Load(), allClosedCalls.Load())
	}

	mu.Lock()
	seq := strings.Join(events, ",")
	mu.Unlock()
	want := "conn1.Create,conn1.Close,conn2.Create"
	if seq != want {
		t.Fatalf("unexpected recovery order: got %q, want %q", seq, want)
	}

	// Verify subsequent TTS playback works cleanly on recovered session.
	if _, err := p.EnqueueTextWithMessageID(guildID, tcID, 0, "復旧テスト", SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal"}, nil, 90, true); err != nil {
		t.Fatalf("EnqueueText after recovery: %v", err)
	}
	select {
	case got := <-synth.called:
		if got != "復旧テスト" {
			t.Fatalf("unexpected synthesized text: %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for synthesis on recovered session")
	}
}

func TestPipelineRecoverVoiceConnRetriesAndExhaustion(t *testing.T) {
	t.Parallel()
	t.Run("recovers after transient failure", func(t *testing.T) {
		ctx := context.Background()
		guildID := snowflake.ID(811)
		botID := snowflake.ID(999)
		vcID := snowflake.ID(101)

		p := NewPipeline(&immediateSynth{blob: makeDummyOpusLE32(1)}, nil)
		p.disconnectAckWait = 30 * time.Millisecond
		p.recoverBackoffs = []time.Duration{0, 10 * time.Millisecond, 10 * time.Millisecond}

		var leftCalls, allClosedCalls atomic.Int32
		p.SetOnSessionLeft(func(snowflake.ID) { leftCalls.Add(1) })
		p.SetOnAllSessionsClosed(func(context.Context) { allClosedCalls.Add(1) })

		var (
			mu          sync.Mutex
			conns       []*fakeVoiceConn
			closeCounts = map[int]int{}
		)
		mgr := &fakeVoiceMgr{
			factory: func(_ snowflake.ID) voice.Conn {
				mu.Lock()
				idx := len(conns) + 1
				var openErr error
				if idx == 2 {
					openErr = errors.New("transient failure")
				}
				c := &fakeVoiceConn{
					openCh:  make(chan snowflake.ID, 2),
					closeCh: make(chan struct{}, 2),
					openErr: openErr,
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
		p.SetVoiceManager(mgr, botID)
		defer p.Shutdown(ctx)

		ready := make(chan error, 1)
		if err := p.Join(ctx, guildID, vcID, 500, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err }); err != nil {
			t.Fatalf("Join: %v", err)
		}
		<-ready
		<-conns[0].openCh

		if !p.RecoverVoiceConn(guildID, conns[0], &websocket.CloseError{Code: 4006}) {
			t.Fatal("expected RecoverVoiceConn true")
		}

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			n := len(conns)
			var c3 *fakeVoiceConn
			if n >= 3 {
				c3 = conns[2]
			}
			mu.Unlock()
			if c3 != nil && c3.providerSeq.Load() > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(conns) != 3 {
			t.Fatalf("expected 3 conns (initial + failed retry + success), got %d", len(conns))
		}
		if closeCounts[1] != 1 || closeCounts[2] != 1 || closeCounts[3] != 0 {
			t.Fatalf("unexpected closeCounts: %+v", closeCounts)
		}
		if leftCalls.Load() != 0 || allClosedCalls.Load() != 0 {
			t.Fatalf("expected session preserved, got left=%d allClosed=%d", leftCalls.Load(), allClosedCalls.Load())
		}
	})

	t.Run("tears down when retries exhausted", func(t *testing.T) {
		ctx := context.Background()
		guildID := snowflake.ID(812)
		botID := snowflake.ID(999)
		vcID := snowflake.ID(101)

		p := NewPipeline(&immediateSynth{blob: makeDummyOpusLE32(1)}, nil)
		p.disconnectAckWait = 20 * time.Millisecond
		p.recoverBackoffs = []time.Duration{0, 10 * time.Millisecond}

		leftCh := make(chan snowflake.ID, 2)
		allClosedCh := make(chan struct{}, 2)
		p.SetOnSessionLeft(func(gid snowflake.ID) { leftCh <- gid })
		p.SetOnAllSessionsClosed(func(context.Context) { allClosedCh <- struct{}{} })

		var (
			mu    sync.Mutex
			conns []*fakeVoiceConn
		)
		mgr := &fakeVoiceMgr{
			factory: func(_ snowflake.ID) voice.Conn {
				mu.Lock()
				var openErr error
				if len(conns) >= 1 {
					openErr = errors.New("persistent failure")
				}
				c := &fakeVoiceConn{
					openCh:  make(chan snowflake.ID, 2),
					closeCh: make(chan struct{}, 2),
					openErr: openErr,
				}
				conns = append(conns, c)
				mu.Unlock()
				return c
			},
		}
		p.SetVoiceManager(mgr, botID)
		defer p.Shutdown(ctx)

		ready := make(chan error, 1)
		if err := p.Join(ctx, guildID, vcID, 500, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err }); err != nil {
			t.Fatalf("Join: %v", err)
		}
		<-ready
		<-conns[0].openCh

		if !p.RecoverVoiceConn(guildID, conns[0], &websocket.CloseError{Code: 4006}) {
			t.Fatal("expected RecoverVoiceConn true")
		}

		select {
		case gid := <-leftCh:
			if gid != guildID {
				t.Fatalf("unexpected left guildID: %d", gid)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for onSessionLeft after retry exhaustion")
		}
		select {
		case <-allClosedCh:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for onAllSessionsClosed after retry exhaustion")
		}
		if got := p.ActiveSessionCount(); got != 0 {
			t.Fatalf("expected 0 active sessions, got %d", got)
		}
	})
}

func TestPipelineRecoverVoiceConnEmptyVCNonRecoverableStaleAndWrapper(t *testing.T) {
	t.Parallel()
	t.Run("aborts on empty VC without creating new conn", func(t *testing.T) {
		ctx := context.Background()
		guildID := snowflake.ID(813)
		botID := snowflake.ID(999)
		vcID := snowflake.ID(101)

		p := NewPipeline(&immediateSynth{blob: makeDummyOpusLE32(1)}, nil)
		p.disconnectAckWait = 20 * time.Millisecond
		p.recoverBackoffs = []time.Duration{0}
		p.SetInspector(&fakeInspector{memberCounts: map[snowflake.ID]int{vcID: 0}})

		leftCh := make(chan struct{}, 1)
		allClosedCh := make(chan struct{}, 1)
		p.SetOnSessionLeft(func(snowflake.ID) { leftCh <- struct{}{} })
		p.SetOnAllSessionsClosed(func(context.Context) { allClosedCh <- struct{}{} })

		var createCalls atomic.Int32
		conn1 := &fakeVoiceConn{openCh: make(chan snowflake.ID, 2), closeCh: make(chan struct{}, 2)}
		mgr := &fakeVoiceMgr{factory: func(_ snowflake.ID) voice.Conn {
			createCalls.Add(1)
			return conn1
		}}
		p.SetVoiceManager(mgr, botID)
		defer p.Shutdown(ctx)

		ready := make(chan error, 1)
		if err := p.Join(ctx, guildID, vcID, 500, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err }); err != nil {
			t.Fatalf("Join: %v", err)
		}
		<-ready
		<-conn1.openCh

		if !p.RecoverVoiceConn(guildID, conn1, &websocket.CloseError{Code: 4006}) {
			t.Fatal("expected RecoverVoiceConn true")
		}
		select {
		case <-leftCh:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for empty-VC leave")
		}
		select {
		case <-allClosedCh:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for empty-VC allClosed")
		}
		if createCalls.Load() != 1 {
			t.Fatalf("expected no replacement conn created for empty VC, got %d", createCalls.Load())
		}
	})

	t.Run("non-recoverable 4014 returns false and stale conns suppressed", func(t *testing.T) {
		ctx := context.Background()
		guildID := snowflake.ID(814)
		botID := snowflake.ID(999)
		vcID := snowflake.ID(101)

		p := NewPipeline(&immediateSynth{blob: makeDummyOpusLE32(1)}, nil)
		conn1 := &fakeVoiceConn{openCh: make(chan snowflake.ID, 2), closeCh: make(chan struct{}, 2)}
		staleConn := &fakeVoiceConn{openCh: make(chan snowflake.ID, 2), closeCh: make(chan struct{}, 2)}
		p.SetVoiceManager(&fakeVoiceMgr{conn: conn1}, botID)

		ready := make(chan error, 1)
		if err := p.Join(ctx, guildID, vcID, 500, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err }); err != nil {
			t.Fatalf("Join: %v", err)
		}
		<-ready
		<-conn1.openCh

		// Non-recoverable 4014 lets disgo close normally without setting moving=true.
		if p.RecoverVoiceConn(guildID, conn1, &websocket.CloseError{Code: 4014, Text: "Disconnected"}) {
			t.Fatal("expected RecoverVoiceConn to return false for 4014")
		}
		p.mu.Lock()
		transitioning := p.sessions[guildID].isTransitioning()
		p.mu.Unlock()
		if transitioning {
			t.Fatal("expected sess.isTransitioning() to stay false after 4014")
		}

		// Stale superseded conn is suppressed (returns true).
		if !p.RecoverVoiceConn(guildID, staleConn, &websocket.CloseError{Code: 4006}) {
			t.Fatal("expected stale conn close to be suppressed")
		}

		// After Leave, close on old conn is suppressed.
		p.Leave(ctx, guildID)
		if !p.RecoverVoiceConn(guildID, conn1, &websocket.CloseError{Code: 4006}) {
			t.Fatal("expected post-Leave conn close to be suppressed")
		}

		// During Shutdown, close is suppressed.
		p.Shutdown(ctx)
		if !p.RecoverVoiceConn(guildID, conn1, &websocket.CloseError{Code: 4006}) {
			t.Fatal("expected Shutdown conn close to be suppressed")
		}
	})

	t.Run("conn wrapper intercepts 4006 and delegates 4014", func(t *testing.T) {
		ctx := context.Background()
		guildID := snowflake.ID(815)
		botID := snowflake.ID(999)
		vcID := snowflake.ID(101)

		p := NewPipeline(&immediateSynth{blob: makeDummyOpusLE32(1)}, nil)
		p.disconnectAckWait = 20 * time.Millisecond
		p.recoverBackoffs = []time.Duration{0}

		var (
			mu            sync.Mutex
			capturedClose voice.CloseHandlerFunc
			stateUpdates  []*snowflake.ID
			removedCalls  atomic.Int32
			createCalls   atomic.Int32
			realConn      voice.Conn
			fakeConn2     = &fakeVoiceConn{openCh: make(chan snowflake.ID, 2), closeCh: make(chan struct{}, 2)}
		)

		factory := newRecoveringConnCreateFuncWithGateway(p, func(_ godave.Session, _ voice.EventHandlerFunc, closeHandler voice.CloseHandlerFunc, _ ...voice.GatewayConfigOpt) voice.Gateway {
			mu.Lock()
			capturedClose = closeHandler
			mu.Unlock()
			return &stubCloseGateway{}
		})

		stateUpdateFn := func(_ context.Context, _ snowflake.ID, chID *snowflake.ID, _, _ bool) error {
			mu.Lock()
			stateUpdates = append(stateUpdates, chID)
			mu.Unlock()
			return nil
		}
		removeFn := func() { removedCalls.Add(1) }

		mgr := &fakeVoiceMgr{factory: func(gid snowflake.ID) voice.Conn {
			n := createCalls.Add(1)
			if n == 1 {
				realConn = factory(gid, botID, stateUpdateFn, removeFn)
				// Seed channel ID on realConn without waiting for a live Discord gateway handshake.
				realConn.HandleVoiceStateUpdate(gateway.EventVoiceStateUpdate{
					VoiceState: discord.VoiceState{GuildID: gid, UserID: botID, ChannelID: &vcID, SessionID: "s1"},
				})
				return realConn
			}
			return fakeConn2
		}}
		p.SetVoiceManager(mgr, botID)
		defer p.Shutdown(ctx)

		// Inject session bound to realConn directly to avoid blocking on real disgo Open().
		sCtx, sCancel := context.WithCancel(context.Background())
		sess := &guildSession{
			guildID:        guildID,
			voiceChannelID: vcID,
			textChannelID:  500,
			moveGen:        1,
			queue:          NewGuildQueue(MaxGuildQueueSize),
			ctx:            sCtx,
			cancel:         sCancel,
			vcMembers:      map[snowflake.ID]map[snowflake.ID]struct{}{vcID: {42: {}}},
			conn:           mgr.CreateConn(guildID),
		}
		p.mu.Lock()
		p.sessions[guildID] = sess
		p.mu.Unlock()

		mu.Lock()
		cb := capturedClose
		mu.Unlock()
		if cb == nil {
			t.Fatal("expected gateway close handler captured")
		}

		// 4006 must be intercepted by RecoverVoiceConn (creating fakeConn2) instead of disgo's same-channel Open.
		cb(nil, &websocket.CloseError{Code: 4006, Text: "Session is no longer valid."})
		select {
		case gotVC := <-fakeConn2.openCh:
			if gotVC != vcID {
				t.Fatalf("expected recovery open on %d, got %d", vcID, gotVC)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for wrapper-triggered recovery conn2.Open")
		}
		if createCalls.Load() != 2 {
			t.Fatalf("expected 2 CreateConn calls after 4006 recovery, got %d", createCalls.Load())
		}
		mu.Lock()
		for _, chID := range stateUpdates {
			if chID != nil && *chID == vcID {
				mu.Unlock()
				t.Fatal("disgo same-channel reopen should not have been invoked for 4006")
			}
		}
		mu.Unlock()

		// Test 4014 and 4004 delegation on a fresh wrapped conn.
		// Under disgo v0.21.0 (PR #693), 4014 (Disconnected) invokes handleDisconnected()
		// and keeps the conn open awaiting move/kick VoiceStateUpdate (removeFn not called),
		// while non-recoverable codes like 4004 (AuthenticationFailed) close and call removeFn.
		removedCalls.Store(0)
		var capturedDelegateClose voice.CloseHandlerFunc
		factoryClose := newRecoveringConnCreateFuncWithGateway(p, func(_ godave.Session, _ voice.EventHandlerFunc, closeHandler voice.CloseHandlerFunc, _ ...voice.GatewayConfigOpt) voice.Gateway {
			capturedDelegateClose = closeHandler
			return &stubCloseGateway{}
		})
		connClose := factoryClose(guildID, botID, stateUpdateFn, removeFn)
		p.mu.Lock()
		sess.phase = connPhaseReady
		sess.setConn(connClose)
		p.mu.Unlock()

		capturedDelegateClose(nil, &websocket.CloseError{Code: 4014, Text: "Disconnected"})
		if removedCalls.Load() != 0 {
			t.Fatalf("expected disgo v0.21.0 handleDisconnected to keep conn open on 4014, got removeFn calls=%d", removedCalls.Load())
		}

		capturedDelegateClose(nil, &websocket.CloseError{Code: 4004, Text: "Authentication failed"})
		if removedCalls.Load() != 1 {
			t.Fatalf("expected disgo default closeHandler to run and call removeFn on 4004, got %d", removedCalls.Load())
		}
	})
}

func TestDisgoVoiceManagerConcurrentCloseAndRemoveConnRace(t *testing.T) {
	t.Parallel()
	// Regression test for upstream disgo #700 (Manager.Close lock-held map swap vs concurrent
	// RemoveConn / GetConn / CreateConn). Runs cleanly under -race.
	for iter := 0; iter < 16; iter++ {
		mgr := voice.NewManager(func(context.Context, snowflake.ID, *snowflake.ID, bool, bool) error {
			return nil
		}, snowflake.ID(999))

		const numGuilds = 8
		for g := 1; g <= numGuilds; g++ {
			mgr.CreateConn(snowflake.ID(g))
		}

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			mgr.Close(ctx)
		}()

		for g := 1; g <= numGuilds; g++ {
			gid := snowflake.ID(g)
			wg.Add(1)
			go func() {
				defer wg.Done()
				_ = mgr.GetConn(gid)
				mgr.RemoveConn(gid)
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			extraID := snowflake.ID(numGuilds + 1)
			_ = mgr.CreateConn(extraID)
			mgr.RemoveConn(extraID)
		}()
		wg.Wait()

		for g := 1; g <= numGuilds; g++ {
			if c := mgr.GetConn(snowflake.ID(g)); c != nil {
				t.Fatalf("iter %d: expected guild %d conn removed after Close, got %v", iter, g, c)
			}
		}
	}
}
