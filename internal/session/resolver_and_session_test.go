package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
	"github.com/liria24/voicett/internal/testkit"
)

type stubResolverStore struct {
	store.WorkspaceStore
	ws    store.Workspace
	wsErr error
	ss    *store.StreamSession
	ssErr error
}

func (s *stubResolverStore) GetWorkspace(_ context.Context, _ string) (store.Workspace, bool, error) {
	if s.wsErr != nil {
		return store.Workspace{}, false, s.wsErr
	}
	return s.ws, true, nil
}

func (s *stubResolverStore) GetStreamSession(_ context.Context, _ string) (*store.StreamSession, error) {
	if s.ssErr != nil {
		return nil, s.ssErr
	}
	return s.ss, nil
}

func TestWorkspaceSpeakerResolverRoleTieredPriorityAndVolumeContract(t *testing.T) {
	t.Parallel()

	tiers := RoleVoicesConfig{
		Superchat:   &RoleVoiceOverride{Provider: speech.ProviderChibi, VoiceID: "yamato", SpeedScale: testkit.Ptr(1.3)},
		Broadcaster: &RoleVoiceOverride{Provider: speech.ProviderVoicevox, StyleID: testkit.Ptr(8)},
		Moderator:   &RoleVoiceOverride{Provider: speech.ProviderVoicevox, StyleID: testkit.Ptr(2)},
		VIP:         &RoleVoiceOverride{Provider: speech.ProviderOpenJTalk, VoiceID: "takumi_normal"},
		Subscriber:  &RoleVoiceOverride{Provider: speech.ProviderChibi, VoiceID: "mio", PitchScale: testkit.Ptr(1.5)},
	}
	tiersJSON, err := json.Marshal(tiers)
	if err != nil {
		t.Fatalf("marshal tiers: %v", err)
	}

	st := &stubResolverStore{
		ws: store.Workspace{
			WorkspaceID:     "ws-1",
			DefaultProvider: speech.ProviderVoicevox,
			DefaultVoiceID:  speech.DefaultOpenJTalkVoiceID,
			DefaultStyleID:  3,
			SpeedScale:      1.1,
			VolumePercent:   75,
		},
		ss: &store.StreamSession{
			SessionID:      "sess-1",
			WorkspaceID:    "ws-1",
			SpeakerMode:    store.SpeakerModeRoleTiered,
			RoleVoicesJSON: string(tiersJSON),
		},
	}

	cat := speech.NewSpeakerCatalog(nil, nil)
	_ = cat.UpdateFromSpeakers(context.Background(), []speech.Style{
		{ID: 3, SpeakerName: "ずんだもん", StyleName: "ノーマル"},
		{ID: 8, SpeakerName: "春日部つむぎ", StyleName: "ノーマル"},
		{ID: 2, SpeakerName: "四国めたん", StyleName: "ノーマル"},
	})
	resolver := NewWorkspaceSpeakerResolver(st, "sess-1", cat)

	cases := []struct {
		name         string
		msg          InboundMessage
		rescale      bool
		wantProvider string
		wantVoiceID  string
		wantStyleID  int
		wantReqVol   int
		wantCfgVol   int
		wantCredit   string
		wantVVMKey   string
	}{
		{
			name:         "superchat_beats_all_roles_and_obs_uses_canonical_vol100",
			msg:          InboundMessage{WorkspaceID: "ws-1", Priority: 1, Actor: ActorRef{RoleFlags: RoleBroadcaster | RoleModerator | RoleVIP | RoleSubscriber}},
			rescale:      false,
			wantProvider: speech.ProviderChibi,
			wantVoiceID:  "yamato",
			wantReqVol:   100,
			wantCfgVol:   75,
			wantCredit:   "Chibi-TTS",
			wantVVMKey:   "chibi:yamato",
		},
		{
			name:         "broadcaster_beats_mod_vip_sub_with_server_rescale",
			msg:          InboundMessage{WorkspaceID: "ws-1", Actor: ActorRef{RoleFlags: RoleBroadcaster | RoleModerator | RoleVIP | RoleSubscriber}},
			rescale:      true,
			wantProvider: speech.ProviderVoicevox,
			wantStyleID:  8,
			wantReqVol:   75,
			wantCfgVol:   75,
			wantCredit:   "VOICEVOX:春日部つむぎ",
			wantVVMKey:   "voicevox:style:8",
		},
		{
			name:         "moderator_beats_vip_and_sub",
			msg:          InboundMessage{WorkspaceID: "ws-1", Actor: ActorRef{RoleFlags: RoleModerator | RoleVIP | RoleSubscriber}},
			rescale:      false,
			wantProvider: speech.ProviderVoicevox,
			wantStyleID:  2,
			wantReqVol:   100,
			wantCfgVol:   75,
			wantCredit:   "VOICEVOX:四国めたん",
			wantVVMKey:   "voicevox:style:2",
		},
		{
			name:         "vip_beats_subscriber",
			msg:          InboundMessage{WorkspaceID: "ws-1", Actor: ActorRef{RoleFlags: RoleVIP | RoleSubscriber}},
			rescale:      false,
			wantProvider: speech.ProviderOpenJTalk,
			wantVoiceID:  "takumi_normal",
			wantReqVol:   100,
			wantCfgVol:   75,
			wantCredit:   "Open JTalk",
			wantVVMKey:   "openjtalk:takumi_normal",
		},
		{
			name:         "subscriber_override",
			msg:          InboundMessage{WorkspaceID: "ws-1", Actor: ActorRef{RoleFlags: RoleSubscriber}},
			rescale:      false,
			wantProvider: speech.ProviderChibi,
			wantVoiceID:  "mio",
			wantReqVol:   100,
			wantCfgVol:   75,
			wantCredit:   "Chibi-TTS",
			wantVVMKey:   "chibi:mio",
		},
		{
			name:         "regular_viewer_uses_workspace_default",
			msg:          InboundMessage{WorkspaceID: "ws-1"},
			rescale:      false,
			wantProvider: speech.ProviderVoicevox,
			wantStyleID:  3,
			wantReqVol:   100,
			wantCfgVol:   75,
			wantCredit:   "VOICEVOX:ずんだもん",
			wantVVMKey:   "voicevox:style:3",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req, credit, cfgVol, err := resolver.Resolve(context.Background(), tc.msg, tc.rescale)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if req.Provider != tc.wantProvider || req.VolumePercent != tc.wantReqVol || cfgVol != tc.wantCfgVol || credit != tc.wantCredit {
				t.Fatalf("Resolve = (prov=%s vol=%d cfgVol=%d credit=%q), want (%s, %d, %d, %q)",
					req.Provider, req.VolumePercent, cfgVol, credit, tc.wantProvider, tc.wantReqVol, tc.wantCfgVol, tc.wantCredit)
			}
			if tc.wantVoiceID != "" && req.VoiceID != tc.wantVoiceID {
				t.Fatalf("VoiceID = %q, want %q", req.VoiceID, tc.wantVoiceID)
			}
			if tc.wantStyleID != 0 && req.StyleID != tc.wantStyleID {
				t.Fatalf("StyleID = %d, want %d", req.StyleID, tc.wantStyleID)
			}
			if gotKey := VVMKeyForRequest(req); gotKey != tc.wantVVMKey {
				t.Fatalf("VVMKeyForRequest = %q, want %q", gotKey, tc.wantVVMKey)
			}
		})
	}

	// Catalog nil fallback for VOICEVOX credit label.
	if got := CreditLabelForRequest(speech.SynthesisRequest{Provider: speech.ProviderVoicevox, StyleID: 999}, nil); got != "VOICEVOX" {
		t.Fatalf("nil catalog credit = %q, want VOICEVOX", got)
	}
	// Store error propagates cleanly.
	errResolver := NewWorkspaceSpeakerResolver(&stubResolverStore{wsErr: errors.New("db down")}, "", nil)
	if _, _, _, err := errResolver.Resolve(context.Background(), InboundMessage{WorkspaceID: "ws-err"}, false); err == nil {
		t.Fatal("expected error when store.GetWorkspace fails")
	}
}

func TestReadingSessionPriorityQueueHandoffHashesAndCaptionPrivacy(t *testing.T) {
	t.Parallel()

	t.Run("caption_disabled_scrubs_display_name_and_caption_text", func(t *testing.T) {
		t.Parallel()
		sink := &fakeAudioSink{kind: "obs"}
		sink.clients.Store(1)
		synth := &fakeSynth{}
		pol := DefaultLivestreamQueuePolicy()
		pol.CaptionEnabled = false
		pol.UserCooldown = 0
		pol.BurstDedupWindow = 0

		sess := NewReadingSession(ReadingSessionConfig{
			Key:         StreamSessionKey("ws-priv", "s-priv"),
			WorkspaceID: "ws-priv",
			Mode:        SessionModeLivestream,
			Synth:       synth,
			Sink:        sink,
			Policy:      pol,
		})
		sess.Start()
		t.Cleanup(func() { _ = sess.Close(context.Background()) })

		if !sess.Enqueue(context.Background(), InboundMessage{
			WorkspaceID:     "ws-priv",
			Source:          "twitch",
			SourceMessageID: "msg-priv-1",
			Actor:           ActorRef{Platform: "twitch", ExternalID: "u1", DisplayName: "SecretViewerName"},
			RawText:         "こんにちは世界",
		}) {
			t.Fatal("expected Enqueue to accept message")
		}

		testkit.Eventually(t, 2*time.Second, "utterance played", func() bool {
			sink.mu.Lock()
			defer sink.mu.Unlock()
			return len(sink.played) == 1
		})
		sink.mu.Lock()
		played := sink.played[0]
		sink.mu.Unlock()
		if played.CaptionAuthor != "" || played.CaptionText != "" {
			t.Fatalf("CaptionEnabled=false leaked caption metadata: author=%q text=%q", played.CaptionAuthor, played.CaptionText)
		}
	})

	t.Run("priority_queue_cap_and_seen_msg_hash_handoff_ring", func(t *testing.T) {
		t.Parallel()
		sink := &fakeAudioSink{kind: "obs"}
		sink.clients.Store(1)
		pol := DefaultLivestreamQueuePolicy()
		pol.PriorityQueueSize = 2
		pol.UserCooldown = 0
		pol.BurstDedupWindow = 0

		// Do not Start() so enqueued items remain queued for deterministic cap & hash inspection.
		sess := NewReadingSession(ReadingSessionConfig{
			Key:         StreamSessionKey("ws-pq", "s-pq"),
			WorkspaceID: "ws-pq",
			Mode:        SessionModeLivestream,
			Synth:       &fakeSynth{},
			Sink:        sink,
			Policy:      pol,
		})

		// Seed handoff hash and verify duplicate SourceMessageID is deduplicated immediately.
		sess.SeedSeenMsgHashes([]string{hashSourceMessageID("twitch", "already-seen")})
		if sess.Enqueue(context.Background(), InboundMessage{
			Source:          "twitch",
			SourceMessageID: "already-seen",
			Actor:           ActorRef{Platform: "twitch", ExternalID: "u1"},
			RawText:         "重複メッセージ",
		}) {
			t.Fatal("expected message whose hash was seeded via SeedSeenMsgHashes to be deduplicated")
		}

		// Fill priority queue beyond cap (cap=2, enqueue 3 priority messages -> oldest evicted, cap drop = 1).
		for i := range 3 {
			ok := sess.Enqueue(context.Background(), InboundMessage{
				Source:          "youtube",
				SourceMessageID: string(rune('A' + i)),
				Actor:           ActorRef{Platform: "youtube", ExternalID: string(rune('u' + i))},
				RawText:         "スパチャ " + string(rune('1'+i)),
				Priority:        1,
			})
			if !ok {
				t.Fatalf("priority enqueue %d unexpectedly rejected", i)
			}
		}
		if m := sess.Metrics(); m.DroppedQueueCap != 1 {
			t.Fatalf("expected 1 priority queue cap eviction, got %d", m.DroppedQueueCap)
		}
		hashes := sess.SeenMsgHashes()
		if len(hashes) != 4 {
			t.Fatalf("expected 4 tracked seen message hashes, got %d", len(hashes))
		}
		// Ring buffer wraps cleanly past maxSeenMsgHashes without panicking or growing unbounded.
		extra := make([]string, maxSeenMsgHashes+10)
		for i := range extra {
			extra[i] = hashSourceMessageID("twitch", string(rune(1000+i)))
		}
		sess.SeedSeenMsgHashes(extra)
		if got := len(sess.SeenMsgHashes()); got != maxSeenMsgHashes {
			t.Fatalf("expected ring capped at %d, got %d", maxSeenMsgHashes, got)
		}
	})
}

type fakeWaiterOpusStream struct {
	mu           sync.Mutex
	frames       [][]byte
	spuriousLeft int
	waitErr      error
	doneCh       chan struct{}
	waitCalls    atomic.Int32
}

func (s *fakeWaiterOpusStream) WaitPrebuffer(context.Context, int) error { return nil }
func (s *fakeWaiterOpusStream) TryNextFrame() ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.spuriousLeft > 0 {
		return nil, false, nil
	}
	if len(s.frames) == 0 {
		return nil, false, io.EOF
	}
	f := s.frames[0]
	s.frames = s.frames[1:]
	return f, true, nil
}
func (s *fakeWaiterOpusStream) WaitNextFrame(ctx context.Context) error {
	s.waitCalls.Add(1)
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	if s.spuriousLeft > 0 {
		s.spuriousLeft--
		s.mu.Unlock()
		return nil
	}
	err := s.waitErr
	s.mu.Unlock()
	return err
}
func (s *fakeWaiterOpusStream) UpstreamDone() <-chan struct{}       { return s.doneCh }
func (s *fakeWaiterOpusStream) UpstreamErr() error                  { return nil }
func (s *fakeWaiterOpusStream) TotalFrames() (int, bool)            { return 0, false }
func (s *fakeWaiterOpusStream) LastUpstreamProgressUnixNano() int64 { return 0 }
func (s *fakeWaiterOpusStream) Close()                              {}

type fakeLegacyOpusStream struct {
	mu           sync.Mutex
	readyAfter   int
	tryCalls     int
	frame        []byte
	doneCh       chan struct{}
	prebufferErr error
}

func (s *fakeLegacyOpusStream) WaitPrebuffer(ctx context.Context, _ int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.prebufferErr
}
func (s *fakeLegacyOpusStream) TryNextFrame() ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tryCalls++
	if s.tryCalls < s.readyAfter {
		return nil, false, nil
	}
	if s.frame == nil {
		return nil, false, io.EOF
	}
	f := s.frame
	s.frame = nil
	return f, true, nil
}
func (s *fakeLegacyOpusStream) UpstreamDone() <-chan struct{}       { return s.doneCh }
func (s *fakeLegacyOpusStream) UpstreamErr() error                  { return nil }
func (s *fakeLegacyOpusStream) TotalFrames() (int, bool)            { return 1, true }
func (s *fakeLegacyOpusStream) LastUpstreamProgressUnixNano() int64 { return 0 }
func (s *fakeLegacyOpusStream) Close()                              {}

func TestReadNextOpusFrameWaiterLegacyAndCancel(t *testing.T) {
	t.Parallel()

	if _, err := ReadNextOpusFrame(context.Background(), nil, 0); !errors.Is(err, io.EOF) {
		t.Fatalf("nil stream expected io.EOF, got %v", err)
	}

	// OpusFrameWaiter path tolerates spurious wakeups before frame appears.
	done := make(chan struct{})
	ws := &fakeWaiterOpusStream{
		frames:       [][]byte{{0xAA, 0xBB}},
		spuriousLeft: 2,
		doneCh:       done,
	}
	pkt, err := ReadNextOpusFrame(context.Background(), ws, 0)
	if err != nil || !bytes.Equal(pkt, []byte{0xAA, 0xBB}) {
		t.Fatalf("waiter frame = (%x, %v), want AABB", pkt, err)
	}
	if ws.waitCalls.Load() < 2 {
		t.Fatalf("expected >=2 WaitNextFrame calls across spurious wakeups, got %d", ws.waitCalls.Load())
	}
	if _, err := ReadNextOpusFrame(context.Background(), ws, 1); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF after consuming last frame, got %v", err)
	}

	// Legacy non-waiter stream falls back to WaitPrebuffer and retries cleanly.
	legacyDone := make(chan struct{})
	close(legacyDone)
	ls := &fakeLegacyOpusStream{readyAfter: 3, frame: []byte{0xCC}, doneCh: legacyDone}
	pkt, err = ReadNextOpusFrame(context.Background(), ls, 0)
	if err != nil || !bytes.Equal(pkt, []byte{0xCC}) {
		t.Fatalf("legacy frame = (%x, %v), want CC", pkt, err)
	}

	// Context cancellation stops waiting immediately.
	cCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ReadNextOpusFrame(cCtx, ws, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestCoordinatorRemoveIfInactiveAndReadingSessionControls(t *testing.T) {
	t.Parallel()

	if got := DiscordSessionKey(12345); got != SessionKey("discord:vc:12345") {
		t.Fatalf("DiscordSessionKey(12345) = %q, want discord:vc:12345", got)
	}

	coord := NewCoordinator(CoordinatorHooks{})
	key := StreamSessionKey("ws-ctrl", "s-ctrl")
	coord.SetStreamSession(key, StreamDemand{Audible: true})
	// Audible session MUST NOT be removed by RemoveStreamSessionIfInactive.
	coord.RemoveStreamSessionIfInactive(key)
	if coord.TotalActiveSessions() != 1 {
		t.Fatalf("audible session must remain after RemoveStreamSessionIfInactive, got %d", coord.TotalActiveSessions())
	}
	// Non-audible session MUST be removed cleanly.
	coord.SetStreamSession(key, StreamDemand{Audible: false})
	coord.RemoveStreamSessionIfInactive(key)
	if snap := coord.Snapshot(); snap.TotalActiveSessions != 0 || snap.AudibleStreams != 0 {
		t.Fatalf("expected 0 sessions after inactive removal, got %+v", snap)
	}

	// ReadingSession runtime controls: SeedUtteranceSeq monotonicity, UpdatePolicy, InvalidateDictCache.
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	if err := st.UpsertWorkspace(ctx, store.Workspace{WorkspaceID: "ws-ctrl", Kind: store.WorkspaceKindStreamChannel, OwnerAccountID: "o1"}); err != nil {
		t.Fatalf("UpsertWorkspace: %v", err)
	}
	if _, err := st.UpsertWorkspaceDictEntry(ctx, store.WorkspaceDictEntry{
		WorkspaceID: "ws-ctrl", Pattern: "草", Replacement: "くさ", Priority: 100,
	}); err != nil {
		t.Fatalf("UpsertWorkspaceDictEntry 1: %v", err)
	}

	sink := &fakeAudioSink{kind: "obs"}
	sink.clients.Store(1)
	synth := &fakeSynth{}
	pol := DefaultLivestreamQueuePolicy()
	pol.CaptionEnabled = false
	pol.UserCooldown = 0
	pol.BurstDedupWindow = 0

	sess := NewReadingSession(ReadingSessionConfig{
		Key:         key,
		WorkspaceID: "ws-ctrl",
		Mode:        SessionModeLivestream,
		Synth:       synth,
		Sink:        sink,
		Store:       st,
		Policy:      pol,
	})
	sess.SeedUtteranceSeq(10)
	sess.SeedUtteranceSeq(5) // lower seed must not roll back sequence
	if got := sess.CurrentUtteranceSeq(); got != 10 {
		t.Fatalf("CurrentUtteranceSeq = %d, want monotonic 10", got)
	}
	sess.Start()
	t.Cleanup(func() { _ = sess.Close(context.Background()) })

	// 1st message: CaptionEnabled=false and dict maps "草" -> "くさ".
	if !sess.Enqueue(ctx, InboundMessage{
		WorkspaceID: "ws-ctrl", Source: "twitch", SourceMessageID: "m-ctrl-1",
		Actor: ActorRef{Platform: "twitch", ExternalID: "u1", DisplayName: "Alice"}, RawText: "草",
	}) {
		t.Fatal("enqueue 1 rejected")
	}
	testkit.Eventually(t, 2*time.Second, "first utterance played", func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		return len(sink.played) == 1
	})
	sink.mu.Lock()
	firstMeta := sink.played[0]
	sink.mu.Unlock()
	synth.mu.Lock()
	firstText := synth.requests[0].Text
	synth.mu.Unlock()
	if firstMeta.CaptionText != "" || firstText != "くさ" || firstMeta.UtteranceSeq != 11 {
		t.Fatalf("first utterance unexpected: seq=%d caption=%q synthText=%q", firstMeta.UtteranceSeq, firstMeta.CaptionText, firstText)
	}

	// Update dict rule + call InvalidateDictCache + toggle CaptionEnabled=true via UpdatePolicy.
	if _, err := st.UpsertWorkspaceDictEntry(ctx, store.WorkspaceDictEntry{
		WorkspaceID: "ws-ctrl", Pattern: "草", Replacement: "わら", Priority: 100,
	}); err != nil {
		t.Fatalf("UpsertWorkspaceDictEntry 2: %v", err)
	}
	sess.InvalidateDictCache()
	pol.CaptionEnabled = true
	sess.UpdatePolicy(pol)

	if !sess.Enqueue(ctx, InboundMessage{
		WorkspaceID: "ws-ctrl", Source: "twitch", SourceMessageID: "m-ctrl-2",
		Actor: ActorRef{Platform: "twitch", ExternalID: "u2", DisplayName: "Bob"}, RawText: "草",
	}) {
		t.Fatal("enqueue 2 rejected")
	}
	testkit.Eventually(t, 2*time.Second, "second utterance played", func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		return len(sink.played) == 2
	})
	sink.mu.Lock()
	secondMeta := sink.played[1]
	sink.mu.Unlock()
	synth.mu.Lock()
	secondText := synth.requests[1].Text
	synth.mu.Unlock()
	if secondMeta.CaptionText == "" || secondText != "わら" || secondMeta.UtteranceSeq != 12 {
		t.Fatalf("second utterance must reflect UpdatePolicy(CaptionEnabled=true) and InvalidateDictCache(わら): seq=%d caption=%q synthText=%q", secondMeta.UtteranceSeq, secondMeta.CaptionText, secondText)
	}
}
