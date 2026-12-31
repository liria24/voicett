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
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/store"
)

type multiChunkTestConn struct {
	voice.Conn
	gw       *controllableGateway
	udp      *timestampedUDP
	dave     godave.Session
	mu       sync.Mutex
	speaking []voice.SpeakingFlags
	sender   voice.AudioSender
	provider voice.OpusFrameProvider
	openCh   chan struct{}
	closeCh  chan struct{}
}

func (c *multiChunkTestConn) Gateway() voice.Gateway { return c.gw }

func (c *multiChunkTestConn) UDP() voice.UDPConn { return c.udp }

func (c *multiChunkTestConn) DAVE() godave.Session { return c.dave }

func (c *multiChunkTestConn) Open(_ context.Context, _ snowflake.ID, _, _ bool) error {
	if c.openCh != nil {
		select {
		case c.openCh <- struct{}{}:
		default:
		}
	}
	return nil
}

func (c *multiChunkTestConn) Close(_ context.Context) {
	c.mu.Lock()
	s := c.sender
	c.sender = nil
	c.mu.Unlock()
	if s != nil {
		s.Close()
	}
	if c.closeCh != nil {
		select {
		case c.closeCh <- struct{}{}:
		default:
		}
	}
}

func (c *multiChunkTestConn) SetOpusFrameProvider(p voice.OpusFrameProvider) {
	c.mu.Lock()
	c.provider = p
	s := NewVoiceAudioSender(nil, p, c)
	c.sender = s
	c.mu.Unlock()
	s.Open()
}

func (c *multiChunkTestConn) SetSpeaking(_ context.Context, flags voice.SpeakingFlags) error {
	c.mu.Lock()
	c.speaking = append(c.speaking, flags)
	c.mu.Unlock()
	return nil
}

type taggedChunkSynth struct {
	blobs map[string][]byte
}

func (s *taggedChunkSynth) Synthesize(_ context.Context, req SynthesisRequest) ([]byte, bool, error) {
	if b, ok := s.blobs[req.Text]; ok {
		return b, false, nil
	}
	return makeDummyOpusLE32(4), false, nil
}

func makeTaggedOpusLE32(tag byte, frames int) []byte {
	var buf bytes.Buffer
	for i := 0; i < frames; i++ {
		pkt := []byte{0x78, tag, byte(i)}
		var hdr [4]byte
		binary.LittleEndian.PutUint32(hdr[:], uint32(len(pkt)))
		buf.Write(hdr[:])
		buf.Write(pkt)
	}
	return buf.Bytes()
}

func TestPipelineSeamlessChunkChainingNoInterChunkSilence(t *testing.T) {
	t.Parallel()

	gw := &controllableGateway{}
	gw.status.Store(int32(voice.StatusReady))
	gw.daveProto.Store(0)
	udp := &timestampedUDP{}
	conn := &multiChunkTestConn{
		gw:      gw,
		udp:     udp,
		dave:    stubDaveReady{},
		closeCh: make(chan struct{}, 1),
	}

	mgr := &fakeVoiceMgr{
		factory: func(_ snowflake.ID) voice.Conn { return conn },
	}
	const (
		chunk1Text = "本日は晴天なり、音声読み上げのテストを実施しています。"
		chunk2Text = "次のチャンクも途切れずにシームレスに再生されることを確認します。"
	)
	synth := &taggedChunkSynth{
		blobs: map[string][]byte{
			chunk1Text: makeTaggedOpusLE32(0x11, 10), // 200ms -> triggers immediate prefetch (< 1500ms lead)
			chunk2Text: makeTaggedOpusLE32(0x22, 6),  // 120ms -> prefetched & chained before chunk1 ends
		},
	}

	p := NewPipeline(synth, nil)
	p.SetVoiceManager(mgr, 900)
	p.silenceFn = func() time.Duration { return 160 * time.Millisecond }
	readyCh := make(chan error, 1)
	if err := p.Join(context.Background(), 1001, 2001, 3001, nil, func(err error) { readyCh <- err }); err != nil {
		t.Fatalf("Join: %v", err)
	}
	if err := <-readyCh; err != nil {
		t.Fatalf("Join ready: %v", err)
	}
	defer func() {
		_ = p.Leave(context.Background(), 1001)
		select {
		case <-conn.closeCh:
		case <-time.After(2 * time.Second):
		}
	}()

	// Wait for initial 5 silence frames to flush before enqueuing the 2-chunk utterance.
	waitUntil(t, 2*time.Second, "initial silence flushed", func() bool {
		udp.mu.Lock()
		defer udp.mu.Unlock()
		return len(udp.writes) >= 5
	})

	chunksQueued, err := p.EnqueueTextWithMessageID(
		1001,
		3001,
		0,
		chunk1Text+chunk2Text,
		SynthesisRequest{Provider: ProviderOpenJTalk},
		nil,
		40,
		false,
	)
	if err != nil {
		t.Fatalf("EnqueueText: %v", err)
	}
	if chunksQueued != 2 {
		t.Fatalf("expected 2 chunks queued, got %d", chunksQueued)
	}

	waitUntil(t, 3*time.Second, "both chunks played and speaking stopped", func() bool {
		conn.mu.Lock()
		n := len(conn.speaking)
		var last voice.SpeakingFlags
		if n > 0 {
			last = conn.speaking[n-1]
		}
		conn.mu.Unlock()
		return n >= 2 && last == voice.SpeakingFlagNone
	})

	conn.mu.Lock()
	speaking := append([]voice.SpeakingFlags(nil), conn.speaking...)
	conn.mu.Unlock()

	if len(speaking) != 2 || speaking[0] != voice.SpeakingFlagMicrophone || speaking[1] != voice.SpeakingFlagNone {
		t.Fatalf("expected single seamless [Microphone, None] transition across chained chunks, got %v", speaking)
	}

	// Verify chunk1's last frame is immediately followed by chunk2's first frame with 0 silence frames in between.
	udp.mu.Lock()
	writes := append([][]byte(nil), udp.writes...)
	udp.mu.Unlock()

	firstSpeechIdx := -1
	for i, w := range writes {
		if !bytes.Equal(w, voice.SilenceAudioFrame) {
			firstSpeechIdx = i
			break
		}
	}
	if firstSpeechIdx < 0 || firstSpeechIdx+16 > len(writes) {
		t.Fatalf("unexpected speech writes layout: total=%d firstSpeechIdx=%d", len(writes), firstSpeechIdx)
	}
	for i := 0; i < 10; i++ {
		if got := writes[firstSpeechIdx+i]; !bytes.Equal(got, []byte{0x78, 0x11, byte(i)}) {
			t.Fatalf("chunk1 frame[%d] mismatch: got %x", i, got)
		}
	}
	for i := 0; i < 6; i++ {
		if got := writes[firstSpeechIdx+10+i]; !bytes.Equal(got, []byte{0x78, 0x22, byte(i)}) {
			t.Fatalf("chunk2 frame[%d] not seamlessly adjacent (inter-chunk silence inserted?): got %x", i, got)
		}
	}

	// Verify SkipCurrent clears and closes a queued next utterance cleanly.
	sp := newSessionOpusProvider()
	p1 := newUtteranceOpusProvider(makeTaggedOpusLE32(0x31, 4))
	p2 := newUtteranceOpusProvider(makeTaggedOpusLE32(0x32, 4))
	sp.SetUtterance(p1)
	if !sp.QueueNextUtterance(p2) {
		t.Fatal("expected QueueNextUtterance to accept p2 while p1 active")
	}
	sp.SkipCurrent()
	select {
	case <-p2.Done():
	case <-time.After(time.Second):
		t.Fatal("expected SkipCurrent to close queued next utterance immediately")
	}
	sp.Close()
}

// 1. P0-1: Skipping while prefetched chunk 1 sits queued in readyCh cancels chunk 1's upstream HTTP ctx promptly.
func TestPipelineStreamingPrefetchSkipCancelsQueuedChunkUpstream(t *testing.T) {
	t.Parallel()
	chunk1Started := make(chan struct{}, 1)
	chunk1Prebuffered := make(chan struct{}, 1)
	chunk1Canceled := make(chan struct{}, 1)
	var chunk0Emitted atomic.Int32

	prov := &controlledStreamProvider{
		name: ProviderVoicevox,
		onStream: func(ctx context.Context, req SynthesisRequest, onFrame func([]byte) error) error {
			if req.Text == "chunk0" {
				// Emit 80 frames (1.6s audio) quickly so chunk 0 finishes upstream right away
				// and schedules chunk 1 prefetch immediately (1.6s <= 3s lead).
				for _, f := range makeDistinctLE32OpusFrames(80) {
					if err := onFrame(f); err != nil {
						return err
					}
					chunk0Emitted.Add(1)
				}
				return nil
			}
			select {
			case chunk1Started <- struct{}{}:
			default:
			}
			// Emit enough frames to satisfy prebuffer (4) so chunk 1 enters readyCh, then keep streaming until canceled.
			for _, f := range makeDistinctLE32OpusFrames(4) {
				if err := onFrame(f); err != nil {
					return err
				}
			}
			select {
			case chunk1Prebuffered <- struct{}{}:
			default:
			}
			<-ctx.Done()
			select {
			case chunk1Canceled <- struct{}{}:
			default:
			}
			return ctx.Err()
		},
	}

	router := NewRouter(nil, nil, nil, prov)
	defer router.Shutdown(context.Background())

	p := NewPipeline(router, nil)
	p.silenceFn = func() time.Duration { return 0 }
	p.prebufferFrames = 4

	gw := &handoffRecordingGateway{}
	gw.daveProto.Store(1)
	udp := &handoffRecordingUDP{}
	dave := &handoffRecordingDave{}
	dave.ready.Store(true)
	conn := &handoffFakeVoiceConn{gw: gw, udp: udp, dave: dave}
	mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn { return conn }}
	p.SetVoiceManager(mgr, snowflake.ID(999))
	defer p.Shutdown(context.Background())

	guildID := snowflake.ID(701)
	ready := make(chan error, 1)
	if err := p.Join(context.Background(), guildID, 702, 703, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err }); err != nil {
		t.Fatalf("Join: %v", err)
	}
	<-ready

	p.mu.RLock()
	sess := p.sessions[guildID]
	p.mu.RUnlock()
	_ = sess.queue.Push(UtteranceTask{
		Request: SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, VolumePercent: 100},
		Chunks:  []string{"chunk0", "chunk1"},
	})

	select {
	case <-chunk1Started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for chunk1 prefetch to start")
	}
	select {
	case <-chunk1Prebuffered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for chunk1 to finish prebuffer and enter readyCh")
	}
	// Give prefetch worker a moment to enqueue chunk1 into readyCh while chunk0 is still playing (~1.6s).
	time.Sleep(40 * time.Millisecond)

	skipAt := time.Now()
	p.SkipCurrent(guildID)

	select {
	case <-chunk1Canceled:
		if elapsed := time.Since(skipAt); elapsed > 500*time.Millisecond {
			t.Fatalf("expected queued chunk1 upstream canceled promptly after SkipCurrent, took %s", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("P0-1 regression: queued prefetched chunk1 upstream was NOT canceled after SkipCurrent")
	}
}

// 2a & 2b. Gateway Session Handoff x Streaming: pre-commit drain requeues with 0 errors; post-commit drain finishes all slices.
func TestPipelineStreamingHandoffPreAndPostCommitDrain(t *testing.T) {
	t.Parallel()
	t.Run("pre_commit_drain_cancels_upstream_requeues_and_zero_errors", func(t *testing.T) {
		ctx := context.Background()
		st, err := store.Open(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close(ctx)

		tel := NewTelemetryCollector(TelemetryCollectorConfig{Store: st})
		slice0Sent := make(chan struct{})
		upstreamCanceled := make(chan struct{})

		prov := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(sCtx context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
				// Emit fewer frames than prebufferFrames (10) so playOne blocks in WaitPrebuffer.
				for _, f := range makeDistinctLE32OpusFrames(3) {
					if err := onFrame(f); err != nil {
						return err
					}
				}
				close(slice0Sent)
				<-sCtx.Done()
				close(upstreamCanceled)
				return sCtx.Err()
			},
		}

		router := NewRouter(st, nil, []RouterOption{WithRouterTelemetry(tel)}, prov)
		defer router.Shutdown(ctx)

		p := NewPipeline(router, nil)
		p.silenceFn = func() time.Duration { return 0 }
		p.drainTailFn = func() time.Duration { return 0 }
		p.prebufferFrames = 10

		conn := &handoffFakeVoiceConn{}
		mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn { return conn }}
		p.SetVoiceManager(mgr, snowflake.ID(999))

		guildID := snowflake.ID(710)
		ready := make(chan error, 1)
		_ = p.Join(ctx, guildID, 711, 712, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err })
		<-ready

		_, _ = p.EnqueueTextWithMessageID(guildID, 712, 8001, "コミット前ドレインテスト", SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, VolumePercent: 100}, nil, 90, true)
		<-slice0Sent

		p.BeginDrain()
		select {
		case <-upstreamCanceled:
		case <-time.After(time.Second):
			t.Fatal("expected pre-commit BeginDrain to cancel streaming upstream immediately")
		}

		wCtx, wCancel := context.WithTimeout(ctx, 2*time.Second)
		defer wCancel()
		if err := p.WaitDrain(wCtx); err != nil {
			t.Fatalf("WaitDrain: %v", err)
		}

		snaps := p.SnapshotForHandoff()
		if len(snaps) != 1 || len(snaps[0].PendingUtterances) != 1 || snaps[0].PendingUtterances[0].MessageID != 8001 {
			t.Fatalf("expected unstarted streaming task returned to front of handoff queue, got %+v", snaps)
		}

		telSnap, err := tel.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if telSnap.CurrentWindow.Errors != 0 {
			t.Fatalf("P1-3 regression: pre-commit drain must NOT increment telemetry errors, got %+v", telSnap.CurrentWindow)
		}
		p.ShutdownForHandoff(ctx)
	})

	t.Run("post_commit_drain_finishes_remaining_slices_and_chunks", func(t *testing.T) {
		ctx := context.Background()
		chunk0Committed := make(chan struct{})
		releaseChunk0Tail := make(chan struct{})
		var (
			mu       sync.Mutex
			finished []string
		)

		prov := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(sCtx context.Context, req SynthesisRequest, onFrame func([]byte) error) error {
				if req.Text == "前半。" {
					for _, f := range makeDistinctLE32OpusFrames(4) {
						if err := onFrame(f); err != nil {
							return err
						}
					}
					close(chunk0Committed)
					select {
					case <-releaseChunk0Tail:
					case <-sCtx.Done():
						return sCtx.Err()
					}
					for _, f := range makeDistinctLE32OpusFrames(4) {
						if err := onFrame(f); err != nil {
							return err
						}
					}
					mu.Lock()
					finished = append(finished, req.Text)
					mu.Unlock()
					return nil
				}
				for _, f := range makeDistinctLE32OpusFrames(3) {
					if err := onFrame(f); err != nil {
						return err
					}
				}
				mu.Lock()
				finished = append(finished, req.Text)
				mu.Unlock()
				return nil
			},
		}

		router := NewRouter(nil, nil, nil, prov)
		defer router.Shutdown(ctx)

		p := NewPipeline(router, nil)
		p.silenceFn = func() time.Duration { return 10 * time.Millisecond }
		p.drainTailFn = func() time.Duration { return 10 * time.Millisecond }
		p.prebufferFrames = 4

		gw := &handoffRecordingGateway{}
		gw.daveProto.Store(1)
		udp := &handoffRecordingUDP{}
		dave := &handoffRecordingDave{}
		dave.ready.Store(true)
		conn := &handoffFakeVoiceConn{gw: gw, udp: udp, dave: dave}
		mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn { return conn }}
		p.SetVoiceManager(mgr, snowflake.ID(999))

		guildID := snowflake.ID(720)
		ready := make(chan error, 1)
		_ = p.Join(ctx, guildID, 721, 722, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err })
		<-ready

		p.mu.RLock()
		sess := p.sessions[guildID]
		p.mu.RUnlock()
		_ = sess.queue.Push(UtteranceTask{
			MessageID: 8101,
			ChannelID: 722,
			Request:   SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, VolumePercent: 100},
			Chunks:    []string{"前半。", "後半。"},
		})
		_ = sess.queue.Push(UtteranceTask{
			MessageID: 8102,
			ChannelID: 722,
			Request:   SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, VolumePercent: 100},
			Chunks:    []string{"次メッセージ"},
		})

		<-chunk0Committed
		// Wait until at least one audio frame from chunk 0 has actually been transmitted over UDP.
		waitUntil(t, 2*time.Second, "chunk 0 audio transmitted on UDP", func() bool {
			udp.mu.Lock()
			defer udp.mu.Unlock()
			return len(udp.writes) > 5
		})

		// Trigger BeginDrain while chunk 0's tail slices are STILL streaming!
		p.BeginDrain()
		time.Sleep(30 * time.Millisecond)
		close(releaseChunk0Tail)

		wCtx, wCancel := context.WithTimeout(ctx, 3*time.Second)
		defer wCancel()
		if err := p.WaitDrain(wCtx); err != nil {
			t.Fatalf("WaitDrain: %v", err)
		}

		mu.Lock()
		got := append([]string(nil), finished...)
		mu.Unlock()
		if len(got) != 2 || got[0] != "前半。" || got[1] != "後半。" {
			t.Fatalf("expected post-commit drain to complete ALL slices of chunk 0 and chunk 1, got %v", got)
		}
		snaps := p.SnapshotForHandoff()
		if len(snaps) != 1 || len(snaps[0].PendingUtterances) != 1 || snaps[0].PendingUtterances[0].MessageID != 8102 {
			t.Fatalf("expected queued message 8102 preserved for handoff, got %+v", snaps)
		}
		p.ShutdownForHandoff(ctx)
	})
}

// 2c. Lane B streaming pre-synthesis waits for Voice/DAVE barrier without premature consumer/upstream stall timeouts.
func TestPipelineStreamingRestoreHandoffLaneBNoPrematureTimeout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	synthDone := make(chan struct{})
	prov := &controlledStreamProvider{
		name: ProviderVoicevox,
		onStream: func(_ context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
			for _, f := range makeDistinctLE32OpusFrames(4) {
				if err := onFrame(f); err != nil {
					return err
				}
			}
			close(synthDone)
			return nil
		},
	}

	router := NewRouter(nil, nil, nil, prov)
	defer router.Shutdown(ctx)

	p := NewPipeline(router, nil)
	p.silenceFn = func() time.Duration { return 5 * time.Millisecond }
	p.prebufferFrames = 4
	p.voiceReadyWait = 3 * time.Second
	// Deliberately tight stall timeouts (120ms): waitForVoiceReady will take ~220ms (> 120ms),
	// proving stall timers start strictly at SetUtterance rather than OpenStream.
	p.consumerStallTimeout = 120 * time.Millisecond
	p.upstreamStallTimeout = 120 * time.Millisecond

	gw := &handoffRecordingGateway{}
	gw.daveProto.Store(1)
	udp := &handoffRecordingUDP{}
	dave := &handoffRecordingDave{}
	dave.ready.Store(false)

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
	defer p.Shutdown(ctx)

	guildID := snowflake.ID(730)
	if n := p.RestoreHandoffSessions([]HandoffSessionState{{
		GuildID:        guildID,
		VoiceChannelID: 731,
		TextChannelID:  732,
		AutoReadVCChat: true,
		SelfDeaf:       true,
		VoiceSessionID: "vs-stream",
		VoiceEndpoint:  "voice.example:443",
		VoiceToken:     "tok-stream",
		VCMemberIDs:    []snowflake.ID{42},
		PendingUtterances: []UtteranceTask{{
			MessageID: 8201,
			ChannelID: 732,
			Request:   SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, VolumePercent: 100},
			Chunks:    []string{"先行ストリーミング"},
		}},
	}}); n != 1 {
		t.Fatalf("expected 1 restored session, got %d", n)
	}

	<-synthDone
	// Delay voice/DAVE readiness beyond the 120ms stall thresholds.
	time.Sleep(220 * time.Millisecond)

	if _, err := p.ReattachHandoffVoice(ctx, guildID); err != nil {
		t.Fatalf("ReattachHandoffVoice: %v", err)
	}
	dave.ready.Store(true)

	waitUntil(t, 2*time.Second, "all 4 streamed frames played after handoff DAVE ready", func() bool {
		udp.mu.Lock()
		defer udp.mu.Unlock()
		return len(udp.writes) >= 9 // 4 speech + 5 silence (plus any initial silence)
	})
}

// 5. P1-1 / P2-4 / P0-2: Mid-stream underrun survives without detaching, resets silentFrames, drops speaking after >500ms, and upstream stall times out cleanly.
func TestStreamingUnderrunResilienceAndStallWatchdog(t *testing.T) {
	t.Run("brief_underrun_keeps_utterance_attached_and_preserves_trailing_silence", func(t *testing.T) {
		ctx := context.Background()
		releaseSlice2 := make(chan struct{})
		frames1 := makeDistinctLE32OpusFrames(3)
		frames2 := makeDistinctLE32OpusFrames(2)

		prov := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(sCtx context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
				for _, f := range frames1 {
					if err := onFrame(f); err != nil {
						return err
					}
				}
				select {
				case <-releaseSlice2:
				case <-sCtx.Done():
					return sCtx.Err()
				}
				for _, f := range frames2 {
					if err := onFrame(f); err != nil {
						return err
					}
				}
				return nil
			},
		}

		router := NewRouter(nil, nil, nil, prov)
		defer router.Shutdown(ctx)

		stream, _, err := router.SynthesizeStream(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "アンダーラン検証"})
		if err != nil {
			t.Fatal(err)
		}
		if err := stream.WaitPrebuffer(ctx, 3); err != nil {
			t.Fatal(err)
		}

		sessStream := newSessionOpusProvider()
		utt := newStreamingUtteranceOpusProvider(stream)
		sessStream.SetUtterance(utt)

		udp := &recordingUDP{}
		conn := &stubSenderConn{dave: stubDaveReady{}, udp: udp}
		sender := NewVoiceAudioSender(nil, sessStream, conn)
		sender.Open()
		defer sender.Close()

		// Wait until slice 1 is consumed and >=2 underrun silence ticks have been emitted (~100ms).
		waitUntil(t, 2*time.Second, "underrun ticks emitted while waiting for slice 2", func() bool {
			return utt.PlayedFrames() == 3 && utt.UnderrunTicks() >= 2
		})
		// Release slice 2: utterance must still be attached and play remaining 2 frames + 5 trailing silence frames!
		close(releaseSlice2)

		select {
		case <-utt.Done():
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for streaming utterance to finish after slice 2")
		}
		waitUntil(t, 2*time.Second, "speaking stop after trailing silence", func() bool {
			conn.mu.Lock()
			defer conn.mu.Unlock()
			return len(conn.speakingLog) >= 2 && conn.speakingLog[len(conn.speakingLog)-1] == voice.SpeakingFlagNone
		})

		if got := utt.PlayedFrames(); got != 5 {
			t.Fatalf("expected 5 real speech frames played (excluding underrun silence), got %d", got)
		}
		udp.mu.Lock()
		defer udp.mu.Unlock()
		if len(udp.writes) < 5+5 {
			t.Fatalf("expected at least 5 speech + 5 trailing silence UDP packets, got %d", len(udp.writes))
		}
		// Last 5 packets MUST be trailing Opus silence frames.
		for i := len(udp.writes) - 5; i < len(udp.writes); i++ {
			if !bytes.Equal(udp.writes[i], voice.SilenceAudioFrame) {
				t.Fatalf("expected trailing silence frame at idx %d, got %x", i, udp.writes[i])
			}
		}
	})

	t.Run("long_underrun_over_500ms_yields_nil_nil_and_upstream_stall_aborts", func(t *testing.T) {
		ctx := context.Background()
		f := newStreamFlight(ctx, func() {}, 20, time.Now(), time.Now)
		_ = f.appendFrame([]byte{0x01, 0x02})
		r := NewRouter(nil, nil, nil)
		rd := newFlightStreamReader(r, ctx, "k", f, nil)
		utt := newStreamingUtteranceOpusProvider(rd)

		// Frame 0 returns real audio.
		frame, err := utt.ProvideOpusFrame()
		if err != nil || !bytes.Equal(frame, []byte{0x01, 0x02}) {
			t.Fatalf("frame 0 unexpected: frame=%x err=%v", frame, err)
		}
		// Next 25 underrun ticks emit SilenceAudioFrame.
		for i := range maxStreamingUnderrunSilenceTicks {
			sf, sErr := utt.ProvideOpusFrame()
			if sErr != nil || !bytes.Equal(sf, voice.SilenceAudioFrame) {
				t.Fatalf("underrun tick %d expected SilenceAudioFrame, got %x err=%v", i, sf, sErr)
			}
		}
		// 26th underrun tick (> 500ms) yields (nil, nil) so AudioSender can drop SpeakingFlagNone without detaching.
		nf, nErr := utt.ProvideOpusFrame()
		if nErr != nil || nf != nil {
			t.Fatalf("expected (nil, nil) after %d underrun ticks, got %x err=%v", maxStreamingUnderrunSilenceTicks, nf, nErr)
		}
		utt.Close()

		// Verify Pipeline upstream stall watchdog aborts a hung upstream cleanly.
		provStall := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(sCtx context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
				for _, fr := range makeDistinctLE32OpusFrames(3) {
					if err := onFrame(fr); err != nil {
						return err
					}
				}
				<-sCtx.Done()
				return sCtx.Err()
			},
		}
		routerStall := NewRouter(nil, nil, nil, provStall)
		defer routerStall.Shutdown(ctx)

		p := NewPipeline(routerStall, nil)
		p.silenceFn = func() time.Duration { return 0 }
		p.prebufferFrames = 3
		p.upstreamStallTimeout = 100 * time.Millisecond
		p.consumerStallTimeout = 5 * time.Second

		sCtx, sCancel := context.WithCancel(ctx)
		defer sCancel()
		sessStream := newSessionOpusProvider()
		go func() {
			for sCtx.Err() == nil {
				_, _ = sessStream.ProvideOpusFrame()
				time.Sleep(10 * time.Millisecond)
			}
		}()
		sess := &guildSession{
			guildID: 740,
			queue:   NewGuildQueue(MaxGuildQueueSize),
			ctx:     sCtx,
			cancel:  sCancel,
			stream:  sessStream,
		}
		err = p.playOne(sCtx, sess, UtteranceTask{
			Request: SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, VolumePercent: 100},
			Chunks:  []string{"ストール検証"},
		})
		if err == nil || !strings.Contains(err.Error(), "stalled") {
			t.Fatalf("expected upstream stall timeout error, got %v", err)
		}
	})
}

// 3. P0-2 & P1-3: Long active streaming never false-timeouts past consumerStallTimeout, mid-stream voice recovery detaches cleanly, and post-commit /skip logs 0 telemetry errors.
func TestStreamingLongPlaybackNoFalseTimeoutVoiceRecoveryAndPostCommitSkipTelemetry(t *testing.T) {
	t.Run("active_playback_exceeding_consumerStallTimeout_completes_without_timeout", func(t *testing.T) {
		ctx := context.Background()
		prov := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(_ context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
				// 15 frames at 20ms = 300ms (> consumerStallTimeout=120ms): must complete cleanly while actively consumed.
				for _, f := range makeDistinctLE32OpusFrames(15) {
					if err := onFrame(f); err != nil {
						return err
					}
				}
				return nil
			},
		}
		router := NewRouter(nil, nil, nil, prov)
		defer router.Shutdown(ctx)

		p := NewPipeline(router, nil)
		p.silenceFn = func() time.Duration { return 0 }
		p.prebufferFrames = 3
		p.consumerStallTimeout = 120 * time.Millisecond
		p.upstreamStallTimeout = 2 * time.Second

		sCtx, sCancel := context.WithCancel(ctx)
		defer sCancel()
		sessStream := newSessionOpusProvider()
		go func() {
			ticker := time.NewTicker(20 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-sCtx.Done():
					return
				case <-ticker.C:
					_, _ = sessStream.ProvideOpusFrame()
				}
			}
		}()
		sess := &guildSession{
			guildID: 750,
			queue:   NewGuildQueue(MaxGuildQueueSize),
			ctx:     sCtx,
			cancel:  sCancel,
			stream:  sessStream,
		}
		if err := p.playOne(sCtx, sess, UtteranceTask{
			Request: SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, VolumePercent: 100},
			Chunks:  []string{"長時間連続再生テスト"},
		}); err != nil {
			t.Fatalf("expected active streaming playback exceeding consumerStallTimeout to succeed, got %v", err)
		}
	})

	t.Run("mid_stream_voice_recovery_detaches_reader_cleanly_and_post_commit_skip_zero_errors", func(t *testing.T) {
		ctx := context.Background()
		st, err := store.Open(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close(ctx)

		tel := NewTelemetryCollector(TelemetryCollectorConfig{Store: st})
		prebufSent := make(chan struct{})
		upstreamCanceled := make(chan struct{})
		prov := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(sCtx context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
				// Emit >= streamPrebufferFrames so flight.prebufferReached becomes true.
				for _, f := range makeDistinctLE32OpusFrames(streamPrebufferFrames) {
					if err := onFrame(f); err != nil {
						return err
					}
				}
				close(prebufSent)
				<-sCtx.Done()
				close(upstreamCanceled)
				return sCtx.Err()
			},
		}
		router := NewRouter(st, nil, []RouterOption{WithRouterTelemetry(tel)}, prov)
		defer router.Shutdown(ctx)

		p := NewPipeline(router, nil)
		p.silenceFn = func() time.Duration { return 0 }

		sCtx, sCancel := context.WithCancel(ctx)
		defer sCancel()
		sessStream := newSessionOpusProvider()
		sess := &guildSession{
			guildID: 751,
			queue:   NewGuildQueue(MaxGuildQueueSize),
			ctx:     sCtx,
			cancel:  sCancel,
			stream:  sessStream,
		}
		playDone := make(chan error, 1)
		go func() {
			playDone <- p.playOne(sCtx, sess, UtteranceTask{
				Request: SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, VolumePercent: 100},
				Chunks:  []string{"途中リカバリ・スキップ検証"},
			})
		}()

		<-prebufSent
		waitUntil(t, 2*time.Second, "utterance attached to sessionOpusProvider", func() bool {
			return sessStream.HasUtterance()
		})

		// Simulate RecoverVoiceConn closing the old session stream mid-utterance (setStream(nil) -> old.Close()).
		sess.setStream(nil)

		select {
		case <-upstreamCanceled:
		case <-time.After(2 * time.Second):
			t.Fatal("expected mid-stream stream close to cancel upstream synthesis promptly")
		}
		select {
		case err := <-playDone:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Fatalf("unexpected playOne error after mid-stream close: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for playOne to exit after mid-stream close")
		}

		// Wait briefly for runStreamFlight to record partial non-error telemetry.
		waitUntil(t, 2*time.Second, "post-commit cancel recorded as non-error request", func() bool {
			snap, sErr := tel.Snapshot(ctx)
			return sErr == nil && snap.CurrentWindow.Providers[ProviderVoicevox].Requests == 1
		})
		snap, err := tel.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if snap.CurrentWindow.Errors != 0 {
			t.Fatalf("P1-3 regression: post-commit streaming cancel must NOT count as error, got %+v", snap.CurrentWindow)
		}
	})
}

func TestZeroCopyPrefetchAsyncCacheAndGain(t *testing.T) {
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
	// Wait deterministically until playOne attaches the utterance to sess.stream before skipping.
	waitUntil(t, 2*time.Second, "long1 utterance attached to stream", func() bool {
		return sess.stream.HasUtterance()
	})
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
	ctx := t.Context()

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
	defer sess.stream.Close()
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

	// Wait for SetUtterance and consume all frames naturally; closed stream guarantees exit.
	var drainWG sync.WaitGroup
	drainWG.Go(func() {
		select {
		case <-sess.stream.Wake():
		case <-sess.stream.Closed():
			return
		}
		for {
			if _, err := sess.stream.ProvideOpusFrame(); err != nil {
				return
			}
		}
	})
	defer func() {
		sess.stream.Close()
		drainWG.Wait()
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
