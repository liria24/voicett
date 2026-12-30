package speech

import (
	"context"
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

type handoffRecordingGateway struct {
	voice.Gateway
	mu         sync.Mutex
	closeCodes []int
	daveProto  atomic.Int32
}

func (g *handoffRecordingGateway) Close() {
	g.mu.Lock()
	g.closeCodes = append(g.closeCodes, websocket.CloseNormalClosure)
	g.mu.Unlock()
}

func (g *handoffRecordingGateway) CloseWithCode(code int, _ string) {
	g.mu.Lock()
	g.closeCodes = append(g.closeCodes, code)
	g.mu.Unlock()
}

func (g *handoffRecordingGateway) DaveProtocolVersion() int {
	return int(g.daveProto.Load())
}

func (g *handoffRecordingGateway) Status() voice.Status {
	return voice.StatusReady
}

type handoffRecordingUDP struct {
	voice.UDPConn
	mu     sync.Mutex
	writes [][]byte
	closed atomic.Int32
}

func (u *handoffRecordingUDP) Write(p []byte) (int, error) {
	u.mu.Lock()
	u.writes = append(u.writes, append([]byte(nil), p...))
	u.mu.Unlock()
	return len(p), nil
}

func (u *handoffRecordingUDP) Close() error {
	u.closed.Add(1)
	return nil
}

type handoffRecordingDave struct {
	godave.Session
	ready  atomic.Bool
	closed atomic.Int32
}

func (d *handoffRecordingDave) Ready() bool { return d.ready.Load() }
func (d *handoffRecordingDave) Close() error {
	d.closed.Add(1)
	return nil
}

type handoffFakeVoiceConn struct {
	voice.Conn
	gw           *handoffRecordingGateway
	udp          *handoffRecordingUDP
	dave         *handoffRecordingDave
	openCalls    atomic.Int32
	closeCalls   atomic.Int32
	openErr      error
	onOpen       func(ctx context.Context, chID snowflake.ID) error
	onStateUpd   func(gateway.EventVoiceStateUpdate)
	onServerUpd  func(gateway.EventVoiceServerUpdate)
	sender       voice.AudioSender
	senderMu     sync.Mutex
	speakingLogs []voice.SpeakingFlags
}

func (c *handoffFakeVoiceConn) Gateway() voice.Gateway {
	if c.gw == nil {
		return nil
	}
	return c.gw
}

func (c *handoffFakeVoiceConn) UDP() voice.UDPConn {
	if c.udp == nil {
		return nil
	}
	return c.udp
}

func (c *handoffFakeVoiceConn) DAVE() godave.Session {
	if c.dave == nil {
		return nil
	}
	return c.dave
}

func (c *handoffFakeVoiceConn) Open(ctx context.Context, channelID snowflake.ID, _, _ bool) error {
	c.openCalls.Add(1)
	if c.onOpen != nil {
		return c.onOpen(ctx, channelID)
	}
	return c.openErr
}

func (c *handoffFakeVoiceConn) Close(_ context.Context) {
	c.closeCalls.Add(1)
	c.senderMu.Lock()
	if c.sender != nil {
		c.sender.Close()
		c.sender = nil
	}
	c.senderMu.Unlock()
}

func (c *handoffFakeVoiceConn) SetSpeaking(_ context.Context, flags voice.SpeakingFlags) error {
	c.senderMu.Lock()
	c.speakingLogs = append(c.speakingLogs, flags)
	c.senderMu.Unlock()
	return nil
}

func (c *handoffFakeVoiceConn) SetOpusFrameProvider(prov voice.OpusFrameProvider) {
	c.senderMu.Lock()
	if c.sender != nil {
		c.sender.Close()
	}
	if c.udp != nil && c.dave != nil {
		c.sender = NewVoiceAudioSender(nil, prov, c)
		c.sender.Open()
	}
	c.senderMu.Unlock()
}

func (c *handoffFakeVoiceConn) HandleVoiceStateUpdate(u gateway.EventVoiceStateUpdate) {
	if c.onStateUpd != nil {
		c.onStateUpd(u)
	}
}

func (c *handoffFakeVoiceConn) HandleVoiceServerUpdate(u gateway.EventVoiceServerUpdate) {
	if c.onServerUpd != nil {
		c.onServerUpd(u)
	}
}

type handoffVoiceMgr struct {
	mu      sync.Mutex
	factory func(guildID snowflake.ID) voice.Conn
	conns   map[snowflake.ID]voice.Conn
	removed atomic.Int32
}

func (m *handoffVoiceMgr) CreateConn(guildID snowflake.ID) voice.Conn {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.conns == nil {
		m.conns = make(map[snowflake.ID]voice.Conn)
	}
	if existing, ok := m.conns[guildID]; ok {
		return existing
	}
	c := m.factory(guildID)
	m.conns[guildID] = c
	return c
}

func (m *handoffVoiceMgr) GetConn(guildID snowflake.ID) voice.Conn {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conns[guildID]
}

func (m *handoffVoiceMgr) RemoveConn(guildID snowflake.ID) {
	m.mu.Lock()
	delete(m.conns, guildID)
	m.mu.Unlock()
	m.removed.Add(1)
}

func (m *handoffVoiceMgr) Close(_ context.Context) {}

type callbackSynth struct {
	fn func(ctx context.Context, req SynthesisRequest) ([]byte, bool, error)
}

func (s callbackSynth) Synthesize(ctx context.Context, req SynthesisRequest) ([]byte, bool, error) {
	return s.fn(ctx, req)
}

func TestPipelineBeginDrainFinishesStartedMultiChunkMessageAndRequeuesNewMessages(t *testing.T) {
	t.Parallel()
	var (
		mu          sync.Mutex
		synthesized []string
		chunk0Sent  = make(chan struct{})
		chunk0Once  sync.Once
		allowChunk1 = make(chan struct{})
	)
	synth := callbackSynth{fn: func(_ context.Context, req SynthesisRequest) ([]byte, bool, error) {
		if req.Text == "第二文。" {
			<-allowChunk1
		}
		mu.Lock()
		synthesized = append(synthesized, req.Text)
		mu.Unlock()
		if req.Text == "第一文。" {
			chunk0Once.Do(func() { close(chunk0Sent) })
		}
		return makeDummyOpusLE32(2), false, nil
	}}

	p := NewPipeline(synth, nil)
	p.silenceFn = func() time.Duration { return 20 * time.Millisecond }
	p.drainTailFn = func() time.Duration { return 20 * time.Millisecond }

	gw := &handoffRecordingGateway{}
	gw.daveProto.Store(1)
	udp := &handoffRecordingUDP{}
	dave := &handoffRecordingDave{}
	dave.ready.Store(true)
	conn := &handoffFakeVoiceConn{gw: gw, udp: udp, dave: dave}
	mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn { return conn }}
	p.SetVoiceManager(mgr, snowflake.ID(999))

	guildID := snowflake.ID(100)
	vcID := snowflake.ID(200)
	tcID := snowflake.ID(300)
	ready := make(chan error, 1)
	if err := p.Join(context.Background(), guildID, vcID, tcID, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err }); err != nil {
		t.Fatalf("Join: %v", err)
	}
	<-ready

	// Queue msg1 (2 chunks) and msg2 (1 chunk).
	p.mu.RLock()
	sess := p.sessions[guildID]
	p.mu.RUnlock()
	_ = sess.queue.Push(UtteranceTask{
		MessageID: 1001,
		ChannelID: tcID,
		Request:   SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal"},
		Chunks:    []string{"第一文。", "第二文。"},
	})
	_ = sess.queue.Push(UtteranceTask{
		MessageID: 1002,
		ChannelID: tcID,
		Request:   SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal"},
		Chunks:    []string{"待機メッセージ"},
	})

	// Wait until chunk 0 has actually begun transmitting on UDP (committed playback).
	<-chunk0Sent
	waitUntil(t, 2*time.Second, "chunk 0 frame sent on UDP", func() bool {
		udp.mu.Lock()
		defer udp.mu.Unlock()
		return len(udp.writes) > 5 // beyond initial 5 startup silence frames
	})

	// Trigger SIGTERM drain AND enqueue msg3 arriving while draining, then unblock chunk 1.
	p.BeginDrain()
	if n, err := p.EnqueueTextWithMessageID(guildID, tcID, 1003, "ドレイン中メッセージ", SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal"}, nil, 90, true); err != nil || n != 1 {
		t.Fatalf("EnqueueTextWithMessageID during drain failed: n=%d err=%v", n, err)
	}
	close(allowChunk1)

	waitCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := p.WaitDrain(waitCtx); err != nil {
		t.Fatalf("WaitDrain: %v", err)
	}

	// Msg1 MUST have finished BOTH chunk 0 AND chunk 1; msg2 and msg3 MUST remain queued in order!
	mu.Lock()
	gotSynth := append([]string(nil), synthesized...)
	mu.Unlock()
	if len(gotSynth) != 2 || gotSynth[0] != "第一文。" || gotSynth[1] != "第二文。" {
		t.Fatalf("expected exactly both chunks of started msg1 synthesized, got %v", gotSynth)
	}

	snaps := p.SnapshotForHandoff()
	if len(snaps) != 1 || len(snaps[0].PendingUtterances) != 2 {
		t.Fatalf("expected 2 pending utterances preserved across drain, got %+v", snaps)
	}
	if snaps[0].PendingUtterances[0].MessageID != 1002 || snaps[0].PendingUtterances[1].MessageID != 1003 {
		t.Fatalf("expected exact FIFO [1002, 1003] in handoff snapshot, got %+v", snaps[0].PendingUtterances)
	}

	// Verify ShutdownForHandoff NEVER calls conn.Close() and closes Voice WS with code 4000.
	p.ShutdownForHandoff(context.Background())
	if conn.closeCalls.Load() != 0 {
		t.Fatalf("ShutdownForHandoff must NOT call conn.Close() (Opcode 4 leave), got %d", conn.closeCalls.Load())
	}
	if udp.closed.Load() != 1 || dave.closed.Load() != 1 {
		t.Fatalf("expected local UDP and DAVE closed once, got udp=%d dave=%d", udp.closed.Load(), dave.closed.Load())
	}
	gw.mu.Lock()
	codes := append([]int(nil), gw.closeCodes...)
	gw.mu.Unlock()
	if len(codes) != 1 || codes[0] != HandoffCloseCode {
		t.Fatalf("expected Voice WS closed with code %d, got %v", HandoffCloseCode, codes)
	}
}

func TestPipelineBeginDrainCancelsUnstartedChunk0AndReturnsToFront(t *testing.T) {
	t.Parallel()
	synthStarted := make(chan struct{})
	synth := callbackSynth{fn: func(ctx context.Context, req SynthesisRequest) ([]byte, bool, error) {
		if req.Text == "未再生1" {
			close(synthStarted)
			<-ctx.Done()
			return nil, false, ctx.Err()
		}
		return makeDummyOpusLE32(1), false, nil
	}}

	p := NewPipeline(synth, nil)
	p.silenceFn = func() time.Duration { return 0 }
	p.drainTailFn = func() time.Duration { return 0 }

	conn := &handoffFakeVoiceConn{}
	mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn { return conn }}
	p.SetVoiceManager(mgr, snowflake.ID(999))

	guildID := snowflake.ID(110)
	vcID := snowflake.ID(210)
	tcID := snowflake.ID(310)
	ready := make(chan error, 1)
	if err := p.Join(context.Background(), guildID, vcID, tcID, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err }); err != nil {
		t.Fatalf("Join: %v", err)
	}
	<-ready

	_, _ = p.EnqueueTextWithMessageID(guildID, tcID, 2001, "未再生1", SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal"}, nil, 90, true)
	_, _ = p.EnqueueTextWithMessageID(guildID, tcID, 2002, "未再生2", SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal"}, nil, 90, true)

	// Wait until worker is blocked synthesizing chunk 0 (0 frames played).
	<-synthStarted

	drainStart := time.Now()
	p.BeginDrain()
	waitCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := p.WaitDrain(waitCtx); err != nil {
		t.Fatalf("WaitDrain: %v", err)
	}
	if time.Since(drainStart) > 500*time.Millisecond {
		t.Fatalf("expected unstarted chunk-0 synthesis cancelled promptly, took %s", time.Since(drainStart))
	}

	// Both tasks MUST be preserved in original FIFO order [2001, 2002]!
	snaps := p.SnapshotForHandoff()
	if len(snaps) != 1 || len(snaps[0].PendingUtterances) != 2 {
		t.Fatalf("expected both unstarted tasks returned to handoff queue, got %+v", snaps)
	}
	if snaps[0].PendingUtterances[0].MessageID != 2001 || snaps[0].PendingUtterances[1].MessageID != 2002 {
		t.Fatalf("expected exact order [2001, 2002], got [%d, %d]", snaps[0].PendingUtterances[0].MessageID, snaps[0].PendingUtterances[1].MessageID)
	}
	p.ShutdownForHandoff(context.Background())
}

func TestPipelineWaitDrainImmediateWhenIdle(t *testing.T) {
	p := NewPipeline(callbackSynth{fn: func(_ context.Context, _ SynthesisRequest) ([]byte, bool, error) {
		return makeDummyOpusLE32(1), false, nil
	}}, nil)
	conn := &handoffFakeVoiceConn{}
	mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn { return conn }}
	p.SetVoiceManager(mgr, snowflake.ID(999))

	ready := make(chan error, 1)
	_ = p.Join(context.Background(), 120, 220, 320, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err })
	<-ready

	start := time.Now()
	if err := p.WaitDrain(context.Background()); err != nil {
		t.Fatalf("WaitDrain idle: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("expected idle WaitDrain to finish immediately (<100ms), took %s", elapsed)
	}
	p.ShutdownForHandoff(context.Background())
}

func TestPipelineRestoreHandoffPreSynthesizesAndWaitsForVoiceDAVEBarrier(t *testing.T) {
	t.Parallel()
	var synthCount atomic.Int32
	synthDone := make(chan struct{})
	synth := callbackSynth{fn: func(_ context.Context, _ SynthesisRequest) ([]byte, bool, error) {
		if synthCount.Add(1) == 1 {
			close(synthDone)
		}
		return makeDummyOpusLE32(2), false, nil
	}}

	p := NewPipeline(synth, nil)
	p.silenceFn = func() time.Duration { return 10 * time.Millisecond }
	p.voiceReadyWait = 3 * time.Second

	gw := &handoffRecordingGateway{}
	gw.daveProto.Store(1) // DAVE E2EE active
	udp := &handoffRecordingUDP{}
	dave := &handoffRecordingDave{}
	dave.ready.Store(false) // NOT ready yet!

	var conn *handoffFakeVoiceConn
	conn = &handoffFakeVoiceConn{
		gw:   gw,
		udp:  udp,
		dave: dave,
		onServerUpd: func(gateway.EventVoiceServerUpdate) {
			go func() {
				p.notifyHandoffProbe(conn, nil)
			}()
		},
	}
	mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn { return conn }}
	p.SetVoiceManager(mgr, snowflake.ID(999))

	guildID := snowflake.ID(130)
	restored := p.RestoreHandoffSessions([]HandoffSessionState{
		{
			GuildID:        guildID,
			VoiceChannelID: 230,
			TextChannelID:  330,
			AutoReadVCChat: true,
			SelfDeaf:       true,
			VoiceSessionID: "vs-1",
			VoiceEndpoint:  "voice.example:443",
			VoiceToken:     "tok-1",
			VCMemberIDs:    []snowflake.ID{42},
			PendingUtterances: []UtteranceTask{
				{
					MessageID: 3001,
					ChannelID: 330,
					Request:   SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal"},
					Chunks:    []string{"先行合成テスト"},
				},
			},
		},
	})
	if restored != 1 {
		t.Fatalf("expected 1 restored session, got %d", restored)
	}

	// Lane B MUST synthesize chunk 0 immediately BEFORE Voice/DAVE connect!
	select {
	case <-synthDone:
	case <-time.After(2 * time.Second):
		t.Fatal("expected Lane B to pre-synthesize pending utterance before voice handshake")
	}

	// Now Lane A completes Direct Voice Re-attach, but DAVE is still NOT ready.
	seamless, err := p.ReattachHandoffVoice(context.Background(), guildID)
	if err != nil || !seamless {
		t.Fatalf("ReattachHandoffVoice: seamless=%v err=%v", seamless, err)
	}
	if conn.openCalls.Load() != 0 {
		t.Fatalf("direct voice reattach must not call conn.Open (Opcode 4), got %d", conn.openCalls.Load())
	}

	// While DAVE is not ready, zero audio frames may be written to UDP!
	time.Sleep(80 * time.Millisecond)
	udp.mu.Lock()
	writesBeforeDave := len(udp.writes)
	udp.mu.Unlock()
	if writesBeforeDave != 0 {
		t.Fatalf("expected 0 UDP writes while DAVE barrier closed, got %d", writesBeforeDave)
	}

	// Open the DAVE barrier -> pre-synthesized utterance must play immediately without re-synthesizing!
	dave.ready.Store(true)
	waitUntil(t, 2*time.Second, "pre-synthesized utterance played after DAVE ready", func() bool {
		conn.senderMu.Lock()
		n := len(conn.speakingLogs)
		var last voice.SpeakingFlags
		if n > 0 {
			last = conn.speakingLogs[n-1]
		}
		conn.senderMu.Unlock()
		return n >= 2 && last == voice.SpeakingFlagNone
	})
	if synthCount.Load() != 1 {
		t.Fatalf("expected single pre-synthesis reused without double synthesis, got %d", synthCount.Load())
	}
	p.ShutdownForHandoff(context.Background())
}

func TestPipelineReattachHandoffVoiceFallbacks(t *testing.T) {
	t.Parallel()
	t.Run("direct transient failure falls back to same-channel Opcode 4 without leaving VC", func(t *testing.T) {
		p := NewPipeline(callbackSynth{fn: func(_ context.Context, _ SynthesisRequest) ([]byte, bool, error) {
			return makeDummyOpusLE32(1), false, nil
		}}, nil)
		p.directAttachTimeout = 500 * time.Millisecond
		p.sameChannelOpenTimeout = 500 * time.Millisecond

		var createCount atomic.Int32
		var directConn, sameChConn *handoffFakeVoiceConn
		mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn {
			n := createCount.Add(1)
			if n == 1 {
				directConn = &handoffFakeVoiceConn{
					gw:   &handoffRecordingGateway{},
					udp:  &handoffRecordingUDP{},
					dave: &handoffRecordingDave{},
					onServerUpd: func(gateway.EventVoiceServerUpdate) {
						go func() {
							p.notifyHandoffProbe(directConn, context.DeadlineExceeded)
						}()
					},
				}
				return directConn
			}
			sameChConn = &handoffFakeVoiceConn{}
			return sameChConn
		}}
		p.SetVoiceManager(mgr, snowflake.ID(999))

		p.RestoreHandoffSessions([]HandoffSessionState{{
			GuildID:        140,
			VoiceChannelID: 240,
			TextChannelID:  340,
			VoiceSessionID: "vs-old",
			VoiceEndpoint:  "ep.example:443",
			VoiceToken:     "tok-old",
			VCMemberIDs:    []snowflake.ID{42},
		}})

		seamless, err := p.ReattachHandoffVoice(context.Background(), 140)
		if err != nil || !seamless {
			t.Fatalf("ReattachHandoffVoice fallback A: seamless=%v err=%v", seamless, err)
		}
		if directConn.closeCalls.Load() != 0 {
			t.Fatalf("failed direct conn must be torn down locally (0 conn.Close), got %d", directConn.closeCalls.Load())
		}
		if sameChConn == nil || sameChConn.openCalls.Load() != 1 {
			t.Fatalf("expected same-channel conn.Open called once, got %v", sameChConn)
		}
		p.ShutdownForHandoff(context.Background())
	})

	t.Run("direct 4006 skips same-channel stall and goes straight to clean leave+rejoin", func(t *testing.T) {
		p := NewPipeline(callbackSynth{fn: func(_ context.Context, _ SynthesisRequest) ([]byte, bool, error) {
			return makeDummyOpusLE32(1), false, nil
		}}, nil)
		p.directAttachTimeout = 500 * time.Millisecond
		p.sameChannelOpenTimeout = 500 * time.Millisecond
		p.switchAckWait = 20 * time.Millisecond

		var createCount atomic.Int32
		var directConn, freshConn *handoffFakeVoiceConn
		mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn {
			n := createCount.Add(1)
			if n == 1 {
				directConn = &handoffFakeVoiceConn{
					gw:   &handoffRecordingGateway{},
					udp:  &handoffRecordingUDP{},
					dave: &handoffRecordingDave{},
					onServerUpd: func(gateway.EventVoiceServerUpdate) {
						go func() {
							p.notifyHandoffProbe(directConn, &websocket.CloseError{Code: 4006, Text: "invalid"})
						}()
					},
				}
				return directConn
			}
			freshConn = &handoffFakeVoiceConn{}
			return freshConn
		}}
		p.SetVoiceManager(mgr, snowflake.ID(999))

		p.RestoreHandoffSessions([]HandoffSessionState{{
			GuildID:        142,
			VoiceChannelID: 242,
			TextChannelID:  342,
			VoiceSessionID: "vs-old",
			VoiceEndpoint:  "ep.example:443",
			VoiceToken:     "tok-old",
			VCMemberIDs:    []snowflake.ID{42},
		}})

		seamless, err := p.ReattachHandoffVoice(context.Background(), 142)
		if err != nil || seamless {
			t.Fatalf("ReattachHandoffVoice 4006 fast fallback: want seamless=false err=nil, got seamless=%v err=%v", seamless, err)
		}
		if createCount.Load() != 2 {
			t.Fatalf("expected direct 4006 to skip Attempt 2 (2 total conns), got %d", createCount.Load())
		}
		if directConn.closeCalls.Load() != 1 || freshConn == nil || freshConn.openCalls.Load() != 1 {
			t.Fatalf("expected clean leave + fresh open on 4006, got directClose=%d fresh=%v", directConn.closeCalls.Load(), freshConn)
		}
		p.ShutdownForHandoff(context.Background())
	})

	t.Run("same-channel timeout falls back to clean leave+rejoin", func(t *testing.T) {
		p := NewPipeline(callbackSynth{fn: func(_ context.Context, _ SynthesisRequest) ([]byte, bool, error) {
			return makeDummyOpusLE32(1), false, nil
		}}, nil)
		p.sameChannelOpenTimeout = 30 * time.Millisecond
		p.switchAckWait = 20 * time.Millisecond

		var createCount atomic.Int32
		var sameChConn, freshConn *handoffFakeVoiceConn
		mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn {
			n := createCount.Add(1)
			if n == 1 {
				sameChConn = &handoffFakeVoiceConn{
					onOpen: func(ctx context.Context, _ snowflake.ID) error {
						<-ctx.Done()
						return ctx.Err()
					},
				}
				return sameChConn
			}
			freshConn = &handoffFakeVoiceConn{}
			return freshConn
		}}
		p.SetVoiceManager(mgr, snowflake.ID(999))

		// No voice credentials -> skips Attempt 1 -> Attempt 2 times out -> Attempt 3 succeeds.
		p.RestoreHandoffSessions([]HandoffSessionState{{
			GuildID:        141,
			VoiceChannelID: 241,
			TextChannelID:  341,
			VCMemberIDs:    []snowflake.ID{42},
		}})
		seamless, err := p.ReattachHandoffVoice(context.Background(), 141)
		if err != nil || seamless {
			t.Fatalf("ReattachHandoffVoice fallback B: want seamless=false err=nil, got seamless=%v err=%v", seamless, err)
		}
		if sameChConn.closeCalls.Load() != 1 {
			t.Fatalf("expected clean leave on timed-out same-channel conn, got %d", sameChConn.closeCalls.Load())
		}
		if freshConn == nil || freshConn.openCalls.Load() != 1 {
			t.Fatalf("expected fresh fallback conn.Open called once")
		}
		p.ShutdownForHandoff(context.Background())
	})
}

func TestPipelineHandoffVoiceStateUpdateHonorsBotKickAndMove(t *testing.T) {
	t.Parallel()
	p := NewPipeline(callbackSynth{fn: func(_ context.Context, _ SynthesisRequest) ([]byte, bool, error) {
		return makeDummyOpusLE32(1), false, nil
	}}, nil)
	mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn { return &handoffFakeVoiceConn{} }}
	botID := snowflake.ID(999)
	p.SetVoiceManager(mgr, botID)

	p.RestoreHandoffSessions([]HandoffSessionState{
		{GuildID: 150, VoiceChannelID: 250, TextChannelID: 350, VCMemberIDs: []snowflake.ID{42}},
		{GuildID: 151, VoiceChannelID: 251, TextChannelID: 251, AutoReadVCChat: true, VCMemberIDs: []snowflake.ID{42}},
	})

	// Bot kicked during RESUME on guild 150 -> MUST tear down session (not ignored despite moving=true!).
	p.HandleVoiceStateUpdate(discord.VoiceState{GuildID: 150, UserID: botID, ChannelID: nil}, true)
	if _, _, ok := p.MonitoredChannels(150); ok {
		t.Fatal("expected kicked awaitingHandoff session on guild 150 to be torn down")
	}

	// Bot moved + voice server migrated during RESUME on guild 151 -> updates target VC and credentials!
	newVC := snowflake.ID(252)
	p.HandleVoiceStateUpdate(discord.VoiceState{
		GuildID:   151,
		UserID:    botID,
		ChannelID: &newVC,
		SessionID: "vs-new",
		SelfDeaf:  true,
	}, true)
	newEP := "new-ep.discord.media:443"
	p.HandleVoiceServerUpdate(151, &newEP, "new-tok")

	snaps := p.SnapshotForHandoff()
	if len(snaps) != 1 || snaps[0].VoiceChannelID != 252 || snaps[0].TextChannelID != 252 ||
		snaps[0].VoiceSessionID != "vs-new" || snaps[0].VoiceEndpoint != newEP || snaps[0].VoiceToken != "new-tok" {
		t.Fatalf("unexpected updated handoff snapshot after RESUME events: %+v", snaps)
	}
	p.ShutdownForHandoff(context.Background())
}

type emptyVCInspector struct{}

func (emptyVCInspector) IsStageChannel(snowflake.ID) bool                    { return false }
func (emptyVCInspector) NonBotMemberCount(_, _ snowflake.ID) (int, bool)     { return 0, true }
func (emptyVCInspector) IsMemberInChannel(_, _, _ snowflake.ID) (bool, bool) { return false, true }

func TestPipelineRestoreHandoffPreserves33ItemQueueAndLeavesEmptyVC(t *testing.T) {
	t.Parallel()
	p := NewPipeline(callbackSynth{fn: func(_ context.Context, _ SynthesisRequest) ([]byte, bool, error) {
		return makeDummyOpusLE32(1), false, nil
	}}, nil)
	leaveConn := &handoffFakeVoiceConn{}
	mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn { return leaveConn }}
	p.SetVoiceManager(mgr, snowflake.ID(999))
	p.SetInspector(emptyVCInspector{})
	// Freeze worker before restore so we can inspect all 33 restored items.
	p.BeginDrain()

	tasks := make([]UtteranceTask, MaxGuildQueueSize+1)
	for i := range tasks {
		tasks[i] = UtteranceTask{
			MessageID: snowflake.ID(6000 + i),
			ChannelID: 360,
			Request:   SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal"},
			Chunks:    []string{"発話"},
		}
	}
	p.RestoreHandoffSessions([]HandoffSessionState{{
		GuildID:           160,
		VoiceChannelID:    260,
		TextChannelID:     360,
		VCMemberIDs:       []snowflake.ID{42},
		PendingUtterances: tasks,
	}})
	snaps := p.SnapshotForHandoff()
	if len(snaps) != 1 || len(snaps[0].PendingUtterances) != MaxGuildQueueSize+1 {
		t.Fatalf("expected all %d pending utterances restored without dropping #33, got %d",
			MaxGuildQueueSize+1, len(snaps[0].PendingUtterances))
	}
	p.ShutdownForHandoff(context.Background())

	// Separate pipeline verifying ReattachHandoffVoice sends Opcode 4 leave if VC became empty.
	p2 := NewPipeline(callbackSynth{fn: func(_ context.Context, _ SynthesisRequest) ([]byte, bool, error) {
		return makeDummyOpusLE32(1), false, nil
	}}, nil)
	p2.SetVoiceManager(mgr, snowflake.ID(999))
	p2.SetInspector(emptyVCInspector{})
	p2.RestoreHandoffSessions([]HandoffSessionState{{
		GuildID:        161,
		VoiceChannelID: 261,
		TextChannelID:  361,
	}})
	seamless, err := p2.ReattachHandoffVoice(context.Background(), 161)
	if err != nil || !seamless {
		t.Fatalf("ReattachHandoffVoice empty VC: seamless=%v err=%v", seamless, err)
	}
	if _, _, ok := p2.MonitoredChannels(161); ok {
		t.Fatal("expected empty VC session removed during ReattachHandoffVoice")
	}
	if leaveConn.closeCalls.Load() != 1 {
		t.Fatalf("expected Opcode 4 disconnect (conn.Close) sent for empty RESUME VC, got %d", leaveConn.closeCalls.Load())
	}
}

func TestPipelineDiscardHandoffSessionAndReconnectFallbackVoice(t *testing.T) {
	t.Parallel()

	t.Run("DiscardHandoffSession_drops_locally_without_Opcode4", func(t *testing.T) {
		t.Parallel()
		conn := &handoffFakeVoiceConn{}
		mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn { return conn }}
		p := NewPipeline(callbackSynth{fn: func(_ context.Context, _ SynthesisRequest) ([]byte, bool, error) {
			return makeDummyOpusLE32(1), false, nil
		}}, nil)
		p.SetVoiceManager(mgr, snowflake.ID(999))

		if p.DiscardHandoffSession(170) {
			t.Fatal("DiscardHandoffSession on absent guild should return false")
		}
		p.RestoreHandoffSessions([]HandoffSessionState{{
			GuildID:        170,
			VoiceChannelID: 270,
			TextChannelID:  370,
			VCMemberIDs:    []snowflake.ID{42},
		}})
		if !p.DiscardHandoffSession(170) {
			t.Fatal("DiscardHandoffSession on restored guild should return true")
		}
		if _, _, ok := p.MonitoredChannels(170); ok {
			t.Fatal("expected discarded session removed")
		}
		if conn.closeCalls.Load() != 0 {
			t.Fatalf("DiscardHandoffSession must not send Opcode 4, got %d closes", conn.closeCalls.Load())
		}
	})

	t.Run("ReconnectFallbackHandoffVoice_success_preserves_queue_and_updates_members", func(t *testing.T) {
		t.Parallel()
		gw := &handoffRecordingGateway{}
		udp := &handoffRecordingUDP{}
		conn := &handoffFakeVoiceConn{gw: gw, udp: udp}
		mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn { return conn }}

		spoken := make(chan string, 1)
		p := NewPipeline(callbackSynth{fn: func(_ context.Context, req SynthesisRequest) ([]byte, bool, error) {
			spoken <- req.Text
			return makeDummyOpusLE32(1), false, nil
		}}, nil)
		p.SetVoiceManager(mgr, snowflake.ID(999))
		t.Cleanup(func() { p.Shutdown(context.Background()) })

		p.RestoreHandoffSessions([]HandoffSessionState{{
			GuildID:        171,
			VoiceChannelID: 271,
			TextChannelID:  371,
			PendingUtterances: []UtteranceTask{{
				MessageID: 9001,
				ChannelID: 371,
				Request:   SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal"},
				Chunks:    []string{"再接続後も発話"},
			}},
		}})

		liveMembers := map[snowflake.ID]struct{}{snowflake.ID(555): {}}
		if err := p.ReconnectFallbackHandoffVoice(context.Background(), 171, liveMembers); err != nil {
			t.Fatalf("ReconnectFallbackHandoffVoice: %v", err)
		}
		if conn.openCalls.Load() != 1 {
			t.Fatalf("expected 1 conn.Open call, got %d", conn.openCalls.Load())
		}
		if !p.IsMemberInVC(171, snowflake.ID(555)) {
			t.Fatal("expected liveMembers applied to session vcMembers")
		}
		select {
		case text := <-spoken:
			if text != "再接続後も発話" {
				t.Fatalf("spoken text = %q, want 再接続後も発話", text)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for restored pending utterance after fallback reconnect")
		}
	})

	t.Run("ReconnectFallbackHandoffVoice_open_failure_cleans_up_session", func(t *testing.T) {
		t.Parallel()
		conn := &handoffFakeVoiceConn{openErr: context.DeadlineExceeded}
		mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn { return conn }}
		p := NewPipeline(nil, nil)
		p.SetVoiceManager(mgr, snowflake.ID(999))
		t.Cleanup(func() { p.Shutdown(context.Background()) })

		p.RestoreHandoffSessions([]HandoffSessionState{{
			GuildID:        172,
			VoiceChannelID: 272,
			TextChannelID:  372,
		}})
		if err := p.ReconnectFallbackHandoffVoice(context.Background(), 172, nil); err == nil {
			t.Fatal("expected error from ReconnectFallbackHandoffVoice on openErr")
		}
		if _, _, ok := p.MonitoredChannels(172); ok {
			t.Fatal("expected failed fallback reconnect session cleaned up")
		}
	})
}
