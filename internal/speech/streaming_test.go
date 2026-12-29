package speech

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/store"
)

func makeDistinctLE32OpusFrames(count int) [][]byte {
	frames := make([][]byte, count)
	for i := range count {
		frames[i] = []byte{0x10, byte(i >> 8), byte(i & 0xff), 0xAA}
	}
	return frames
}

func encodeLE32Frames(frames [][]byte) []byte {
	var buf bytes.Buffer
	var hdr [4]byte
	for _, f := range frames {
		binary.LittleEndian.PutUint32(hdr[:], uint32(len(f)))
		buf.Write(hdr[:])
		buf.Write(f)
	}
	return buf.Bytes()
}

// controlledStreamProvider implements StreamingSpeechProvider for deterministic streaming tests.
type controlledStreamProvider struct {
	name     string
	calls    atomic.Int32
	onStream func(ctx context.Context, req SynthesisRequest, onFrame func([]byte) error) error
}

func (p *controlledStreamProvider) Name() string { return p.name }

func (p *controlledStreamProvider) SynthesizeRaw(ctx context.Context, req SynthesisRequest) ([]byte, error) {
	var out bytes.Buffer
	var hdr [4]byte
	err := p.SynthesizeStream(ctx, req, func(frame []byte) error {
		binary.LittleEndian.PutUint32(hdr[:], uint32(len(frame)))
		out.Write(hdr[:])
		out.Write(frame)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func (p *controlledStreamProvider) SynthesizeStream(ctx context.Context, req SynthesisRequest, onFrame func([]byte) error) error {
	p.calls.Add(1)
	if p.onStream != nil {
		return p.onStream(ctx, req, onFrame)
	}
	for _, f := range makeDistinctLE32OpusFrames(3) {
		if err := onFrame(f); err != nil {
			return err
		}
	}
	return nil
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

// 4. P0-3: Mid-stream HTTP abort, missing X-VV-Audio-Ms trailer, empty EOF, and pre-200 vs post-200 retry semantics.
func TestVoicevoxStreamingMidStreamAbortTrailerAndRetrySemantics(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("chunked_mid_stream_abort_never_caches_and_never_retries_after_frame0", func(t *testing.T) {
		st, err := store.Open(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close(ctx)

		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/version" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`"0.17.1"`))
				return
			}
			calls.Add(1)
			w.Header().Set("Content-Type", "application/x-opus-le32")
			w.Header().Add("Trailer", "X-VV-Query-Ms, X-VV-Synth-Ms, X-VV-Opus-Ms, X-VV-Audio-Ms")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(encodeLE32Frames(makeDistinctLE32OpusFrames(3)))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			// Simulate voicevox-go post-commit mid-stream failure.
			panic(http.ErrAbortHandler)
		}))
		defer srv.Close()

		gate := NewWakeupGate(srv.URL, nil)
		vv := NewVoicevoxClient(srv.URL, gate, nil)
		router := NewRouter(st, nil, []RouterOption{WithSyncCacheWrites()}, vv)
		defer router.Shutdown(ctx)

		req := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "途中切断テスト", VolumePercent: 100}
		stream, _, err := router.SynthesizeStream(ctx, req)
		if err != nil {
			t.Fatalf("SynthesizeStream: %v", err)
		}
		defer stream.Close()

		// Even if prebuffer succeeds on 2 frames, draining to end MUST observe an error.
		preErr := stream.WaitPrebuffer(ctx, 2)
		var drainedFrames int
		var drainErr error
		if preErr == nil {
			for {
				_, ok, fErr := stream.TryNextFrame()
				if ok {
					drainedFrames++
					continue
				}
				if fErr != nil {
					drainErr = fErr
					break
				}
				time.Sleep(2 * time.Millisecond)
			}
		} else {
			drainErr = preErr
		}
		if drainErr == nil || errors.Is(drainErr, io.EOF) {
			t.Fatalf("expected non-EOF error on mid-stream abort, got preErr=%v drainErr=%v (drained=%d)", preErr, drainErr, drainedFrames)
		}
		// Must NOT retry after frame 0 was emitted!
		if got := calls.Load(); got != 1 {
			t.Fatalf("expected exactly 1 /v1/tts call (no retry after frame 0), got %d", got)
		}
		// Wait for flight goroutine to finalize, then verify audio_cache.db was NOT polluted.
		<-stream.UpstreamDone()
		key, _ := CacheKeyV3(req)
		if cached, cErr := st.GetAudioCache(ctx, key, time.Now()); cErr != nil || cached != nil {
			t.Fatalf("P0-3 regression: truncated stream MUST NOT be cached, got entry=%+v err=%v", cached, cErr)
		}
	})

	t.Run("missing_declared_audio_ms_trailer_rejected_and_not_cached", func(t *testing.T) {
		st, err := store.Open(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close(ctx)

		// Custom RoundTripper simulating a proxy that stripped chunked framing and turned a
		// mid-stream abort into clean EOF while leaving declared Trailer keys empty.
		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/version" {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`"0.17.1"`)),
					Request:    r,
				}, nil
			}
			body := encodeLE32Frames(makeDistinctLE32OpusFrames(2))
			return &http.Response{
				StatusCode: http.StatusOK,
				Header: http.Header{
					"Content-Type": {"application/x-opus-le32"},
					"Trailer":      {"X-VV-Query-Ms, X-VV-Synth-Ms, X-VV-Audio-Ms"},
				},
				Trailer: http.Header{
					"X-Vv-Audio-Ms": nil, // declared, never populated!
				},
				Body:    io.NopCloser(bytes.NewReader(body)),
				Request: r,
			}, nil
		})
		hc := &http.Client{Transport: rt}
		gate := NewWakeupGate("http://127.0.0.1:1", nil, WithWakeupHTTPClient(hc))
		vv := NewVoicevoxClient("http://127.0.0.1:1", gate, nil, WithVoicevoxHTTPClient(hc))
		router := NewRouter(st, nil, []RouterOption{WithSyncCacheWrites()}, vv)
		defer router.Shutdown(ctx)

		req := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "トレーラー欠落", VolumePercent: 100}
		if _, _, err := router.Synthesize(ctx, req); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("expected io.ErrUnexpectedEOF when declared X-VV-Audio-Ms trailer missing, got %v", err)
		}
		key, _ := CacheKeyV3(req)
		if cached, cErr := st.GetAudioCache(ctx, key, time.Now()); cErr != nil || cached != nil {
			t.Fatalf("expected missing-trailer response NOT cached, got entry=%+v err=%v", cached, cErr)
		}
	})

	t.Run("pre_200_503_retries_once_and_empty_200_errors", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/version" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`"0.17.1"`))
				return
			}
			n := calls.Add(1)
			if n == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"code":"worker_draining"}`))
				return
			}
			if n == 2 {
				w.Header().Set("Content-Type", "application/x-opus-le32")
				w.Header().Set("X-VV-Audio-Ms", "60")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(encodeLE32Frames(makeDistinctLE32OpusFrames(3)))
				return
			}
			// 3rd call returns HTTP 200 with 0 frames.
			w.Header().Set("Content-Type", "application/x-opus-le32")
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		gate := NewWakeupGate(srv.URL, nil, WithWakeupBackoff(5*time.Millisecond, 10*time.Millisecond, time.Second))
		vv := NewVoicevoxClient(srv.URL, gate, nil)

		var gotFrames int
		if err := vv.SynthesizeStream(ctx, SynthesisRequest{StyleID: 3, Text: "リトライ成功"}, func([]byte) error {
			gotFrames++
			return nil
		}); err != nil || gotFrames != 3 {
			t.Fatalf("expected pre-200 503 retry success with 3 frames, got frames=%d err=%v", gotFrames, err)
		}

		if err := vv.SynthesizeStream(ctx, SynthesisRequest{StyleID: 3, Text: "空ストリーム"}, func([]byte) error {
			return nil
		}); err == nil {
			t.Fatal("expected error for HTTP 200 with 0 frames")
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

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

// 6. Multi-guild singleflight streaming coalescing & independent /skip (-race safe).
func TestRouterStreamingMultiGuildCoalescingAndIndependentSkip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	tel := NewTelemetryCollector(TelemetryCollectorConfig{Store: st})
	slice1Sent := make(chan struct{})
	releaseSlice2 := make(chan struct{})
	allFrames := makeDistinctLE32OpusFrames(10)

	prov := &controlledStreamProvider{
		name: ProviderVoicevox,
		onStream: func(sCtx context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
			for _, f := range allFrames[:5] {
				if err := onFrame(f); err != nil {
					return err
				}
			}
			close(slice1Sent)
			select {
			case <-releaseSlice2:
			case <-sCtx.Done():
				return sCtx.Err()
			}
			for _, f := range allFrames[5:] {
				if err := onFrame(f); err != nil {
					return err
				}
			}
			return nil
		},
	}

	router := NewRouter(st, nil, []RouterOption{WithRouterTelemetry(tel), WithSyncCacheWrites()}, prov)
	defer router.Shutdown(ctx)

	req := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "マルチギルド合流ストリーミング", VolumePercent: 100}

	ctxA, cancelA := context.WithCancel(WithTelemetryGuildID(ctx, "g-a"))
	streamA, hitA, err := router.SynthesizeStream(ctxA, req)
	if err != nil || hitA {
		t.Fatalf("guild A SynthesizeStream: hit=%v err=%v", hitA, err)
	}
	<-slice1Sent
	if err := streamA.WaitPrebuffer(ctxA, 5); err != nil {
		t.Fatalf("guild A WaitPrebuffer: %v", err)
	}

	// Guild B joins the SAME live flight mid-stream and immediately sees frames 0..4!
	ctxB := WithTelemetryGuildID(ctx, "g-b")
	streamB, hitB, err := router.SynthesizeStream(ctxB, req)
	if err != nil || !hitB {
		t.Fatalf("guild B SynthesizeStream expected coalesced hit=true, got hit=%v err=%v", hitB, err)
	}
	if err := streamB.WaitPrebuffer(ctxB, 5); err != nil {
		t.Fatalf("guild B WaitPrebuffer: %v", err)
	}

	// Guild A skips mid-stream! Upstream must stay alive for Guild B.
	cancelA()
	streamA.Close()
	time.Sleep(25 * time.Millisecond)

	close(releaseSlice2)
	var gotB [][]byte
	for {
		fr, ok, fErr := streamB.TryNextFrame()
		if ok {
			gotB = append(gotB, append([]byte(nil), fr...))
			continue
		}
		if errors.Is(fErr, io.EOF) {
			break
		}
		if fErr != nil {
			t.Fatalf("guild B unexpected stream error after guild A skip: %v", fErr)
		}
		time.Sleep(2 * time.Millisecond)
	}
	streamB.Close()

	if prov.calls.Load() != 1 {
		t.Fatalf("expected exactly 1 backend streaming call across guilds A & B, got %d", prov.calls.Load())
	}
	if len(gotB) != len(allFrames) {
		t.Fatalf("guild B got %d frames, want %d", len(gotB), len(allFrames))
	}
	for i := range allFrames {
		if !bytes.Equal(gotB[i], allFrames[i]) {
			t.Fatalf("guild B frame %d mismatch: got %x want %x", i, gotB[i], allFrames[i])
		}
	}

	snap, err := tel.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snap.CurrentWindow.Errors != 0 {
		t.Fatalf("expected 0 telemetry errors, got %+v", snap.CurrentWindow)
	}
	if vv := snap.CurrentWindow.Providers[ProviderVoicevox]; vv.Requests != 2 || vv.CacheHits != 1 {
		t.Fatalf("expected Requests=2 CacheHits=1 across coalesced streaming guilds, got %+v", vv)
	}
}

// 7. P2-1 & P2-5: Hybrid VolumePercent != 100 (<=24 runes canonical cache+rescale, >24 runes direct stream) + privacy-safe slow log.
func TestRouterStreamingHybridVolumeAndPrivacySafeSlowLog(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	var (
		mu       sync.Mutex
		seenReqs []SynthesisRequest
		logBuf   bytes.Buffer
	)
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	rescaler := &mockOpusRescaler{}

	prov := &controlledStreamProvider{
		name: ProviderVoicevox,
		onStream: func(sCtx context.Context, req SynthesisRequest, onFrame func([]byte) error) error {
			mu.Lock()
			seenReqs = append(seenReqs, req)
			mu.Unlock()
			if sink := metricsSinkFromContext(sCtx); sink != nil {
				sink.LoadMs = 15
				sink.QueryMs = 10
				sink.SynthMs = 200
				sink.OpusMs = 5
				sink.AudioMs = 2000
				sink.SlotHitKnown = true
				sink.SlotHit = true
			}
			for _, f := range makeDistinctLE32OpusFrames(4) {
				if err := onFrame(f); err != nil {
					return err
				}
			}
			return nil
		},
	}

	var clockNow atomic.Int64
	clockNow.Store(time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC).UnixNano())
	clock := func() time.Time { return time.Unix(0, clockNow.Load()) }

	router := NewRouter(st, logger, []RouterOption{
		WithRouterOpusRescaler(rescaler),
		WithSyncCacheWrites(),
		WithRouterClock(clock),
	}, prov)
	defer router.Shutdown(ctx)

	// Non-100% streaming miss streams directly at vol80 (low TTFB, 0 rescaler calls)
	// AND persists under the exact-volume cache key for instant repeat hits.
	shortReq := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "おはよう", VolumePercent: 80}
	s1, hit1, err := router.SynthesizeStream(ctx, shortReq)
	if err != nil || hit1 {
		t.Fatalf("short vol80 stream: hit=%v err=%v", hit1, err)
	}
	if err := s1.WaitPrebuffer(ctx, 1); err != nil {
		t.Fatalf("short WaitPrebuffer: %v", err)
	}
	<-s1.UpstreamDone()
	s1.Close()

	mu.Lock()
	if len(seenReqs) != 1 || seenReqs[0].VolumePercent != 80 {
		mu.Unlock()
		t.Fatalf("expected vol80 miss to stream directly at vol80, got %+v", seenReqs)
	}
	mu.Unlock()
	rescaler.mu.Lock()
	rescaleCalls1 := len(rescaler.ratios)
	rescaler.mu.Unlock()
	if rescaleCalls1 != 0 {
		t.Fatalf("expected 0 rescaler calls on direct vol80 miss, got %d", rescaleCalls1)
	}
	// Repeat request hits exact-volume cache without invoking provider or rescaler.
	s1Hit, hit1Repeat, err := router.SynthesizeStream(ctx, shortReq)
	if err != nil || !hit1Repeat {
		t.Fatalf("expected repeat vol80 exact-volume cache hit, got hit=%v err=%v", hit1Repeat, err)
	}
	s1Hit.Close()

	// Pre-populated canonical vol100 entry is still reused via fast rescale for vol80 guilds.
	canonReq := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "こんにちは", VolumePercent: 100}
	sCanon, hitCanon, err := router.SynthesizeStream(ctx, canonReq)
	if err != nil || hitCanon {
		t.Fatalf("canonical vol100 seed failed: hit=%v err=%v", hitCanon, err)
	}
	<-sCanon.UpstreamDone()
	sCanon.Close()

	canonVol80 := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "こんにちは", VolumePercent: 80}
	sCanonHit, hitCanonVol80, err := router.SynthesizeStream(ctx, canonVol80)
	if err != nil || !hitCanonVol80 {
		t.Fatalf("expected cross-guild canonical vol100 cache hit for vol80, got hit=%v err=%v", hitCanonVol80, err)
	}
	sCanonHit.Close()
	rescaler.mu.Lock()
	rescaleCallsAfterCanon := len(rescaler.ratios)
	rescaler.mu.Unlock()
	if rescaleCallsAfterCanon != 1 {
		t.Fatalf("expected 1 rescaler call on cross-guild canonical hit, got %d", rescaleCallsAfterCanon)
	}

	// Long sentence (> maxCacheableChunkRunes = 70 runes) with VolumePercent=80 -> direct vol80 streaming, 0 extra rescaler calls, not cached!
	secretText := "これは秘密の長い発話本文なのでログに絶対出してはいけない七十一文字以上の非常に長いテスト用メッセージとして音声合成キャッシュ上限を超えることを検証する文章です"
	longReq := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: secretText, VolumePercent: 80}
	s2, hit2, err := router.SynthesizeStream(ctx, longReq)
	if err != nil || hit2 {
		t.Fatalf("long vol80 stream: hit=%v err=%v", hit2, err)
	}
	if err := s2.WaitPrebuffer(ctx, 1); err != nil {
		t.Fatalf("long WaitPrebuffer: %v", err)
	}
	<-s2.UpstreamDone()
	s2.Close()

	mu.Lock()
	if len(seenReqs) != 3 || seenReqs[2].VolumePercent != 80 {
		mu.Unlock()
		t.Fatalf("expected >70-rune vol80 to stream directly at vol80, got %+v", seenReqs)
	}
	mu.Unlock()
	rescaler.mu.Lock()
	rescaleCalls2 := len(rescaler.ratios)
	rescaler.mu.Unlock()
	if rescaleCalls2 != 1 {
		t.Fatalf("expected NO rescaler call for >70-rune direct stream, got %d", rescaleCalls2)
	}
	longKey, _ := CacheKeyV3(longReq)
	if cached, cErr := st.GetAudioCache(ctx, longKey, clock()); cErr != nil || cached != nil {
		t.Fatalf("expected >70-rune direct vol80 stream NOT cached, got entry=%+v err=%v", cached, cErr)
	}

	// Verify slow synthesis log emits on high TTFB without leaking utterance text!
	provSlow := &controlledStreamProvider{
		name: ProviderVoicevox,
		onStream: func(sCtx context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
			// Simulate 3s TTFB before first frames arrive.
			clockNow.Add(int64(3 * time.Second))
			if sink := metricsSinkFromContext(sCtx); sink != nil {
				sink.LoadMs = 1200
				sink.QueryMs = 300
				sink.SynthMs = 1500
				sink.AudioMs = 4000
				sink.SlotHitKnown = true
				sink.SlotHit = false
			}
			for _, f := range makeDistinctLE32OpusFrames(4) {
				if err := onFrame(f); err != nil {
					return err
				}
			}
			return nil
		},
	}
	routerSlow := NewRouter(nil, logger, []RouterOption{WithRouterClock(clock)}, provSlow)
	defer routerSlow.Shutdown(ctx)

	s3, _, err := routerSlow.SynthesizeStream(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: secretText, VolumePercent: 100})
	if err != nil {
		t.Fatalf("slow stream: %v", err)
	}
	if err := s3.WaitPrebuffer(ctx, 1); err != nil {
		t.Fatalf("slow WaitPrebuffer: %v", err)
	}
	<-s3.UpstreamDone()
	s3.Close()

	logged := logBuf.String()
	if !strings.Contains(logged, "slow tts synthesis") {
		t.Fatalf("expected slow tts synthesis warning log, got: %q", logged)
	}
	if strings.Contains(logged, secretText) || strings.Contains(logged, "秘密") {
		t.Fatalf("PRIVACY VIOLATION: utterance text leaked into slow synthesis log: %s", logged)
	}
	var entry map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(logged)), &entry); err != nil {
		t.Fatalf("expected valid JSON slow log: %v (%q)", err, logged)
	}
	if _, ok := entry["ttfb_ms"]; !ok {
		t.Fatalf("expected ttfb_ms attribute in slow log: %+v", entry)
	}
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

// 8. P1-4: Verify monotonic BaseIdleTTL across all residency tiers and RecentVVMWindow > BaseIdleTTL + IdleExitTTL.
func TestResidencyMonotonicTTLsAndWindowInvariant(t *testing.T) {
	t.Parallel()
	rc := NewResidencyController(ResidencyControllerConfig{
		BaseMaxRSSMB:     DefaultVoicevoxMaxRSSMB,
		CgroupLimitBytes: 4 << 30,
		ParentReserveMB:  512,
	})
	defer rc.Close()

	sleepPolicy := rc.CurrentPolicy()
	rc.OnSessionsChanged(1)
	ecoPolicy := rc.CurrentPolicy()
	rc.OnSessionsChanged(3)
	warmPolicy := rc.CurrentPolicy()
	rc.OnSessionsChanged(8)
	scalePolicy := rc.CurrentPolicy()

	if !(sleepPolicy.BaseIdleTTLSeconds <= ecoPolicy.BaseIdleTTLSeconds &&
		ecoPolicy.BaseIdleTTLSeconds <= warmPolicy.BaseIdleTTLSeconds &&
		warmPolicy.BaseIdleTTLSeconds <= scalePolicy.BaseIdleTTLSeconds) {
		t.Fatalf("BaseIdleTTL must be monotonically non-decreasing across tiers: sleep=%.0f eco=%.0f warm=%.0f scale=%.0f",
			sleepPolicy.BaseIdleTTLSeconds, ecoPolicy.BaseIdleTTLSeconds, warmPolicy.BaseIdleTTLSeconds, scalePolicy.BaseIdleTTLSeconds)
	}
	if !(sleepPolicy.MaxSlots <= ecoPolicy.MaxSlots &&
		ecoPolicy.MaxSlots <= warmPolicy.MaxSlots &&
		warmPolicy.MaxSlots <= scalePolicy.MaxSlots) {
		t.Fatalf("MaxSlots must be monotonically non-decreasing across tiers: sleep=%d eco=%d warm=%d scale=%d",
			sleepPolicy.MaxSlots, ecoPolicy.MaxSlots, warmPolicy.MaxSlots, scalePolicy.MaxSlots)
	}
	if !(sleepPolicy.MaxRSSMB <= ecoPolicy.MaxRSSMB &&
		ecoPolicy.MaxRSSMB <= warmPolicy.MaxRSSMB &&
		warmPolicy.MaxRSSMB <= scalePolicy.MaxRSSMB) {
		t.Fatalf("MaxRSSMB must be monotonically non-decreasing across tiers: sleep=%d eco=%d warm=%d scale=%d",
			sleepPolicy.MaxRSSMB, ecoPolicy.MaxRSSMB, warmPolicy.MaxRSSMB, scalePolicy.MaxRSSMB)
	}
	if ecoPolicy.MaxSlots != DefaultVoicevoxMaxSlots {
		t.Fatalf("expected TierEco initial MaxSlots=%d, got %d", DefaultVoicevoxMaxSlots, ecoPolicy.MaxSlots)
	}
	minWindow := DefaultVoicevoxBaseIdleTTL + DefaultVoicevoxIdleTTL
	if DefaultRecentVVMWindow <= minWindow {
		t.Fatalf("DefaultRecentVVMWindow (%s) must exceed BaseIdleTTL+IdleExitTTL (%s)", DefaultRecentVVMWindow, minWindow)
	}
}

func TestVoicevoxAdaptivePrebufferViaFirstSliceHeaderAndConcurrency(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	runCase := func(t *testing.T, headerVal string, simulateConcurrent bool, wantTarget int) {
		t.Helper()
		frames70 := makeDistinctLE32OpusFrames(70)
		// Batch 1 = 24 frames, Batch 2 = 24 frames (cum 48), Batch 3 = 17 frames (cum 65), Batch 4 = 5 frames (cum 70).
		allowBatch2 := make(chan struct{})
		allowBatch3 := make(chan struct{})
		allowBatch4 := make(chan struct{})
		batch1Sent := make(chan struct{})
		batch2Sent := make(chan struct{})

		writeFrames := func(w http.ResponseWriter, fl http.Flusher, batch [][]byte) {
			var lenBuf [4]byte
			for _, pkt := range batch {
				binary.LittleEndian.PutUint32(lenBuf[:], uint32(len(pkt)))
				_, _ = w.Write(lenBuf[:])
				_, _ = w.Write(pkt)
			}
			fl.Flush()
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/x-opus-le32")
			w.Header().Set("Trailer", "X-VV-Audio-Ms")
			if headerVal != "" {
				w.Header().Set("X-VV-First-Slice-Synth-Ms", headerVal)
			}
			w.WriteHeader(http.StatusOK)
			fl := w.(http.Flusher)

			writeFrames(w, fl, frames70[:24])
			close(batch1Sent)

			<-allowBatch2
			writeFrames(w, fl, frames70[24:48])
			close(batch2Sent)

			<-allowBatch3
			writeFrames(w, fl, frames70[48:65])

			<-allowBatch4
			writeFrames(w, fl, frames70[65:])
			w.Header().Set("X-VV-Audio-Ms", "1400")
		}))
		defer srv.Close()

		vv := NewVoicevoxClient(srv.URL, nil, nil, WithVoicevoxMaxConcurrency(2))
		var endExtra func()
		if simulateConcurrent {
			endExtra = vv.activity.begin(vv.nowFn, false)
			defer endExtra()
		}

		router := NewRouter(nil, nil, nil, vv)
		defer router.Shutdown(ctx)

		stream, hit, err := router.SynthesizeStream(ctx, SynthesisRequest{
			Provider:      ProviderVoicevox,
			StyleID:       3,
			Text:          "動的プリバッファ検証",
			SpeedScale:    1.0,
			VolumePercent: 100,
		})
		if err != nil || hit {
			t.Fatalf("SynthesizeStream: hit=%v err=%v", hit, err)
		}
		defer stream.Close()

		waitDone := make(chan error, 1)
		go func() {
			waitDone <- stream.WaitPrebuffer(ctx, streamPrebufferFrames)
		}()

		<-batch1Sent
		if wantTarget == 24 {
			select {
			case err := <-waitDone:
				if err != nil {
					t.Fatalf("WaitPrebuffer failed at 24 frames: %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("expected WaitPrebuffer to commit at 24 frames")
			}
			close(allowBatch2)
			close(allowBatch3)
			close(allowBatch4)
			<-stream.UpstreamDone()
			return
		}

		// Must NOT commit at 24 frames when target is 48 or 65.
		select {
		case err := <-waitDone:
			t.Fatalf("WaitPrebuffer committed prematurely at 24 frames (want %d): err=%v", wantTarget, err)
		case <-time.After(60 * time.Millisecond):
		}

		close(allowBatch2)
		<-batch2Sent
		if wantTarget == 48 {
			select {
			case err := <-waitDone:
				if err != nil {
					t.Fatalf("WaitPrebuffer failed at 48 frames: %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("expected WaitPrebuffer to commit at 48 frames")
			}
			close(allowBatch3)
			close(allowBatch4)
			<-stream.UpstreamDone()
			return
		}

		// Must NOT commit at 48 frames when header is absent (fallback 65).
		select {
		case err := <-waitDone:
			t.Fatalf("WaitPrebuffer committed prematurely at 48 frames (want 65): err=%v", err)
		case <-time.After(60 * time.Millisecond):
		}

		close(allowBatch3)
		select {
		case err := <-waitDone:
			if err != nil {
				t.Fatalf("WaitPrebuffer failed at 65 frames: %v", err)
			}
		case <-time.After(time.Second):
			t.Fatal("expected WaitPrebuffer to commit at 65 frames")
		}
		close(allowBatch4)
		<-stream.UpstreamDone()
	}

	t.Run("fast_single_24", func(t *testing.T) { runCase(t, "180", false, 24) })
	t.Run("slow_slice_48", func(t *testing.T) { runCase(t, "420", false, 48) })
	t.Run("concurrent_inflight_48", func(t *testing.T) { runCase(t, "180", true, 48) })
	t.Run("missing_header_fallback_65", func(t *testing.T) { runCase(t, "", false, 65) })
}

// 9. Neon XHigh audit regressions: C1 (AfterFunc race), H1 (non-100% volume pre-commit drain),
// H2 (default RPC timeout), H3 (follower guild audio_ms & mid-stream error), M1 (3-index slice cap),
// M3 (no Chunk 1 prefetch on Chunk 0 upstream error), M4 (partial SynthMs subtracts SemWait/Spawn),
// L1 (Open JTalk 2s prefetch lead), L2 (0ms TTFB), L4 (buffered missing trailer).
func TestStreamingAuditRegressions(t *testing.T) {
	t.Parallel()
	t.Run("C1_afterfunc_concurrent_cancel_and_close_race_free", func(t *testing.T) {
		r := NewRouter(nil, nil, nil)
		defer r.Shutdown(context.Background())

		for i := range 64 {
			ctx, cancel := context.WithCancel(context.Background())
			f := newStreamFlight(context.Background(), func() {}, 10, time.Now(), time.Now)
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				cancel()
			}()
			var st OpusStream
			if i%2 == 0 {
				st = newFlightStreamReader(r, ctx, "k", f, nil)
			} else {
				st = newRescaledFlightStream(r, ctx, resolvedRoute{flightKey: "k", start: time.Now()}, f, false)
			}
			st.Close()
			wg.Wait()
		}
	})

	t.Run("H1_non100_volume_pre_commit_drain_cancels_and_requeues", func(t *testing.T) {
		ctx := context.Background()
		synthStarted := make(chan struct{})
		synthCanceled := make(chan struct{})

		prov := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(sCtx context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
				close(synthStarted)
				<-sCtx.Done()
				close(synthCanceled)
				return sCtx.Err()
			},
		}

		// Verify BOTH rescaledFlightStream (non-streaming provider + batch rescaler) AND
		// streamingRescaleStream (streaming provider + streaming rescaler) cancel and requeue cleanly.
		runDrainCase := func(t *testing.T, guildID snowflake.ID, prov SpeechProvider, rescaler OpusRescaler) {
			t.Helper()
			tSt, err := store.Open(ctx, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer tSt.Close(ctx)
			tTel := NewTelemetryCollector(TelemetryCollectorConfig{Store: tSt})
			router := NewRouter(tSt, nil, []RouterOption{
				WithRouterTelemetry(tTel),
				WithRouterOpusRescaler(rescaler),
			}, prov)
			defer router.Shutdown(ctx)

			p := NewPipeline(router, nil)
			p.silenceFn = func() time.Duration { return 0 }
			p.drainTailFn = func() time.Duration { return 0 }

			conn := &handoffFakeVoiceConn{}
			mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn { return conn }}
			p.SetVoiceManager(mgr, snowflake.ID(999))

			ready := make(chan error, 1)
			_ = p.Join(ctx, guildID, guildID+1, guildID+2, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err })
			<-ready

			_, _ = p.EnqueueTextWithMessageID(guildID, guildID+2, 8601, "おはよう", SynthesisRequest{
				Provider:      prov.Name(),
				StyleID:       3,
				VoiceID:       "mio",
				VolumePercent: 80,
			}, nil, 90, true)
			<-synthStarted

			p.BeginDrain()
			select {
			case <-synthCanceled:
			case <-time.After(time.Second):
				t.Fatal("H1 regression: BeginDrain did not cancel non-100% synthesis")
			}

			wCtx, wCancel := context.WithTimeout(ctx, 2*time.Second)
			defer wCancel()
			if err := p.WaitDrain(wCtx); err != nil {
				t.Fatalf("WaitDrain: %v", err)
			}

			snaps := p.SnapshotForHandoff()
			if len(snaps) != 1 || len(snaps[0].PendingUtterances) != 1 || snaps[0].PendingUtterances[0].MessageID != 8601 {
				t.Fatalf("expected unstarted vol80 task requeued for handoff, got %+v", snaps)
			}
			telSnap, err := tTel.Snapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if telSnap.CurrentWindow.Errors != 0 {
				t.Fatalf("expected 0 telemetry errors on pre-commit vol80 drain, got %+v", telSnap.CurrentWindow)
			}
			p.ShutdownForHandoff(ctx)
		}

		// Case A: streamingRescaleStream (VOICEVOX streaming provider + StreamingOpusRescaler).
		sResc := &mockStreamingOpusRescaler{}
		runDrainCase(t, snowflake.ID(760), prov, sResc)
		if open := sResc.openHandles.Load(); open != 0 {
			t.Fatalf("H1 regression: streamingRescaleStream leaked rescaler handle on BeginDrain: open=%d", open)
		}

		// Case B: rescaledFlightStream (Chibi non-streaming provider + batch rescaler).
		synthStarted = make(chan struct{})
		synthCanceled = make(chan struct{})
		rawProv := &callbackProvider{
			name: ProviderChibi,
			fn: func(sCtx context.Context, _ SynthesisRequest) ([]byte, error) {
				close(synthStarted)
				<-sCtx.Done()
				close(synthCanceled)
				return nil, sCtx.Err()
			},
		}
		runDrainCase(t, snowflake.ID(770), rawProv, &mockOpusRescaler{})
	})

	t.Run("H2_default_timeout_and_fallback_direct_deadline", func(t *testing.T) {
		ctx, cancel := withDefaultTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("expected withDefaultTimeout to attach deadline to deadline-less ctx")
		}
		shortParent, shortCancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer shortCancel()
		pDeadline, _ := shortParent.Deadline()
		derived, dCancel := withDefaultTimeout(shortParent, 5*time.Second)
		defer dCancel()
		dDeadline, _ := derived.Deadline()
		if !dDeadline.Equal(pDeadline) {
			t.Fatalf("expected shorter caller deadline preserved: got %v want %v", dDeadline, pDeadline)
		}

		// Verify rescaleOrFallbackDirect passes a deadlined context to SynthesizeRaw.
		var sawDeadline atomic.Bool
		prov := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(sCtx context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
				if _, ok := sCtx.Deadline(); ok {
					sawDeadline.Store(true)
				}
				return onFrame([]byte{0x01, 0x02})
			},
		}
		failingRescaler := &mockOpusRescaler{err: errors.New("decode failure")}
		router := NewRouter(nil, nil, []RouterOption{WithRouterOpusRescaler(failingRescaler)}, prov)
		defer router.Shutdown(context.Background())

		route := resolvedRoute{
			norm:     SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "テスト", VolumePercent: 80},
			provider: prov,
		}
		blob := encodeLE32Frames(makeDistinctLE32OpusFrames(2))
		if _, _, err := router.rescaleOrFallbackDirect(context.Background(), route, blob, false); err != nil {
			t.Fatalf("rescaleOrFallbackDirect: %v", err)
		}
		if !sawDeadline.Load() {
			t.Fatal("H2 regression: rescaleOrFallbackDirect called SynthesizeRaw without a deadline")
		}
	})

	t.Run("H3_follower_guild_audio_ms_and_midstream_error_accuracy", func(t *testing.T) {
		ctx := context.Background()
		st, err := store.Open(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close(ctx)

		now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
		clock := func() time.Time { return now }
		tel := NewTelemetryCollector(TelemetryCollectorConfig{Store: st, Now: clock})

		// Sub-case A: Clean completion records follower GuildUsageDaily.AudioMsSum > 0.
		slice1 := make(chan struct{})
		release2 := make(chan struct{})
		provOK := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(sCtx context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
				for _, f := range makeDistinctLE32OpusFrames(4) {
					if err := onFrame(f); err != nil {
						return err
					}
				}
				close(slice1)
				<-release2
				for _, f := range makeDistinctLE32OpusFrames(6) {
					if err := onFrame(f); err != nil {
						return err
					}
				}
				return nil
			},
		}
		routerOK := NewRouter(st, nil, []RouterOption{WithRouterTelemetry(tel), WithRouterClock(clock)}, provOK)
		defer routerOK.Shutdown(ctx)

		reqOK := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "フォロワー成功計測", VolumePercent: 100}
		sA, _, err := routerOK.SynthesizeStream(WithTelemetryGuildID(ctx, "g-lead"), reqOK)
		if err != nil {
			t.Fatal(err)
		}
		<-slice1
		sB, hitB, err := routerOK.SynthesizeStream(WithTelemetryGuildID(ctx, "g-follow"), reqOK)
		if err != nil || !hitB {
			t.Fatalf("expected follower join hitB=true, got hit=%v err=%v", hitB, err)
		}
		if err := sB.WaitPrebuffer(ctx, 4); err != nil {
			t.Fatalf("follower WaitPrebuffer: %v", err)
		}
		close(release2)
		for {
			_, ok, fErr := sB.TryNextFrame()
			if ok {
				continue
			}
			if errors.Is(fErr, io.EOF) {
				break
			}
			if fErr != nil {
				t.Fatalf("follower unexpected err: %v", fErr)
			}
			time.Sleep(2 * time.Millisecond)
		}
		sA.Close()
		sB.Close()

		if err := tel.FlushWindow(ctx); err != nil {
			t.Fatal(err)
		}
		rows, err := st.QueryGuildUsageSince(ctx, "2026-12-25")
		if err != nil {
			t.Fatal(err)
		}
		var followAudioMs int64
		for _, row := range rows {
			if row.GuildID == "g-follow" {
				followAudioMs = row.AudioMsSum
			}
		}
		if followAudioMs != 10*opusFrameDurationMs {
			t.Fatalf("H3 regression: follower GuildUsageDaily.AudioMsSum=%d, want %d", followAudioMs, 10*opusFrameDurationMs)
		}

		// Sub-case B: Mid-stream error after follower WaitPrebuffer must record Errors=1, CacheHits=0 (NOT CacheHits=1).
		telErr := NewTelemetryCollector(TelemetryCollectorConfig{Store: st, Now: clock})
		failSlice1 := make(chan struct{})
		triggerFail := make(chan struct{})
		provFail := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(_ context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
				for _, f := range makeDistinctLE32OpusFrames(4) {
					if err := onFrame(f); err != nil {
						return err
					}
				}
				close(failSlice1)
				<-triggerFail
				return io.ErrUnexpectedEOF
			},
		}
		routerFail := NewRouter(nil, nil, []RouterOption{WithRouterTelemetry(telErr), WithRouterClock(clock)}, provFail)
		defer routerFail.Shutdown(ctx)

		reqFail := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "フォロワー途中失敗", VolumePercent: 100}
		fA, _, err := routerFail.SynthesizeStream(WithTelemetryGuildID(ctx, "g-lead2"), reqFail)
		if err != nil {
			t.Fatal(err)
		}
		<-failSlice1
		fB, hitB2, err := routerFail.SynthesizeStream(WithTelemetryGuildID(ctx, "g-follow2"), reqFail)
		if err != nil || !hitB2 {
			t.Fatalf("expected follower join, got hit=%v err=%v", hitB2, err)
		}
		if err := fB.WaitPrebuffer(ctx, 4); err != nil {
			t.Fatalf("follower WaitPrebuffer: %v", err)
		}
		close(triggerFail)
		var gotErr error
		for {
			_, ok, fErr := fB.TryNextFrame()
			if ok {
				continue
			}
			if fErr != nil {
				gotErr = fErr
				break
			}
			time.Sleep(2 * time.Millisecond)
		}
		fA.Close()
		fB.Close()
		if !errors.Is(gotErr, io.ErrUnexpectedEOF) {
			t.Fatalf("expected io.ErrUnexpectedEOF on follower drain, got %v", gotErr)
		}
		snap, err := telErr.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		vv := snap.CurrentWindow.Providers[ProviderVoicevox]
		if vv.Errors != 2 || vv.CacheHits != 0 {
			t.Fatalf("H3 regression: expected leader+follower Errors=2 CacheHits=0 on mid-stream failure, got %+v", vv)
		}
	})

	t.Run("M1_try_next_frame_returns_capacity_capped_slices", func(t *testing.T) {
		frames := makeDistinctLE32OpusFrames(3)
		blob := encodeLE32Frames(frames)

		rs := newReadyOpusStream(blob, time.Now())
		fr, ok, err := rs.TryNextFrame()
		if err != nil || !ok || cap(fr) != len(fr) {
			t.Fatalf("readyOpusStream cap=%d len=%d ok=%v err=%v", cap(fr), len(fr), ok, err)
		}

		f := newStreamFlight(context.Background(), func() {}, 20, time.Now(), time.Now)
		_ = f.appendFrame(frames[0])
		_ = f.appendFrame(frames[1])
		r := NewRouter(nil, nil, nil)
		rd := newFlightStreamReader(r, context.Background(), "cap", f, nil)
		defer rd.Close()
		ffr, ok, err := rd.TryNextFrame()
		if err != nil || !ok || cap(ffr) != len(ffr) {
			t.Fatalf("flightStreamReader cap=%d len=%d ok=%v err=%v", cap(ffr), len(ffr), ok, err)
		}

		utt := newUtteranceOpusProvider(blob)
		ufr, err := utt.ProvideOpusFrame()
		if err != nil || cap(ufr) != len(ufr) {
			t.Fatalf("utteranceOpusProvider cap=%d len=%d err=%v", cap(ufr), len(ufr), err)
		}
	})

	t.Run("M3_chunk0_midstream_error_skips_chunk1_prefetch", func(t *testing.T) {
		ctx := context.Background()
		var chunk1Calls atomic.Int32
		chunk0Prebuffered := make(chan struct{})
		triggerChunk0Err := make(chan struct{})
		prov := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(sCtx context.Context, req SynthesisRequest, onFrame func([]byte) error) error {
				if req.Text == "chunk1" {
					chunk1Calls.Add(1)
					return onFrame([]byte{0x01, 0x02})
				}
				// Emit 8 frames (160ms playback) so chunk0 passes prebuffer (4) and enters waitChunkPlayback
				// with remaining frames still queued while we trigger the mid-stream upstream error.
				for _, fr := range makeDistinctLE32OpusFrames(8) {
					if err := onFrame(fr); err != nil {
						return err
					}
				}
				close(chunk0Prebuffered)
				select {
				case <-triggerChunk0Err:
				case <-sCtx.Done():
					return sCtx.Err()
				}
				return io.ErrUnexpectedEOF
			},
		}
		router := NewRouter(nil, nil, nil, prov)
		defer router.Shutdown(ctx)

		p := NewPipeline(router, nil)
		p.silenceFn = func() time.Duration { return 0 }
		p.prebufferFrames = 4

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
			guildID: 765,
			queue:   NewGuildQueue(MaxGuildQueueSize),
			ctx:     sCtx,
			cancel:  sCancel,
			stream:  sessStream,
		}
		go func() {
			<-chunk0Prebuffered
			for sCtx.Err() == nil && !sessStream.HasUtterance() {
				time.Sleep(2 * time.Millisecond)
			}
			close(triggerChunk0Err)
		}()
		err := p.playOne(sCtx, sess, UtteranceTask{
			Request: SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, VolumePercent: 100},
			Chunks:  []string{"chunk0", "chunk1"},
		})
		if err == nil || !errors.Is(err, io.ErrUnexpectedEOF) || !strings.Contains(err.Error(), "stream playback") {
			t.Fatalf("expected chunk0 stream playback mid-stream error, got %v", err)
		}
		if got := chunk1Calls.Load(); got != 0 {
			t.Fatalf("M3 regression: chunk1 prefetch should NOT run after chunk0 upstream error, got %d calls", got)
		}
	})

	t.Run("M4_partial_synth_ms_subtracts_sem_wait_and_spawn", func(t *testing.T) {
		ctx := context.Background()
		tel := NewTelemetryCollector(TelemetryCollectorConfig{})
		router := NewRouter(nil, nil, []RouterOption{WithRouterTelemetry(tel)})
		defer router.Shutdown(ctx)

		fCtx, fCancel := context.WithCancel(ctx)
		fCancel()
		f := newStreamFlight(fCtx, fCancel, 20, time.Now(), time.Now)
		f.canceledByWaiters.Store(true)
		f.prebufferReached.Store(true)

		sink := &SynthesisMetrics{
			LoadMs:    500,
			SemWaitMs: 300,
			SpawnMs:   400,
			Streamed:  true,
			TTFBKnown: true,
			TTFBMs:    0,
		}
		route := resolvedRoute{
			guildID:  "g-m4",
			synthReq: SynthesisRequest{Provider: ProviderVoicevox},
		}
		router.recordFlightTelemetry(route, f, sink, nil, 10, 1500, io.ErrUnexpectedEOF)
		snap, err := tel.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		vv := snap.CurrentWindow.Providers[ProviderVoicevox]
		// wallMs(1500) - load(500) - semWait(300) - spawn(400) = 300ms
		if vv.Errors != 0 || vv.SynthMsSum != 300 || vv.P50Ms != 10 {
			t.Fatalf("M4/L2 regression: expected Errors=0 SynthMsSum=300 P50Ms=10 (0ms TTFB bucket), got %+v", vv)
		}
	})

	t.Run("L1_L4_openjtalk_prefetch_lead_and_buffered_missing_trailer", func(t *testing.T) {
		if lead := prefetchLeadForChunk(ProviderOpenJTalk, true, strings.Repeat("あ", 90), 1.0); lead != chunkPrefetchLead {
			t.Fatalf("L1 regression: Open JTalk prefetch lead=%s, want %s", lead, chunkPrefetchLead)
		}
		if lead := prefetchLeadForChunk(ProviderChibi, true, strings.Repeat("あ", 90), 1.0); lead <= chunkPrefetchLead {
			t.Fatalf("expected Chibi dynamic prefetch lead > %s for 90 runes, got %s", chunkPrefetchLead, lead)
		}

		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			body := encodeLE32Frames(makeDistinctLE32OpusFrames(2))
			return &http.Response{
				StatusCode: http.StatusOK,
				Header: http.Header{
					"Content-Type": {"application/x-opus-le32"},
					"Trailer":      {"X-VV-Audio-Ms"},
				},
				Trailer: http.Header{"X-Vv-Audio-Ms": nil},
				Body:    io.NopCloser(bytes.NewReader(body)),
				Request: r,
			}, nil
		})
		hc := &http.Client{Transport: rt}
		vv := NewVoicevoxClient("http://127.0.0.1:1", nil, nil, WithVoicevoxHTTPClient(hc))
		if _, err := vv.SynthesizeRaw(context.Background(), SynthesisRequest{StyleID: 3, Text: "テスト"}); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("L4 regression: expected io.ErrUnexpectedEOF from postUDSTTS on missing trailer, got %v", err)
		}
	})
}

type mockStreamingOpusRescaler struct {
	mu              sync.Mutex
	batchCalls24k   int
	batchCalls48k   int
	streamCalls24k  int
	streamCalls48k  int
	openHandles     atomic.Int32
	batchErr        error
	initErr         error
	frameErrOnIndex int // 1-indexed; 0 = no error
	frameErr        error
	flushErr        error
	zeroOutOnIndex  int  // 1-indexed; emits 0 packets (simulates <20ms packet accumulation)
	splitEveryFrame bool // emits 2 packets per input packet
	emitFlushPkt    bool // emits 1 extra packet on Flush
}

type mockFrameRescalerHandle struct {
	parent *mockStreamingOpusRescaler
	tag    byte
	calls  int
	closed atomic.Bool
}

func (m *mockStreamingOpusRescaler) xorLE32(blob []byte, gainRatio float64) ([]byte, error) {
	m.mu.Lock()
	bErr := m.batchErr
	m.mu.Unlock()
	if bErr != nil {
		return nil, bErr
	}
	tag := byte(int(gainRatio * 100))
	out := make([]byte, len(blob))
	copy(out, blob)
	for pos := 0; pos+4 <= len(out); {
		n := int(binary.LittleEndian.Uint32(out[pos : pos+4]))
		pos += 4
		if pos+n > len(out) {
			break
		}
		if n > 0 {
			out[pos] ^= tag
		}
		pos += n
	}
	return out, nil
}

func (m *mockStreamingOpusRescaler) RescaleOpusMono(blob []byte, sampleRate int, gainRatio float64) ([]byte, error) {
	m.mu.Lock()
	if sampleRate == ExpectedSampleRate {
		m.batchCalls48k++
	} else {
		m.batchCalls24k++
	}
	m.mu.Unlock()
	return m.xorLE32(blob, gainRatio)
}

func (m *mockStreamingOpusRescaler) counts() (batch24, batch48, stream24, stream48 int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.batchCalls24k, m.batchCalls48k, m.streamCalls24k, m.streamCalls48k
}

func (m *mockStreamingOpusRescaler) NewFrameRescalerMono(sampleRate int, gainRatio float64) (OpusFrameRescaler, error) {
	m.mu.Lock()
	if sampleRate == ExpectedSampleRate {
		m.streamCalls48k++
	} else {
		m.streamCalls24k++
	}
	initErr := m.initErr
	m.mu.Unlock()
	if initErr != nil {
		return nil, initErr
	}
	m.openHandles.Add(1)
	return &mockFrameRescalerHandle{
		parent: m,
		tag:    byte(int(gainRatio * 100)),
	}, nil
}

func (h *mockFrameRescalerHandle) RescaleFrame(pkt []byte) ([][]byte, error) {
	if h.closed.Load() {
		return nil, errors.New("mock frame rescaler closed")
	}
	h.calls++
	h.parent.mu.Lock()
	errIdx := h.parent.frameErrOnIndex
	errVal := h.parent.frameErr
	zeroIdx := h.parent.zeroOutOnIndex
	split := h.parent.splitEveryFrame
	h.parent.mu.Unlock()
	if errIdx > 0 && h.calls == errIdx {
		return nil, errVal
	}
	if zeroIdx > 0 && h.calls == zeroIdx {
		return nil, nil
	}
	cp := make([]byte, len(pkt))
	copy(cp, pkt)
	if len(cp) > 0 {
		cp[0] ^= h.tag
	}
	if split {
		cp2 := make([]byte, len(cp))
		copy(cp2, cp)
		if len(cp2) > 0 {
			cp2[len(cp2)-1] ^= 0x55
		}
		return [][]byte{cp, cp2}, nil
	}
	return [][]byte{cp}, nil
}

func (h *mockFrameRescalerHandle) Flush() ([]byte, error) {
	if h.closed.Load() {
		return nil, nil
	}
	h.parent.mu.Lock()
	fErr := h.parent.flushErr
	emit := h.parent.emitFlushPkt
	h.parent.mu.Unlock()
	if fErr != nil {
		return nil, fErr
	}
	if !emit {
		return nil, nil
	}
	return []byte{0xFE, h.tag}, nil
}

func (h *mockFrameRescalerHandle) Close() {
	if h.closed.CompareAndSwap(false, true) {
		h.parent.openHandles.Add(-1)
	}
}

func drainOpusStream(t *testing.T, st OpusStream) ([][]byte, error) {
	t.Helper()
	var out [][]byte
	for {
		fr, ok, err := st.TryNextFrame()
		if ok {
			out = append(out, fr)
			continue
		}
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		select {
		case <-st.UpstreamDone():
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func TestRouterStreamingCanonicalVolumeFullSharingAndLowLatency(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("vol75_miss_commits_before_eof_and_shares_vol100_cache_bidirectionally", func(t *testing.T) {
		st, err := store.Open(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close(ctx)

		rescaler := &mockStreamingOpusRescaler{}
		batch1Done := make(chan struct{})
		releaseTail := make(chan struct{})
		var seenReqs []SynthesisRequest
		var mu sync.Mutex
		frames6 := makeDistinctLE32OpusFrames(6)

		prov := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(_ context.Context, req SynthesisRequest, onFrame func([]byte) error) error {
				mu.Lock()
				seenReqs = append(seenReqs, req)
				mu.Unlock()
				for _, f := range frames6[:3] {
					if err := onFrame(f); err != nil {
						return err
					}
				}
				close(batch1Done)
				<-releaseTail
				for _, f := range frames6[3:] {
					if err := onFrame(f); err != nil {
						return err
					}
				}
				return nil
			},
		}

		router := NewRouter(st, nil, []RouterOption{
			WithRouterOpusRescaler(rescaler),
			WithSyncCacheWrites(),
		}, prov)
		defer router.Shutdown(ctx)

		// 1. vol=75% miss synthesizes canonical vol=100% AND commits at 3 frames BEFORE upstream EOF!
		s75, hit75, err := router.SynthesizeStream(ctx, SynthesisRequest{
			Provider: ProviderVoicevox, StyleID: 3, Text: "音量共有ストリーミングテスト", VolumePercent: 75,
		})
		if err != nil || hit75 {
			t.Fatalf("vol75 miss: hit=%v err=%v", hit75, err)
		}
		<-batch1Done
		if err := s75.WaitPrebuffer(ctx, 3); err != nil {
			t.Fatalf("vol75 WaitPrebuffer must commit before upstream EOF: %v", err)
		}
		select {
		case <-s75.UpstreamDone():
			t.Fatal("expected upstream still running when vol75 WaitPrebuffer committed")
		default:
		}
		close(releaseTail)
		got75, err := drainOpusStream(t, s75)
		s75.Close()
		if err != nil || len(got75) != 6 {
			t.Fatalf("vol75 frames=%d err=%v, want 6", len(got75), err)
		}
		if got75[0][0] != (frames6[0][0] ^ 75) {
			t.Fatalf("expected frame 0 rescaled with vol75 tag, got %#x want %#x", got75[0][0], frames6[0][0]^75)
		}
		mu.Lock()
		if len(seenReqs) != 1 || seenReqs[0].VolumePercent != DefaultVolumePercent {
			mu.Unlock()
			t.Fatalf("expected canonical vol100 backend request, got %+v", seenReqs)
		}
		mu.Unlock()

		// 2. Subsequent vol=100% guild gets instant cache hit populated by the vol=75% guild!
		s100, hit100, err := router.SynthesizeStream(ctx, SynthesisRequest{
			Provider: ProviderVoicevox, StyleID: 3, Text: "音量共有ストリーミングテスト", VolumePercent: 100,
		})
		if err != nil || !hit100 {
			t.Fatalf("expected vol100 hit from vol75-populated canonical cache: hit=%v err=%v", hit100, err)
		}
		got100, err := drainOpusStream(t, s100)
		s100.Close()
		if err != nil || len(got100) != 6 || !bytes.Equal(got100[0], frames6[0]) {
			t.Fatalf("vol100 cached playback mismatch: len=%d err=%v", len(got100), err)
		}

		// 3. Subsequent vol=130% guild gets instant batch-rescaled cache hit (0 synth calls, 0 pinned streaming handles)!
		s130, hit130, err := router.SynthesizeStream(ctx, SynthesisRequest{
			Provider: ProviderVoicevox, StyleID: 3, Text: "音量共有ストリーミングテスト", VolumePercent: 130,
		})
		if err != nil || !hit130 {
			t.Fatalf("expected vol130 hit from canonical cache: hit=%v err=%v", hit130, err)
		}
		got130, err := drainOpusStream(t, s130)
		s130.Close()
		if err != nil || len(got130) != 6 || got130[0][0] != (frames6[0][0]^130) {
			t.Fatalf("vol130 cached stream mismatch: len=%d err=%v", len(got130), err)
		}

		b24, _, s24, _ := rescaler.counts()
		if b24 != 1 || s24 != 1 {
			t.Fatalf("expected 1 batch rescale (vol130 cache hit) and 1 streaming rescaler (vol75 miss), got batch=%d stream=%d", b24, s24)
		}
		if open := rescaler.openHandles.Load(); open != 0 {
			t.Fatalf("rescaler handle leak detected: open=%d", open)
		}
		mu.Lock()
		totalSynth := len(seenReqs)
		mu.Unlock()
		if totalSynth != 1 {
			t.Fatalf("expected exactly 1 backend synthesis across vol75/vol100/vol130, got %d", totalSynth)
		}
	})

	t.Run("concurrent_vol75_vol100_vol125_coalesce_single_flight", func(t *testing.T) {
		rescaler := &mockStreamingOpusRescaler{}
		started := make(chan struct{})
		release := make(chan struct{})
		var calls atomic.Int32
		frames4 := makeDistinctLE32OpusFrames(4)

		prov := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(_ context.Context, req SynthesisRequest, onFrame func([]byte) error) error {
				calls.Add(1)
				if req.VolumePercent != DefaultVolumePercent {
					return fmt.Errorf("unexpected non-canonical volume %d", req.VolumePercent)
				}
				for _, f := range frames4[:2] {
					_ = onFrame(f)
				}
				close(started)
				<-release
				for _, f := range frames4[2:] {
					_ = onFrame(f)
				}
				return nil
			},
		}

		router := NewRouter(nil, nil, []RouterOption{WithRouterOpusRescaler(rescaler)}, prov)
		defer router.Shutdown(ctx)

		s75, j75, err := router.SynthesizeStream(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "同時発話", VolumePercent: 75})
		if err != nil || j75 {
			t.Fatalf("leader vol75: joined=%v err=%v", j75, err)
		}
		<-started
		s100, j100, err := router.SynthesizeStream(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "同時発話", VolumePercent: 100})
		if err != nil || !j100 {
			t.Fatalf("follower vol100 expected joined=true, got joined=%v err=%v", j100, err)
		}
		s125, j125, err := router.SynthesizeStream(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "同時発話", VolumePercent: 125})
		if err != nil || !j125 {
			t.Fatalf("follower vol125 expected joined=true, got joined=%v err=%v", j125, err)
		}

		// All 3 commit BEFORE upstream finishes!
		for _, st := range []OpusStream{s75, s100, s125} {
			if err := st.WaitPrebuffer(ctx, 2); err != nil {
				t.Fatalf("WaitPrebuffer failed: %v", err)
			}
		}
		close(release)

		f75, err1 := drainOpusStream(t, s75)
		f100, err2 := drainOpusStream(t, s100)
		f125, err3 := drainOpusStream(t, s125)
		s75.Close()
		s100.Close()
		s125.Close()

		if err1 != nil || err2 != nil || err3 != nil || len(f75) != 4 || len(f100) != 4 || len(f125) != 4 {
			t.Fatalf("unexpected drain results: errs=(%v,%v,%v) lens=(%d,%d,%d)", err1, err2, err3, len(f75), len(f100), len(f125))
		}
		if bytes.Equal(f75[0], f100[0]) || bytes.Equal(f125[0], f100[0]) || bytes.Equal(f75[0], f125[0]) {
			t.Fatal("expected distinct volume outputs across vol75, vol100, and vol125")
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("expected 1 coalesced synthesis across 3 volumes, got %d", got)
		}
		if open := rescaler.openHandles.Load(); open != 0 {
			t.Fatalf("rescaler handle leak detected: open=%d", open)
		}
	})

	t.Run("corrupt_cached_vol100_blob_falls_back_to_direct_synthesis", func(t *testing.T) {
		st, err := store.Open(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close(ctx)

		// Seed a corrupt canonical vol100 entry in audio_cache.db.
		canonReq := NormalizeRequest(SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "破損キャッシュテスト", VolumePercent: 100})
		canonKey, canonHash := CacheKeyV3(canonReq)
		if err := st.PutAudioCache(ctx, store.AudioCacheEntry{
			CacheKey: canonKey,
			Provider: ProviderVoicevox,
			TextHash: canonHash,
			OpusBlob: encodeLE32Frames([][]byte{{0xFF, 0xFF, 0xFF}}),
		}, DefaultTTSCacheMaxBytes); err != nil {
			t.Fatal(err)
		}

		// Batch rescale fails on the corrupt cached blob -> Router must fall back cleanly to direct synthesis!
		rescaler := &mockStreamingOpusRescaler{batchErr: errors.New("corrupt opus payload")}
		var directVol int
		prov := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(_ context.Context, req SynthesisRequest, onFrame func([]byte) error) error {
				directVol = req.VolumePercent
				return onFrame([]byte{0x42, 0x43})
			},
		}
		router := NewRouter(st, nil, []RouterOption{
			WithRouterOpusRescaler(rescaler),
			WithSyncCacheWrites(),
		}, prov)
		defer router.Shutdown(ctx)

		s75, hit75, err := router.SynthesizeStream(ctx, SynthesisRequest{
			Provider: ProviderVoicevox, StyleID: 3, Text: "破損キャッシュテスト", VolumePercent: 75,
		})
		if err != nil || hit75 {
			t.Fatalf("expected fallback miss on corrupt cache hit, got hit=%v err=%v", hit75, err)
		}
		got, err := drainOpusStream(t, s75)
		s75.Close()
		if err != nil || len(got) != 1 || directVol != 75 {
			t.Fatalf("expected direct vol75 fallback playback after corrupt cache, got len=%d vol=%d err=%v", len(got), directVol, err)
		}
		if open := rescaler.openHandles.Load(); open != 0 {
			t.Fatalf("rescaler handle leak: open=%d", open)
		}
	})

	t.Run("midstream_rescale_and_flush_errors_record_follower_and_leader_telemetry", func(t *testing.T) {
		frames3 := makeDistinctLE32OpusFrames(3)

		// 1. Coalesced follower RescaleFrame failure must record Errors=1, CacheHits=0 (NOT false success).
		telF := NewTelemetryCollector(TelemetryCollectorConfig{})
		rescF := &mockStreamingOpusRescaler{frameErrOnIndex: 2, frameErr: errors.New("follower decode err")}
		startedF := make(chan struct{})
		releaseF := make(chan struct{})
		provF := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(_ context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
				_ = onFrame(frames3[0])
				close(startedF)
				<-releaseF
				_ = onFrame(frames3[1])
				_ = onFrame(frames3[2])
				return nil
			},
		}
		routerF := NewRouter(nil, nil, []RouterOption{
			WithRouterTelemetry(telF),
			WithRouterOpusRescaler(rescF),
		}, provF)
		defer routerF.Shutdown(ctx)

		sLead, _, err := routerF.SynthesizeStream(WithTelemetryGuildID(ctx, "1"), SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "テレメトリ検証", VolumePercent: 100})
		if err != nil {
			t.Fatal(err)
		}
		<-startedF
		sFoll, joined, err := routerF.SynthesizeStream(WithTelemetryGuildID(ctx, "2"), SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "テレメトリ検証", VolumePercent: 75})
		if err != nil || !joined {
			t.Fatalf("expected joined follower, got joined=%v err=%v", joined, err)
		}
		close(releaseF)
		if err := sFoll.WaitPrebuffer(ctx, 1); err != nil {
			t.Fatal(err)
		}
		_, fErr := drainOpusStream(t, sFoll)
		sFoll.Close()
		_, _ = drainOpusStream(t, sLead)
		sLead.Close()
		<-sLead.UpstreamDone()
		if fErr == nil {
			t.Fatal("expected follower RescaleFrame error")
		}
		snapF, err := telF.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		vvF := snapF.CurrentWindow.Providers[ProviderVoicevox]
		if vvF.Errors != 1 || vvF.CacheHits != 0 {
			t.Fatalf("H2 regression: follower rescale failure must record Errors=1 CacheHits=0, got %+v", vvF)
		}

		// 2. Coalesced follower Flush() failure must ALSO record Errors=1, CacheHits=0.
		telFl := NewTelemetryCollector(TelemetryCollectorConfig{})
		rescFl := &mockStreamingOpusRescaler{flushErr: errors.New("follower flush err")}
		startedFl := make(chan struct{})
		releaseFl := make(chan struct{})
		provFl := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(_ context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
				_ = onFrame(frames3[0])
				close(startedFl)
				<-releaseFl
				return nil
			},
		}
		routerFl := NewRouter(nil, nil, []RouterOption{
			WithRouterTelemetry(telFl),
			WithRouterOpusRescaler(rescFl),
		}, provFl)
		defer routerFl.Shutdown(ctx)

		sL2, _, _ := routerFl.SynthesizeStream(WithTelemetryGuildID(ctx, "1"), SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "フラッシュ検証", VolumePercent: 100})
		<-startedFl
		sF2, j2, _ := routerFl.SynthesizeStream(WithTelemetryGuildID(ctx, "2"), SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "フラッシュ検証", VolumePercent: 75})
		if !j2 {
			t.Fatal("expected joined=true")
		}
		close(releaseFl)
		_ = sF2.WaitPrebuffer(ctx, 1)
		_, flErr := drainOpusStream(t, sF2)
		sF2.Close()
		_, _ = drainOpusStream(t, sL2)
		sL2.Close()
		<-sL2.UpstreamDone()
		if flErr == nil {
			t.Fatal("expected follower Flush error")
		}
		snapFl, _ := telFl.Snapshot(ctx)
		vvFl := snapFl.CurrentWindow.Providers[ProviderVoicevox]
		if vvFl.Errors != 1 || vvFl.CacheHits != 0 {
			t.Fatalf("H2 regression: follower flush failure must record Errors=1 CacheHits=0, got %+v", vvFl)
		}

		// 3. Sole leader RescaleFrame failure must record Errors=1 (not masked as benign cancel).
		telL := NewTelemetryCollector(TelemetryCollectorConfig{})
		rescL := &mockStreamingOpusRescaler{frameErrOnIndex: 1, frameErr: errors.New("leader decode err")}
		provL := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(_ context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
				for _, f := range frames3 {
					_ = onFrame(f)
				}
				return nil
			},
		}
		routerL := NewRouter(nil, nil, []RouterOption{
			WithRouterTelemetry(telL),
			WithRouterOpusRescaler(rescL),
		}, provL)
		defer routerL.Shutdown(ctx)

		sOnly, _, err := routerL.SynthesizeStream(WithTelemetryGuildID(ctx, "9"), SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "単独リーダー検証", VolumePercent: 75})
		if err != nil {
			t.Fatal(err)
		}
		_ = sOnly.WaitPrebuffer(ctx, 1)
		_, lErr := drainOpusStream(t, sOnly)
		sOnly.Close()
		<-sOnly.UpstreamDone()
		if lErr == nil {
			t.Fatal("expected leader RescaleFrame error")
		}
		snapL, _ := telL.Snapshot(ctx)
		vvL := snapL.CurrentWindow.Providers[ProviderVoicevox]
		if vvL.Errors != 1 {
			t.Fatalf("H2 regression: sole leader rescale failure must record Errors=1, got %+v", vvL)
		}
		if rescF.openHandles.Load() != 0 || rescFl.openHandles.Load() != 0 || rescL.openHandles.Load() != 0 {
			t.Fatal("rescaler handle leak after rescale/flush errors")
		}
	})

	t.Run("nonstreaming_openjtalk_and_boosted_vol75_behavior", func(t *testing.T) {
		st, err := store.Open(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close(ctx)

		rescaler := &mockStreamingOpusRescaler{}
		ojtProv := &blockingRawProvider{name: ProviderOpenJTalk}
		var vvReqs []SynthesisRequest
		var vvMu sync.Mutex
		vvProv := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(_ context.Context, req SynthesisRequest, onFrame func([]byte) error) error {
				vvMu.Lock()
				vvReqs = append(vvReqs, req)
				vvMu.Unlock()
				return onFrame([]byte{0x09, 0x0A})
			},
		}
		router := NewRouter(st, nil, []RouterOption{
			WithRouterOpusRescaler(rescaler),
			WithSyncCacheWrites(),
		}, ojtProv, vvProv)
		defer router.Shutdown(ctx)

		// Open JTalk (!isStreamProv) miss uses rescaledFlightStream (batch rescale, 0 streaming handles pinned).
		sOJT, hitOJT, err := router.SynthesizeStream(ctx, SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal", Text: "おはよう", VolumePercent: 60})
		if err != nil || hitOJT {
			t.Fatalf("ojt vol60 miss: hit=%v err=%v", hitOJT, err)
		}
		if err := sOJT.WaitPrebuffer(ctx, 1); err != nil {
			t.Fatalf("ojt WaitPrebuffer: %v", err)
		}
		gotOJT, err := drainOpusStream(t, sOJT)
		sOJT.Close()
		if err != nil || len(gotOJT) == 0 {
			t.Fatalf("ojt drain: len=%d err=%v", len(gotOJT), err)
		}
		_, b48, _, s48 := rescaler.counts()
		if b48 != 1 || s48 != 0 {
			t.Fatalf("M1: expected Open JTalk non-streaming miss to use batch rescale (1) and 0 streaming handles, got batch=%d stream=%d", b48, s48)
		}

		// Boosted >=21 runes + vol=75% bypasses canonical cache and streams directly without pinning rescaler.
		boostText := "これはバースト加速が適用される二十一文字以上の発話テスト文章です"
		sBoost, hitBoost, err := router.SynthesizeStream(ctx, SynthesisRequest{
			Provider: ProviderVoicevox, StyleID: 3, Text: boostText, VolumePercent: 75, SpeedBoostMultiplier: 1.3,
		})
		if err != nil || hitBoost {
			t.Fatalf("boosted vol75: hit=%v err=%v", hitBoost, err)
		}
		_, err = drainOpusStream(t, sBoost)
		sBoost.Close()
		if err != nil {
			t.Fatalf("boosted drain: %v", err)
		}
		vvMu.Lock()
		if len(vvReqs) != 1 || vvReqs[0].VolumePercent != 75 || vvReqs[0].SpeedScale <= 1.0 {
			vvMu.Unlock()
			t.Fatalf("expected boosted vol75 direct synthesis, got %+v", vvReqs)
		}
		vvMu.Unlock()
		if open := rescaler.openHandles.Load(); open != 0 {
			t.Fatalf("rescaler handle leak: open=%d", open)
		}
	})

	t.Run("underrun_after_zero_output_and_concurrent_close_cancel_race", func(t *testing.T) {
		// 1. Temporary underrun after 0-output RescaleFrame returns (nil, false, nil) without stalling.
		rescaler := &mockStreamingOpusRescaler{zeroOutOnIndex: 1}
		f1Sent := make(chan struct{})
		releaseF2 := make(chan struct{})
		prov := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(_ context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
				_ = onFrame([]byte{0x01, 0x02})
				close(f1Sent)
				<-releaseF2
				return onFrame([]byte{0x03, 0x04})
			},
		}
		router := NewRouter(nil, nil, []RouterOption{WithRouterOpusRescaler(rescaler)}, prov)
		defer router.Shutdown(ctx)

		s, _, err := router.SynthesizeStream(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "アンダーラン", VolumePercent: 75})
		if err != nil {
			t.Fatal(err)
		}
		<-f1Sent
		if err := s.WaitPrebuffer(ctx, 1); err != nil {
			t.Fatal(err)
		}
		// Frame 1 produces 0 output packets -> loops to inner -> inner temporarily empty -> returns (nil, false, nil).
		pkt, ok, err := s.TryNextFrame()
		if ok || err != nil || pkt != nil {
			t.Fatalf("expected temporary underrun (nil, false, nil), got pkt=%v ok=%v err=%v", pkt, ok, err)
		}
		close(releaseF2)
		got, err := drainOpusStream(t, s)
		s.Close()
		if err != nil || len(got) != 1 {
			t.Fatalf("expected 1 frame after release, got len=%d err=%v", len(got), err)
		}

		// 2. Concurrent TryNextFrame + Close + ctx cancel race test under -race (0 leaks).
		rawBlob := encodeLE32Frames(makeDistinctLE32OpusFrames(20))
		raceResc := &mockStreamingOpusRescaler{}
		for range 32 {
			rCtx, rCancel := context.WithCancel(ctx)
			fr, err := raceResc.NewFrameRescalerMono(chibiOpusSampleRate, 0.75)
			if err != nil {
				t.Fatal(err)
			}
			rs := newStreamingRescaleStream(rCtx, newReadyOpusStream(rawBlob, time.Now()), fr, nil, nil)
			var wg sync.WaitGroup
			wg.Add(3)
			go func() {
				defer wg.Done()
				for range 25 {
					_, ok, tErr := rs.TryNextFrame()
					if !ok && tErr != nil {
						return
					}
				}
			}()
			go func() {
				defer wg.Done()
				rCancel()
			}()
			go func() {
				defer wg.Done()
				rs.Close()
			}()
			wg.Wait()
			rs.Close()
		}
		if open := raceResc.openHandles.Load(); open != 0 {
			t.Fatalf("race test leaked rescaler handles: open=%d", open)
		}
	})

	t.Run("rescaler_init_error_falls_back_to_direct_volume_stream", func(t *testing.T) {
		rescaler := &mockStreamingOpusRescaler{initErr: errors.New("decoder alloc failed")}
		var seenVol int
		prov := &controlledStreamProvider{
			name: ProviderVoicevox,
			onStream: func(_ context.Context, req SynthesisRequest, onFrame func([]byte) error) error {
				seenVol = req.VolumePercent
				return onFrame([]byte{0x11, 0x22})
			},
		}
		router := NewRouter(nil, nil, []RouterOption{WithRouterOpusRescaler(rescaler)}, prov)
		defer router.Shutdown(ctx)

		st, hit, err := router.SynthesizeStream(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "フォールバック", VolumePercent: 80})
		if err != nil || hit {
			t.Fatalf("expected direct fallback success: hit=%v err=%v", hit, err)
		}
		frames, err := drainOpusStream(t, st)
		st.Close()
		if err != nil || len(frames) != 1 || seenVol != 80 {
			t.Fatalf("expected direct vol80 fallback (1 frame), got frames=%d vol=%d err=%v", len(frames), seenVol, err)
		}
		if open := rescaler.openHandles.Load(); open != 0 {
			t.Fatalf("rescaler handle leak detected: open=%d", open)
		}
	})

	t.Run("multiframe_flush_and_midstream_rescale_error", func(t *testing.T) {
		// 1. Multi-frame output (2 packets per input packet) + final Flush packet on EOF.
		rescaler := &mockStreamingOpusRescaler{splitEveryFrame: true, emitFlushPkt: true}
		rawBlob := encodeLE32Frames(makeDistinctLE32OpusFrames(3))
		fr, err := rescaler.NewFrameRescalerMono(chibiOpusSampleRate, 0.75)
		if err != nil {
			t.Fatal(err)
		}
		s := newStreamingRescaleStream(ctx, newReadyOpusStream(rawBlob, time.Now()), fr, nil, nil)
		got, err := drainOpusStream(t, s)
		s.Close()
		if err != nil || len(got) != 7 {
			t.Fatalf("expected 3*2+1=7 packets from split+flush, got %d err=%v", len(got), err)
		}
		if got[6][0] != 0xFE {
			t.Fatalf("expected final flush marker 0xFE, got %#x", got[6][0])
		}
		if open := rescaler.openHandles.Load(); open != 0 {
			t.Fatalf("expected handle closed after EOF flush, open=%d", open)
		}

		// 2. Mid-stream RescaleFrame error propagates cleanly and closes handle immediately.
		errRescaler := &mockStreamingOpusRescaler{frameErrOnIndex: 2, frameErr: errors.New("corrupt opus packet")}
		fr2, err := errRescaler.NewFrameRescalerMono(chibiOpusSampleRate, 0.75)
		if err != nil {
			t.Fatal(err)
		}
		s2 := newStreamingRescaleStream(ctx, newReadyOpusStream(rawBlob, time.Now()), fr2, nil, nil)
		got2, err2 := drainOpusStream(t, s2)
		if err2 == nil || !strings.Contains(err2.Error(), "corrupt opus packet") {
			t.Fatalf("expected corrupt opus packet error, got err=%v", err2)
		}
		if len(got2) != 1 {
			t.Fatalf("expected 1 frame emitted before frame 2 error, got %d", len(got2))
		}
		if s2.UpstreamErr() == nil {
			t.Fatal("expected UpstreamErr() to surface rescale error")
		}
		if open := errRescaler.openHandles.Load(); open != 0 {
			t.Fatalf("expected handle closed immediately on mid-stream rescale error, open=%d", open)
		}
		s2.Close()
	})
}

type modeTrackingStreamProvider struct {
	rawCalls    atomic.Int32
	streamCalls atomic.Int32
	blockRaw    chan struct{}
	rawStarted  chan struct{}
	blob        []byte
	frames      [][]byte
}

func (p *modeTrackingStreamProvider) Name() string { return ProviderVoicevox }

func (p *modeTrackingStreamProvider) SynthesizeRaw(ctx context.Context, _ SynthesisRequest) ([]byte, error) {
	p.rawCalls.Add(1)
	if p.rawStarted != nil {
		select {
		case p.rawStarted <- struct{}{}:
		default:
		}
	}
	if p.blockRaw != nil {
		select {
		case <-p.blockRaw:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return p.blob, nil
}

func (p *modeTrackingStreamProvider) SynthesizeStream(_ context.Context, _ SynthesisRequest, onFrame func([]byte) error) error {
	p.streamCalls.Add(1)
	for _, f := range p.frames {
		if err := onFrame(f); err != nil {
			return err
		}
	}
	return nil
}

func TestRouterPreferBufferedAndLongFlightKeySeparation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. CacheKeyV3 must NOT depend on transient PreferBuffered hint.
	baseReq := SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "キャッシュキー同一性テスト", VolumePercent: 100}
	bufReq := baseReq
	bufReq.PreferBuffered = true
	k1, h1 := CacheKeyV3(baseReq)
	k2, h2 := CacheKeyV3(bufReq)
	if k1 != k2 || h1 != h2 {
		t.Fatalf("CacheKeyV3 must ignore PreferBuffered: got (%q,%q) vs (%q,%q)", k1, h1, k2, h2)
	}

	// 2. VoicevoxClient sends stream=false on SynthesizeRaw and stream=true on SynthesizeStream.
	var lastStreamFlag atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/version" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`"0.17.1"`))
			return
		}
		var payload v1TTSRequest
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if payload.Stream {
			lastStreamFlag.Store(1)
		} else {
			lastStreamFlag.Store(0)
		}
		w.Header().Set("Content-Type", "application/x-opus-le32")
		_, _ = w.Write(encodeLE32Frames(makeDistinctLE32OpusFrames(2)))
	}))
	defer srv.Close()

	gate := NewWakeupGate(srv.URL, nil)
	vv := NewVoicevoxClient(srv.URL, gate, nil)
	rVV := NewRouter(nil, nil, nil, vv)
	defer rVV.Shutdown(ctx)

	if blob, _, err := rVV.Synthesize(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "シングルパス", VolumePercent: 100, PreferBuffered: true}); err != nil || len(blob) == 0 {
		t.Fatalf("PreferBuffered Synthesize failed: len=%d err=%v", len(blob), err)
	}
	if lastStreamFlag.Load() != 0 {
		t.Fatalf("expected stream=false for PreferBuffered=true, got stream=true")
	}
	st, _, err := rVV.SynthesizeStream(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: "ストリーミング", VolumePercent: 100, PreferBuffered: false})
	if err != nil {
		t.Fatalf("SynthesizeStream failed: %v", err)
	}
	_, _ = drainOpusStream(t, st)
	st.Close()
	if lastStreamFlag.Load() != 1 {
		t.Fatalf("expected stream=true for PreferBuffered=false, got stream=false")
	}

	// 3. Long (>20 runes) PreferBuffered flight must NOT block a concurrent stream=true Discord request on the same text (H2).
	frames := makeDistinctLE32OpusFrames(3)
	prov := &modeTrackingStreamProvider{
		blockRaw:   make(chan struct{}),
		rawStarted: make(chan struct{}, 1),
		blob:       encodeLE32Frames(frames),
		frames:     frames,
	}
	router := NewRouter(nil, nil, nil, prov)
	defer router.Shutdown(ctx)

	longText := "これは二十文字を超える長めの日本語テスト文章です、分離確認用"
	bufDone := make(chan error, 1)
	go func() {
		_, _, err := router.Synthesize(ctx, SynthesisRequest{
			Provider:       ProviderVoicevox,
			StyleID:        3,
			Text:           longText,
			VolumePercent:  100,
			PreferBuffered: true,
		})
		bufDone <- err
	}()
	select {
	case <-prov.rawStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for PreferBuffered SynthesizeRaw flight to start")
	}

	// Concurrent stream=true request on the same >20-rune text must proceed immediately via SynthesizeStream.
	streamDone := make(chan error, 1)
	go func() {
		s, _, err := router.SynthesizeStream(ctx, SynthesisRequest{
			Provider:       ProviderVoicevox,
			StyleID:        3,
			Text:           longText,
			VolumePercent:  100,
			PreferBuffered: false,
		})
		if err != nil {
			streamDone <- err
			return
		}
		_, dErr := drainOpusStream(t, s)
		s.Close()
		streamDone <- dErr
	}()
	select {
	case err := <-streamDone:
		if err != nil {
			t.Fatalf("long streaming request failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		close(prov.blockRaw)
		t.Fatal("H2 regression: long stream=true request stalled behind PreferBuffered flight")
	}
	close(prov.blockRaw)
	if err := <-bufDone; err != nil {
		t.Fatalf("PreferBuffered flight failed: %v", err)
	}
	if prov.rawCalls.Load() != 1 || prov.streamCalls.Load() != 1 {
		t.Fatalf("expected 1 raw + 1 stream call for >20-rune separation, got raw=%d stream=%d",
			prov.rawCalls.Load(), prov.streamCalls.Load())
	}

	// 4. Short (<=20 runes) requests still coalesce across PreferBuffered modes.
	shortProv := &modeTrackingStreamProvider{
		blockRaw:   make(chan struct{}),
		rawStarted: make(chan struct{}, 1),
		blob:       encodeLE32Frames(frames),
		frames:     frames,
	}
	shortRouter := NewRouter(nil, nil, nil, shortProv)
	defer shortRouter.Shutdown(ctx)

	shortText := "おはよう"
	shortBufDone := make(chan error, 1)
	go func() {
		_, _, err := shortRouter.Synthesize(ctx, SynthesisRequest{
			Provider:       ProviderVoicevox,
			StyleID:        3,
			Text:           shortText,
			VolumePercent:  100,
			PreferBuffered: true,
		})
		shortBufDone <- err
	}()
	<-shortProv.rawStarted

	shortStreamJoined := make(chan bool, 1)
	go func() {
		s, joined, err := shortRouter.SynthesizeStream(ctx, SynthesisRequest{
			Provider:       ProviderVoicevox,
			StyleID:        3,
			Text:           shortText,
			VolumePercent:  100,
			PreferBuffered: false,
		})
		if err == nil {
			_, _ = drainOpusStream(t, s)
			s.Close()
		}
		shortStreamJoined <- joined
	}()
	time.Sleep(30 * time.Millisecond)
	close(shortProv.blockRaw)

	if err := <-shortBufDone; err != nil {
		t.Fatalf("short PreferBuffered failed: %v", err)
	}
	if joined := <-shortStreamJoined; !joined {
		t.Fatal("expected <=20-rune streaming caller to coalesce onto in-flight PreferBuffered flight")
	}
	if shortProv.rawCalls.Load() != 1 || shortProv.streamCalls.Load() != 0 {
		t.Fatalf("expected <=20-rune coalescing to run only 1 raw call, got raw=%d stream=%d",
			shortProv.rawCalls.Load(), shortProv.streamCalls.Load())
	}

	// 5. Exact 20-rune (coalesced) vs 21-rune (separated) boundary check.
	exact20 := strings.Repeat("あ", 20)
	exact21 := strings.Repeat("い", 21)
	bProv := &modeTrackingStreamProvider{
		blockRaw:   make(chan struct{}),
		rawStarted: make(chan struct{}, 2),
		blob:       encodeLE32Frames(frames),
		frames:     frames,
	}
	bRouter := NewRouter(nil, nil, nil, bProv)
	defer bRouter.Shutdown(ctx)

	done20 := make(chan error, 1)
	go func() {
		_, _, err := bRouter.Synthesize(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: exact20, VolumePercent: 100, PreferBuffered: true})
		done20 <- err
	}()
	<-bProv.rawStarted

	done20Stream := make(chan bool, 1)
	go func() {
		s, joined, err := bRouter.SynthesizeStream(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: exact20, VolumePercent: 100, PreferBuffered: false})
		if err == nil {
			_, _ = drainOpusStream(t, s)
			s.Close()
		}
		done20Stream <- joined
	}()
	time.Sleep(25 * time.Millisecond)

	// Concurrently test 21-rune separation while blockRaw is still held.
	done21 := make(chan error, 1)
	go func() {
		_, _, err := bRouter.Synthesize(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: exact21, VolumePercent: 100, PreferBuffered: true})
		done21 <- err
	}()
	<-bProv.rawStarted

	done21Stream := make(chan error, 1)
	go func() {
		s, _, err := bRouter.SynthesizeStream(ctx, SynthesisRequest{Provider: ProviderVoicevox, StyleID: 3, Text: exact21, VolumePercent: 100, PreferBuffered: false})
		if err != nil {
			done21Stream <- err
			return
		}
		_, dErr := drainOpusStream(t, s)
		s.Close()
		done21Stream <- dErr
	}()
	select {
	case err := <-done21Stream:
		if err != nil {
			t.Fatalf("21-rune stream failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		close(bProv.blockRaw)
		t.Fatal("exact 21-rune streaming call stalled behind PreferBuffered flight")
	}
	close(bProv.blockRaw)
	if err := <-done20; err != nil {
		t.Fatalf("exact 20-rune buffered failed: %v", err)
	}
	if err := <-done21; err != nil {
		t.Fatalf("exact 21-rune buffered failed: %v", err)
	}
	if joined := <-done20Stream; !joined {
		t.Fatal("expected exact 20-rune streaming caller to coalesce with PreferBuffered flight")
	}

	// 6. SynthesizeStream with PreferBuffered=true and non-100% volume routes via SynthesizeRaw + batch rescaler without pinning stream rescaler.
	rescaledProv := &modeTrackingStreamProvider{
		blob:   encodeLE32Frames(frames),
		frames: frames,
	}
	mockRescaler := &mockStreamingOpusRescaler{}
	rescaledRouter := NewRouter(nil, nil, []RouterOption{WithRouterOpusRescaler(mockRescaler)}, rescaledProv)
	defer rescaledRouter.Shutdown(ctx)

	sVol75, _, err := rescaledRouter.SynthesizeStream(ctx, SynthesisRequest{
		Provider:       ProviderVoicevox,
		StyleID:        3,
		Text:           "配信リスケール確認",
		VolumePercent:  75,
		PreferBuffered: true,
	})
	if err != nil {
		t.Fatalf("PreferBuffered vol75 SynthesizeStream failed: %v", err)
	}
	if err := sVol75.WaitPrebuffer(ctx, 1); err != nil {
		sVol75.Close()
		t.Fatalf("PreferBuffered vol75 WaitPrebuffer failed: %v", err)
	}
	gotVol75, err := drainOpusStream(t, sVol75)
	sVol75.Close()
	if err != nil || len(gotVol75) != len(frames) {
		t.Fatalf("PreferBuffered vol75 frames=%d want=%d err=%v", len(gotVol75), len(frames), err)
	}
	if rescaledProv.rawCalls.Load() != 1 || rescaledProv.streamCalls.Load() != 0 {
		t.Fatalf("expected SynthesizeRaw only for PreferBuffered vol75, got raw=%d stream=%d",
			rescaledProv.rawCalls.Load(), rescaledProv.streamCalls.Load())
	}
	if got := mockRescaler.openHandles.Load(); got != 0 {
		t.Fatalf("expected 0 open streaming rescaler handles, got %d", got)
	}
}
