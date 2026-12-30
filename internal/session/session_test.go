package session

import (
	"context"
	"encoding/binary"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
	"github.com/liria24/voicett/internal/testkit"
)

type spyIdleProvider struct {
	scheduleCalls atomic.Int32
	cancelCalls   atomic.Int32
}

func (s *spyIdleProvider) ScheduleIdleStop(_ context.Context) { s.scheduleCalls.Add(1) }
func (s *spyIdleProvider) CancelIdleStop()                    { s.cancelCalls.Add(1) }

func TestCoordinatorKeepsWorkersAliveWhenDiscordLeavesDuringActiveStream(t *testing.T) {
	t.Parallel()

	prov := &spyIdleProvider{}
	var (
		mu            sync.Mutex
		wakeCalls     int
		idleCalls     int
		lastResidency int
		lastActiveGC  int
		lastTelemetry int
	)
	coord := NewCoordinator(CoordinatorHooks{
		IdleProviders: []speech.IdleManagedProvider{prov},
		OnWake: func() {
			mu.Lock()
			wakeCalls++
			mu.Unlock()
		},
		OnAllIdle: func(_ context.Context) {
			mu.Lock()
			idleCalls++
			mu.Unlock()
		},
		OnResidencyDemandChanged: func(demand int) {
			mu.Lock()
			lastResidency = demand
			mu.Unlock()
		},
		OnActiveCountChanged: func(total int) {
			mu.Lock()
			lastActiveGC = total
			mu.Unlock()
		},
		OnTelemetryActiveChanged: func(total int) {
			mu.Lock()
			lastTelemetry = total
			mu.Unlock()
		},
	})

	// 1. Discord joins (1 VC) and 2 audible livestreams share the same fixed Zundamon VVM.
	coord.SetDiscordVCActive(1)
	coord.SetStreamSession(StreamSessionKey("ws1", "s1"), StreamDemand{WorkspaceID: "ws1", Audible: true, VVMKey: "voicevox:style:3"})
	coord.SetStreamSession(StreamSessionKey("ws2", "s2"), StreamDemand{WorkspaceID: "ws2", Audible: true, VVMKey: "voicevox:style:3"})
	// A non-audible stream (OBS closed) must not inflate active count or residency demand.
	coord.SetStreamSession(StreamSessionKey("ws3", "s3"), StreamDemand{WorkspaceID: "ws3", Audible: false, VVMKey: "voicevox:style:8"})

	snap := coord.Snapshot()
	if snap.TotalActiveSessions != 3 || snap.ResidencyDemand != 2 || snap.AudibleStreams != 2 || snap.UniqueStreamVVMs != 1 {
		t.Fatalf("unexpected combined snapshot: %+v", snap)
	}

	// 2. Discord VC leaves (1 -> 0) while audible streams remain active (M1 invariant).
	coord.SetDiscordVCActive(0)
	if prov.scheduleCalls.Load() != 0 {
		t.Fatalf("expected 0 ScheduleIdleStop calls while audible streams active, got %d", prov.scheduleCalls.Load())
	}
	mu.Lock()
	if idleCalls != 0 || lastResidency != 1 || lastActiveGC != 2 || lastTelemetry != 2 {
		t.Fatalf("unexpected state after Discord leave: idle=%d residency=%d gc=%d tel=%d", idleCalls, lastResidency, lastActiveGC, lastTelemetry)
	}
	mu.Unlock()

	// 3. Last audible streams disconnect -> transitions to 0 and triggers Sleep-Safe idle teardown once.
	coord.RemoveStreamSession(StreamSessionKey("ws1", "s1"))
	if prov.scheduleCalls.Load() != 0 {
		t.Fatalf("expected 0 ScheduleIdleStop while 1 stream still audible, got %d", prov.scheduleCalls.Load())
	}
	coord.SetStreamSession(StreamSessionKey("ws2", "s2"), StreamDemand{WorkspaceID: "ws2", Audible: false, VVMKey: "voicevox:style:3"})

	if prov.scheduleCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 ScheduleIdleStop when all sessions idle, got %d", prov.scheduleCalls.Load())
	}
	mu.Lock()
	if idleCalls != 1 || lastResidency != 0 || lastActiveGC != 0 || lastTelemetry != 0 || wakeCalls == 0 {
		t.Fatalf("unexpected final idle state: wake=%d idle=%d residency=%d gc=%d tel=%d", wakeCalls, idleCalls, lastResidency, lastActiveGC, lastTelemetry)
	}
	mu.Unlock()
}

func TestCoordinatorConcurrentTransitionsRaceFree(t *testing.T) {
	t.Parallel()
	prov := &spyIdleProvider{}
	coord := NewCoordinator(CoordinatorHooks{
		IdleProviders:            []speech.IdleManagedProvider{prov},
		OnWake:                   func() {},
		OnAllIdle:                func(context.Context) {},
		OnResidencyDemandChanged: func(int) {},
		OnActiveCountChanged:     func(int) {},
		OnTelemetryActiveChanged: func(int) {},
	})

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			key := StreamSessionKey("ws", string(rune('a'+id)))
			for j := range 50 {
				coord.SetDiscordVCActive(j % 3)
				coord.SetStreamSession(key, StreamDemand{Audible: j%2 == 0, VVMKey: "voicevox:style:3"})
				_ = coord.TotalActiveSessions()
			}
			coord.RemoveStreamSession(key)
		}(i)
	}
	wg.Wait()
	coord.SetDiscordVCActive(0)
	if got := coord.TotalActiveSessions(); got != 0 {
		t.Fatalf("expected 0 total active after cleanup, got %d", got)
	}
}

type fakeSynth struct {
	mu       sync.Mutex
	requests []speech.SynthesisRequest
	blockCh  chan struct{}
}

func makeOneFrameOpusBlob() []byte {
	frame := []byte{0xF8, 0xFF, 0xFE}
	buf := make([]byte, 4+len(frame))
	binary.LittleEndian.PutUint32(buf[:4], uint32(len(frame)))
	copy(buf[4:], frame)
	return buf
}

func (f *fakeSynth) Synthesize(ctx context.Context, req speech.SynthesisRequest) ([]byte, bool, error) {
	if f.blockCh != nil {
		select {
		case <-f.blockCh:
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}
	f.mu.Lock()
	f.requests = append(f.requests, req)
	f.mu.Unlock()
	return makeOneFrameOpusBlob(), false, nil
}

func (f *fakeSynth) SynthesizeStream(ctx context.Context, req speech.SynthesisRequest) (speech.OpusStream, bool, error) {
	blob, hit, err := f.Synthesize(ctx, req)
	if err != nil {
		return nil, false, err
	}
	return speech.NewStaticOpusStream(blob), hit, nil
}

type fakeAudioSink struct {
	kind         string
	needsRescale bool
	clients      atomic.Int32

	mu           sync.Mutex
	played       []UtteranceMeta
	cancelledSeq []uint64
	playHook     func(ctx context.Context, meta UtteranceMeta)
}

func (s *fakeAudioSink) Kind() string                   { return s.kind }
func (s *fakeAudioSink) NeedsServerVolumeRescale() bool { return s.needsRescale }
func (s *fakeAudioSink) ActiveClientCount() int         { return int(s.clients.Load()) }
func (s *fakeAudioSink) Close(_ context.Context) error  { return nil }
func (s *fakeAudioSink) CancelCurrent(seq uint64) {
	s.mu.Lock()
	s.cancelledSeq = append(s.cancelledSeq, seq)
	s.mu.Unlock()
}
func (s *fakeAudioSink) PlayStream(ctx context.Context, meta UtteranceMeta, stream speech.OpusStream) error {
	if s.playHook != nil {
		s.playHook(ctx, meta)
	}
	_, _ = ReadNextOpusFrame(ctx, stream, 0)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	s.mu.Lock()
	s.played = append(s.played, meta)
	s.mu.Unlock()
	return nil
}

func TestReadingSessionPreTTSSheddingCanonicalVol100AndModeration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() {
		cCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = st.Close(cCtx)
	}()

	if err := st.UpsertWorkspace(ctx, store.Workspace{
		WorkspaceID:     "ws_stream",
		Kind:            store.WorkspaceKindStreamChannel,
		DefaultProvider: speech.ProviderVoicevox,
		DefaultStyleID:  3,
		SpeedScale:      1.15,
		VolumePercent:   75,
		MaxChars:        60,
	}); err != nil {
		t.Fatalf("UpsertWorkspace: %v", err)
	}

	synth := &fakeSynth{}
	sink := &fakeAudioSink{kind: "obs_ws", needsRescale: false}
	now := time.Unix(1750000000, 0).UTC()
	var nowMu sync.Mutex
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}

	pol := DefaultLivestreamQueuePolicy()
	pol.CaptionEnabled = true
	rs := NewReadingSession(ReadingSessionConfig{
		Key:         StreamSessionKey("ws_stream", "sess1"),
		WorkspaceID: "ws_stream",
		Mode:        SessionModeLivestream,
		Synth:       synth,
		Sink:        sink,
		Resolver:    NewWorkspaceSpeakerResolver(st, "sess1", nil),
		Store:       st,
		Policy:      pol,
		Now:         nowFn,
	})
	rs.Start()
	defer func() {
		cCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = rs.Close(cCtx)
	}()

	// 1. Sleep-Safe: 0 connected OBS clients -> dropped without invoking synth.
	if rs.Enqueue(ctx, InboundMessage{Source: "twitch", SourceMessageID: "m0", RawText: "こんにちは"}) {
		t.Fatal("expected message dropped when ActiveClientCount == 0")
	}
	if rs.Metrics().DroppedNoClient != 1 {
		t.Fatalf("expected DroppedNoClient=1, got %+v", rs.Metrics())
	}

	// 2. Connect 1 OBS client. Bare domain spam dropped before TTS; valid message plays with
	// PreferBuffered=true, VolumePercent=100 (OBS GainNode applies 75%), and credit label.
	sink.clients.Store(1)
	if rs.Enqueue(ctx, InboundMessage{Source: "twitch", SourceMessageID: "m_spam", RawText: "example.com"}) {
		t.Fatal("expected bare-domain spam dropped pre-TTS")
	}
	if !rs.Enqueue(ctx, InboundMessage{
		Source:          "twitch",
		SourceMessageID: "m1",
		Actor:           ActorRef{Platform: "twitch", ExternalID: "viewer1", DisplayName: "Alice"},
		RawText:         "ナイスプレイ！",
		ReceivedAt:      now,
	}) {
		t.Fatal("expected valid message enqueued")
	}
	// Same actor within UserCooldown is dropped.
	if rs.Enqueue(ctx, InboundMessage{
		Source:          "twitch",
		SourceMessageID: "m1_cd",
		Actor:           ActorRef{Platform: "twitch", ExternalID: "viewer1", DisplayName: "Alice"},
		RawText:         "別のコメントです",
		ReceivedAt:      now.Add(1 * time.Second),
	}) {
		t.Fatal("expected per-actor cooldown drop")
	}
	// Duplicate identical text within BurstDedupWindow from another viewer is dropped.
	if rs.Enqueue(ctx, InboundMessage{
		Source:          "twitch",
		SourceMessageID: "m2",
		Actor:           ActorRef{Platform: "twitch", ExternalID: "viewer2", DisplayName: "Bob"},
		RawText:         "ナイスプレイ！",
		ReceivedAt:      now.Add(1 * time.Second),
	}) {
		t.Fatal("expected burst duplicate dropped")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if rs.Metrics().Played == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if rs.Metrics().Played != 1 || rs.Metrics().DroppedCooldown != 1 || rs.Metrics().DroppedDedup != 1 {
		t.Fatalf("unexpected metrics=%+v", rs.Metrics())
	}
	synth.mu.Lock()
	if len(synth.requests) != 1 || !synth.requests[0].PreferBuffered || synth.requests[0].VolumePercent != 100 || synth.requests[0].Provider != speech.ProviderVoicevox {
		t.Fatalf("unexpected synthesis request: %+v", synth.requests)
	}
	synth.mu.Unlock()
	sink.mu.Lock()
	if len(sink.played) != 1 || sink.played[0].VolumePercent != 75 || sink.played[0].CreditLabel != "VOICEVOX" {
		t.Fatalf("unexpected played meta: %+v", sink.played)
	}
	sink.mu.Unlock()
}

func TestReadingSessionModerationScopedByPlatformAndDrain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	startedCh := make(chan struct{}, 2)
	releaseCh := make(chan struct{})
	sink := &fakeAudioSink{
		kind:         "obs_ws",
		needsRescale: false,
		playHook: func(pCtx context.Context, _ UtteranceMeta) {
			select {
			case startedCh <- struct{}{}:
			default:
			}
			select {
			case <-pCtx.Done():
			case <-releaseCh:
			}
		},
	}
	sink.clients.Store(1)

	now := time.Unix(1750000000, 0).UTC()
	pol := DefaultLivestreamQueuePolicy()
	pol.UserCooldown = 0
	pol.BurstDedupWindow = 0
	rs := NewReadingSession(ReadingSessionConfig{
		Key:         StreamSessionKey("ws_mod", "sess_mod"),
		WorkspaceID: "ws_mod",
		Mode:        SessionModeLivestream,
		Synth:       &fakeSynth{},
		Sink:        sink,
		Policy:      pol,
		Now:         func() time.Time { return now },
	})
	rs.Start()
	defer func() {
		select {
		case <-releaseCh:
		default:
			close(releaseCh)
		}
		cCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = rs.Close(cCtx)
	}()

	// Enqueue Twitch actor "42" (active) and YouTube actor "42" (queued) on the same hybrid session.
	rs.Enqueue(ctx, InboundMessage{Source: "twitch", SourceMessageID: "bad1", Actor: ActorRef{Platform: "twitch", ExternalID: "42"}, RawText: "最初のメッセージ", ReceivedAt: now})
	<-startedCh
	rs.Enqueue(ctx, InboundMessage{Source: "twitch", SourceMessageID: "bad2", Actor: ActorRef{Platform: "twitch", ExternalID: "42"}, RawText: "次のメッセージ", ReceivedAt: now})
	rs.Enqueue(ctx, InboundMessage{Source: "youtube", SourceMessageID: "yt1", Actor: ActorRef{Platform: "youtube", ExternalID: "42"}, RawText: "ユーチューブコメント", ReceivedAt: now})

	// Moderation scoped to Source="twitch" must remove both Twitch utterances while keeping YouTube "yt1".
	removed := rs.ApplyModeration(ModerationEvent{Source: "twitch", TargetActorID: "42"})
	if removed != 2 {
		t.Fatalf("expected 2 twitch utterances moderated (1 active + 1 queued), got %d", removed)
	}
	sink.mu.Lock()
	if len(sink.cancelledSeq) != 1 || sink.cancelledSeq[0] != 1 {
		t.Fatalf("expected active seq 1 cancelled on sink, got %v", sink.cancelledSeq)
	}
	sink.mu.Unlock()

	// Wait for YouTube "yt1" to start playing, then Drain must let it finish cleanly when released.
	<-startedCh
	drainDone := make(chan error, 1)
	go func() {
		dCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		drainDone <- rs.Drain(dCtx)
	}()
	// Wait until Drain marks the session draining, then verify new messages are rejected.
	testkit.Eventually(t, 2*time.Second, "reading session enters draining state", func() bool {
		rs.mu.Lock()
		defer rs.mu.Unlock()
		return rs.draining
	})
	if rs.Enqueue(ctx, InboundMessage{Source: "twitch", SourceMessageID: "after_drain", RawText: "ドレイン後", ReceivedAt: now}) {
		t.Fatal("expected Enqueue rejected while draining")
	}
	close(releaseCh)
	if err := <-drainDone; err != nil {
		t.Fatalf("Drain returned error: %v", err)
	}
	if rs.Metrics().Played != 1 {
		t.Fatalf("expected surviving youtube utterance to finish during Drain, metrics=%+v", rs.Metrics())
	}
}

func TestReadingSessionWaitTTLExpirationAndRaidMapBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	sink := &fakeAudioSink{kind: "obs_ws", needsRescale: false}
	sink.clients.Store(1)

	var nowMu sync.Mutex
	now := time.Unix(1750000000, 0).UTC()
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	pol := DefaultLivestreamQueuePolicy()
	pol.MaxQueueSize = 1000
	pol.WaitTTL = 10 * time.Second
	pol.UserCooldown = 30 * time.Second
	pol.BurstDedupWindow = 30 * time.Second

	rs := NewReadingSession(ReadingSessionConfig{
		Key:         StreamSessionKey("ws_ttl", "sess_ttl"),
		WorkspaceID: "ws_ttl",
		Mode:        SessionModeLivestream,
		Synth:       &fakeSynth{},
		Sink:        sink,
		Policy:      pol,
		Now:         nowFn,
	})
	// Enqueue 600 distinct actors inside a single cooldown window (without starting worker) to verify hard cap.
	for i := range 600 {
		rs.Enqueue(ctx, InboundMessage{
			Source:          "twitch",
			SourceMessageID: string(rune('a'+(i%26))) + string(rune('0'+(i/26))),
			Actor:           ActorRef{Platform: "twitch", ExternalID: "u_" + string(rune(1000+i))},
			RawText:         "テストメッセージ" + string(rune('あ'+(i%40))) + string(rune('ア'+(i/40))),
			ReceivedAt:      now,
		})
	}
	rs.mu.Lock()
	actorMapLen := len(rs.actorLastAt)
	hashMapLen := len(rs.textHashLastAt)
	rs.mu.Unlock()
	if actorMapLen > maxRecentActors || hashMapLen > maxRecentTextHash {
		t.Fatalf("expected raid tracking maps bounded to <=%d, got actors=%d hashes=%d", maxRecentActors, actorMapLen, hashMapLen)
	}

	// Advance clock past WaitTTL and start worker -> all stale items must expire without synthesis.
	nowMu.Lock()
	now = now.Add(30 * time.Second)
	nowMu.Unlock()
	rs.Start()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if rs.Metrics().DroppedWaitTTL == rs.Metrics().Enqueued {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = rs.Close(cCtx)
	if rs.Metrics().Played != 0 || rs.Metrics().DroppedWaitTTL == 0 {
		t.Fatalf("expected all expired messages dropped before TTS, metrics=%+v", rs.Metrics())
	}
}
