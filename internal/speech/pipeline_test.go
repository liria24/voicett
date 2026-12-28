package speech

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/store"
)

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

func TestLayer4ZeroCopyLockFreePrefetchAsyncCacheAndGain(t *testing.T) {
	t.Parallel()
	// 1. Zero-copy utteranceOpusProvider returns exact subslices & plain io.EOF.
	blob := makeDummyOpusLE32(2)
	u := newUtteranceOpusProvider(blob)
	f1, err := u.ProvideOpusFrame()
	if err != nil || len(f1) == 0 || &f1[0] != &blob[4] {
		t.Fatalf("expected zero-copy subslice for frame 1, got len=%d err=%v", len(f1), err)
	}
	if _, err := u.ProvideOpusFrame(); err != nil {
		t.Fatalf("frame 2 err: %v", err)
	}
	if _, err := u.ProvideOpusFrame(); err != io.EOF {
		t.Fatalf("expected plain io.EOF, got %v", err)
	}
	if _, err := newUtteranceOpusProvider([]byte{1, 0}).ProvideOpusFrame(); err != io.ErrUnexpectedEOF {
		t.Fatal("expected truncated header to return io.ErrUnexpectedEOF")
	}

	// 2. Concurrent lock-free sessionOpusProvider swap/read/skip/close.
	sp := newSessionOpusProvider()
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 200 {
			sp.SetUtterance(newUtteranceOpusProvider(blob))
			if i%5 == 0 {
				sp.SkipCurrent()
			}
		}
	})
	wg.Go(func() {
		for range 500 {
			_, _ = sp.ProvideOpusFrame()
		}
	})
	wg.Wait()
	sp.Close()
	if _, err := sp.ProvideOpusFrame(); err != io.EOF {
		t.Fatalf("expected io.EOF after Close, got %v", err)
	}

	// 3. Depth-1 chunk prefetch overlaps chunk 2 synthesis with chunk 1 playback and cancels on Skip.
	ctx := context.Background()
	spy := &prefetchSpySynth{
		started: map[string]chan struct{}{"c1": make(chan struct{}, 1), "c2": make(chan struct{}, 1)},
		gate:    map[string]chan struct{}{"c2": make(chan struct{})},
	}
	p := NewPipeline(spy, nil)
	p.silenceFn = func() time.Duration { return 0 }
	sessCtx, sessCancel := context.WithCancel(ctx)
	sess := &guildSession{
		guildID:        901,
		voiceChannelID: 902,
		textChannelID:  903,
		queue:          NewGuildQueue(MaxGuildQueueSize),
		ctx:            sessCtx,
		cancel:         sessCancel,
		stream:         newSessionOpusProvider(),
	}
	playDone := make(chan error, 1)
	go func() {
		playDone <- p.playOne(ctx, sess, UtteranceTask{
			Request: SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal"},
			Chunks:  []string{"c1", "c2", "c3"},
		})
	}()
	select {
	case <-spy.started["c2"]:
	case <-time.After(2 * time.Second):
		t.Fatal("expected chunk c2 prefetched while c1 is playing")
	}
	sess.skipGen.Add(1)
	sess.mu.Lock()
	cancel := sess.synthCancel
	sess.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	select {
	case <-playDone:
	case <-time.After(2 * time.Second):
		t.Fatal("expected playOne to exit promptly after cancel")
	}
	spy.mu.Lock()
	if len(spy.calls) != 2 {
		t.Fatalf("expected c3 never synthesized after cancel, got calls=%v", spy.calls)
	}
	spy.mu.Unlock()

	// 4. HandleVoiceStateUpdate calls inspector outside p.mu (no deadlock calling MonitoredChannels).
	vc1 := snowflake.ID(902)
	vc2 := snowflake.ID(904)
	botID := snowflake.ID(999)
	ci := &callbackInspector{p: p}
	p.SetVoiceManager(&fakeVoiceMgr{conn: &fakeVoiceConn{openCh: make(chan snowflake.ID, 2), closeCh: make(chan struct{}, 2)}}, botID)
	p.SetInspector(ci)
	p.mu.Lock()
	p.sessions[901] = sess
	sess.vcMembers = map[snowflake.ID]map[snowflake.ID]struct{}{vc1: {1: {}}}
	p.mu.Unlock()
	p.HandleVoiceStateUpdate(discord.VoiceState{GuildID: 901, UserID: botID, ChannelID: &vc2}, true)
	if !ci.called.Load() {
		t.Fatal("expected inspector invoked on forced move")
	}
	p.Shutdown(ctx)

	// 5. Router async cache write serves in-flight hit immediately and drains on Shutdown.
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)
	rp := &recordingProvider{name: ProviderOpenJTalk}
	router := NewRouter(st, nil, nil, rp)
	req := SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal", Text: "非同期テスト", SpeedScale: 1.0, VolumePercent: 100}
	if _, hit, err := router.Synthesize(ctx, req); err != nil || hit {
		t.Fatalf("initial miss failed: hit=%v err=%v", hit, err)
	}
	if _, hit, err := router.Synthesize(ctx, req); err != nil || !hit {
		t.Fatalf("expected immediate cache hit via in-flight/DB: hit=%v err=%v", hit, err)
	}
	router.Shutdown(ctx)
	key, _ := CacheKeyV3(req)
	if got, err := st.GetAudioCache(ctx, key, time.Now()); err != nil || got == nil {
		t.Fatalf("expected async write drained into SQLite on Shutdown, got=%+v err=%v", got, err)
	}

	// 6. readBoundedOpusBody handles Content-Length > 0, chunked (-1), and oversized rejection.
	sample := []byte("0123456789abcdef")
	if got, err := readBoundedOpusBody(bytes.NewReader(sample), int64(len(sample)), 64); err != nil || !bytes.Equal(got, sample) {
		t.Fatalf("known Content-Length read failed: got=%q err=%v", got, err)
	}
	if got, err := readBoundedOpusBody(bytes.NewReader(sample), -1, 64); err != nil || !bytes.Equal(got, sample) {
		t.Fatalf("chunked read failed: got=%q err=%v", got, err)
	}
	if _, err := readBoundedOpusBody(bytes.NewReader(sample), int64(len(sample)), 8); err == nil {
		t.Fatal("expected oversized Content-Length rejected")
	}
	if _, err := readBoundedOpusBody(bytes.NewReader(sample), -1, 8); err == nil {
		t.Fatal("expected oversized chunked body rejected")
	}

	// 7. ScalePCM16LEInPlace Q15 exact value, clamping, zero gain, identity gain, negative samples.
	pcm := make([]byte, 8)
	neg10k := int16(-10000)
	min16 := int16(-32768)
	binary.LittleEndian.PutUint16(pcm[0:2], 10000)
	binary.LittleEndian.PutUint16(pcm[2:4], uint16(neg10k))
	binary.LittleEndian.PutUint16(pcm[4:6], 32767)
	binary.LittleEndian.PutUint16(pcm[6:8], uint16(min16))

	ScalePCM16LEInPlace(pcm, 1.0)
	if int16(binary.LittleEndian.Uint16(pcm[0:2])) != 10000 {
		t.Fatal("identity gain modified sample")
	}
	ScalePCM16LEInPlace(pcm, 0.40)
	if got := int16(binary.LittleEndian.Uint16(pcm[0:2])); got != 4000 {
		t.Fatalf("expected 10000*0.40 == 4000, got %d", got)
	}
	if got := int16(binary.LittleEndian.Uint16(pcm[2:4])); got != -4000 {
		t.Fatalf("expected -10000*0.40 == -4000, got %d", got)
	}
	ScalePCM16LEInPlace(pcm, 10.0)
	if got := int16(binary.LittleEndian.Uint16(pcm[4:6])); got != 32767 {
		t.Fatalf("expected positive clamp 32767, got %d", got)
	}
	if got := int16(binary.LittleEndian.Uint16(pcm[6:8])); got != -32768 {
		t.Fatalf("expected negative clamp -32768, got %d", got)
	}
	ScalePCM16LEInPlace(pcm, 0)
	if !bytes.Equal(pcm, make([]byte, 8)) {
		t.Fatalf("expected zero gain to clear pcm, got %v", pcm)
	}
}

func TestPipelineSkipCurrentPreservesQueueAndSkipClearsAll(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	guildID := snowflake.ID(900)
	vcID := snowflake.ID(901)
	tcID := snowflake.ID(902)
	botID := snowflake.ID(999)

	var (
		mu      sync.Mutex
		seen    []string
		started = make(chan string, 4)
		blockCh = make(chan struct{})
	)
	synth := &sequenceBlockingSynth{
		onSynth: func(ctx context.Context, req SynthesisRequest) ([]byte, bool, error) {
			mu.Lock()
			seen = append(seen, req.Text)
			mu.Unlock()
			started <- req.Text
			if req.Text == "first" || req.Text == "clear1" {
				select {
				case <-blockCh:
				case <-ctx.Done():
					return nil, false, ctx.Err()
				}
			}
			return makeDummyOpusLE32(1), false, nil
		},
	}

	p := NewPipeline(synth, nil)
	p.silenceFn = func() time.Duration { return 0 }
	conn := &drainingFakeVoiceConn{
		fakeVoiceConn: fakeVoiceConn{openCh: make(chan snowflake.ID, 4), closeCh: make(chan struct{}, 4)},
		stopCh:        make(chan struct{}),
	}
	defer close(conn.stopCh)
	p.SetVoiceManager(&fakeVoiceMgr{factory: func(_ snowflake.ID) voice.Conn { return conn }}, botID)
	defer p.Shutdown(context.Background())

	ready := make(chan error, 1)
	if err := p.Join(ctx, guildID, vcID, tcID, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err }); err != nil {
		t.Fatalf("Join: %v", err)
	}
	<-conn.openCh
	<-ready

	req := SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: DefaultOpenJTalkVoiceID}
	if _, err := p.EnqueueTextWithMessageID(guildID, tcID, 0, "first", req, nil, 90, true); err != nil {
		t.Fatal(err)
	}
	if _, err := p.EnqueueTextWithMessageID(guildID, tcID, 0, "second", req, nil, 90, true); err != nil {
		t.Fatal(err)
	}

	if got := <-started; got != "first" {
		t.Fatalf("expected first started, got %q", got)
	}
	if !p.SkipCurrent(guildID) {
		t.Fatal("expected SkipCurrent to return true")
	}
	select {
	case got := <-started:
		if got != "second" {
			t.Fatalf("expected second to play after SkipCurrent, got %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for second message after SkipCurrent")
	}

	// Verify Skip clears pending queue.
	if _, err := p.EnqueueTextWithMessageID(guildID, tcID, 0, "clear1", req, nil, 90, true); err != nil {
		t.Fatal(err)
	}
	if _, err := p.EnqueueTextWithMessageID(guildID, tcID, 0, "clear2", req, nil, 90, true); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-started:
		if got != "clear1" {
			t.Fatalf("expected clear1 started, got %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for clear1 to start")
	}
	if !p.Skip(guildID) {
		t.Fatal("expected Skip to return true")
	}
	select {
	case unexpected := <-started:
		t.Fatalf("expected queue cleared by Skip, but got %q", unexpected)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestSessionOpusProviderDetachesMalformedAndPlayOneTimesOut(t *testing.T) {
	t.Parallel()
	// Malformed utterance blob (truncated packet length header) must detach immediately and return io.EOF.
	stream := newSessionOpusProvider()
	stream.SetUtterance(newUtteranceOpusProvider([]byte{0xFF, 0xFF}))
	frame, err := stream.ProvideOpusFrame()
	if !errors.Is(err, io.EOF) || frame != nil {
		t.Fatalf("expected detached io.EOF on malformed blob, got frame=%v err=%v", frame, err)
	}
	if stream.current.Load() != nil {
		t.Fatal("expected errored utterance detached from sessionOpusProvider")
	}

	// playOne must time out cleanly if prov.Done() never closes (e.g. stalled DAVE session).
	p := NewPipeline(&immediateSynth{blob: makeDummyOpusLE32(1)}, nil)
	p.silenceFn = func() time.Duration { return 0 }
	p.playbackTimeoutFn = func([]byte) time.Duration { return 40 * time.Millisecond }
	sCtx, sCancel := context.WithCancel(context.Background())
	defer sCancel()
	sess := &guildSession{
		guildID:        snowflake.ID(901),
		voiceChannelID: snowflake.ID(101),
		textChannelID:  snowflake.ID(501),
		queue:          NewGuildQueue(MaxGuildQueueSize),
		ctx:            sCtx,
		cancel:         sCancel,
		stream:         newSessionOpusProvider(),
	}
	err = p.playOne(sCtx, sess, UtteranceTask{
		Request: SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal"},
		Chunks:  []string{"タイムアウトテスト"},
	})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected playback timeout error, got %v", err)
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

func TestPipelineJustInTimePrefetchSkipsNextChunkOnEarlySkip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	longBlob := makeDummyOpusLE32(200) // 200 * 20ms = 4s (> chunkPrefetchLead=2s)
	var (
		mu       sync.Mutex
		calls    []string
		c1Played = make(chan struct{}, 1)
	)
	synth := &sequenceBlockingSynth{
		onSynth: func(_ context.Context, req SynthesisRequest) ([]byte, bool, error) {
			mu.Lock()
			calls = append(calls, req.Text)
			mu.Unlock()
			if req.Text == "long1" {
				select {
				case c1Played <- struct{}{}:
				default:
				}
				return longBlob, false, nil
			}
			return makeDummyOpusLE32(2), false, nil
		},
	}
	p := NewPipeline(synth, nil)
	p.silenceFn = func() time.Duration { return 0 }
	sessCtx, sessCancel := context.WithCancel(ctx)
	defer sessCancel()
	sess := &guildSession{
		guildID:        950,
		voiceChannelID: 951,
		textChannelID:  952,
		queue:          NewGuildQueue(MaxGuildQueueSize),
		ctx:            sessCtx,
		cancel:         sessCancel,
		stream:         newSessionOpusProvider(),
	}

	done := make(chan error, 1)
	go func() {
		done <- p.playOne(ctx, sess, UtteranceTask{
			Request: SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal"},
			Chunks:  []string{"long1", "c2"},
		})
	}()
	<-c1Played
	// Skip 60ms into the 4s chunk (well before the 2s JiT prefetch timer fires).
	time.Sleep(60 * time.Millisecond)
	sess.skipGen.Add(1)
	sess.stream.SkipCurrent()
	sess.mu.Lock()
	cancel := sess.synthCancel
	sess.mu.Unlock()
	if cancel != nil {
		cancel()
	}

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for playOne after early skip")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 1 || calls[0] != "long1" {
		t.Fatalf("expected JiT prefetch NOT to synthesize c2 on early skip, got calls=%v", calls)
	}
}

func TestGuildQueuePeekAndPipelineNextQueuedLookahead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. GuildQueue.Peek is non-destructive and tracks Push/PushFront/Pop order.
	q := NewGuildQueue(4)
	if _, ok := q.Peek(); ok {
		t.Fatal("expected empty queue Peek to return false")
	}
	q.Push(UtteranceTask{Request: SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "first"}})
	q.Push(UtteranceTask{Request: SynthesisRequest{Provider: ProviderVoicevox, StyleID: 8, Text: "second"}})
	peeked, ok := q.Peek()
	if !ok || peeked.Request.StyleID != 3 || q.Len() != 2 {
		t.Fatalf("Peek = (%+v, %v) len=%d, want StyleID=3 len=2", peeked, ok, q.Len())
	}

	// 2. Final chunk playback invokes onNextQueuedTask with queued task N+1 without popping it.
	shortBlob := makeDummyOpusLE32(5) // 100ms <= chunkPrefetchLead -> fires immediately
	synth := &sequenceBlockingSynth{
		onSynth: func(_ context.Context, _ SynthesisRequest) ([]byte, bool, error) {
			return shortBlob, false, nil
		},
	}
	p := NewPipeline(synth, nil)
	p.silenceFn = func() time.Duration { return 0 }

	lookaheadCh := make(chan UtteranceTask, 2)
	p.SetOnNextQueuedTask(func(gid snowflake.ID, next UtteranceTask) {
		if gid == 960 {
			lookaheadCh <- next
		}
	})

	sessCtx, sessCancel := context.WithCancel(ctx)
	defer sessCancel()
	sess := &guildSession{
		guildID:        960,
		voiceChannelID: 961,
		textChannelID:  962,
		queue:          NewGuildQueue(MaxGuildQueueSize),
		ctx:            sessCtx,
		cancel:         sessCancel,
		stream:         newSessionOpusProvider(),
	}
	sess.queue.Push(UtteranceTask{
		Request: SynthesisRequest{Provider: ProviderVoicevox, StyleID: 14, Text: "queued next"},
		Chunks:  []string{"queued next"},
	})

	done := make(chan error, 1)
	go func() {
		done <- p.playOne(ctx, sess, UtteranceTask{
			Request: SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "current"},
			Chunks:  []string{"current"},
		})
	}()

	// Wait for SetUtterance and consume all frames naturally.
	go func() {
		<-sess.stream.Wake()
		for {
			if _, err := sess.stream.ProvideOpusFrame(); err != nil {
				return
			}
		}
	}()

	select {
	case next := <-lookaheadCh:
		if next.Request.Provider != ProviderVoicevox || next.Request.StyleID != 14 {
			t.Fatalf("unexpected lookahead task: %+v", next)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for onNextQueuedTask lookahead callback")
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("playOne returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for playOne")
	}

	// Crucial invariant: Peek must NOT pop the queued task so BeginDrain/Handoff/worker still sees it.
	if sess.queue.Len() != 1 {
		t.Fatalf("expected queued task to remain in queue after lookahead, got len=%d", sess.queue.Len())
	}
}
