package bot

import (
	"context"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/liria24/voicett/internal/obs"
	"github.com/liria24/voicett/internal/session"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
	"github.com/liria24/voicett/internal/streamsource"
)

type stubChatSource struct {
	key        string
	startCalls atomic.Int32
	stopCalls  atomic.Int32
}

func (s *stubChatSource) Start(context.Context) { s.startCalls.Add(1) }

func (s *stubChatSource) Stop() { s.stopCalls.Add(1) }

func (s *stubChatSource) Status() streamsource.SourceStatus {
	return streamsource.SourceStatus{Connected: s.startCalls.Load() > s.stopCalls.Load()}
}

func TestApplyWorkspacePolicyJSON(t *testing.T) {
	t.Parallel()
	pol := session.DefaultLivestreamQueuePolicy()
	applyWorkspacePolicyJSON(&pol, `{invalid`)
	if pol.UserCooldown != session.DefaultLivestreamQueuePolicy().UserCooldown {
		t.Fatal("invalid JSON must leave policy unchanged")
	}

	applyWorkspacePolicyJSON(&pol, `{
		"url_policy": "strip",
		"filter_commands": false,
		"strip_mentions": false,
		"fold_runs": false,
		"user_cooldown_sec": 3.5,
		"wait_ttl_sec": 25
	}`)
	if pol.SanitizeOptions.URLPolicy != speech.URLPolicyStrip ||
		pol.SanitizeOptions.DropBotCommands ||
		pol.SanitizeOptions.StripMentions ||
		pol.SanitizeOptions.FoldLivestreamRuns ||
		pol.UserCooldown != 3500*time.Millisecond ||
		pol.WaitTTL != 25*time.Second {
		t.Fatalf("unexpected applied policy: %+v", pol)
	}

	// Out-of-range cooldown/wait_ttl values must be ignored.
	applyWorkspacePolicyJSON(&pol, `{"user_cooldown_sec": 999, "wait_ttl_sec": 1}`)
	if pol.UserCooldown != 3500*time.Millisecond || pol.WaitTTL != 25*time.Second {
		t.Fatalf("out-of-range values should not overwrite policy: %+v", pol)
	}
}

// Verify reconcileWorkspaceSourcesWithGen enforces Sleep-Safe zero-OBS guard, stale-gen abort,
// cross-owner refusal, config_json fingerprint recreate, and dispatchGlobalStreamMessage/Moderation fan-out.
func TestStreamManagerReconcileDispatchAndModeration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close(ctx) }()

	now := time.Now().UTC()
	if err := st.CreateWorkspaceAtomic(ctx, store.Workspace{
		WorkspaceID: "ws_1", Kind: "stream_channel", OwnerAccountID: "owner-1", UpdatedAt: now,
	}, 5); err != nil {
		t.Fatalf("create ws_1: %v", err)
	}
	if err := st.CreateWorkspaceAtomic(ctx, store.Workspace{
		WorkspaceID: "ws_2", Kind: "stream_channel", OwnerAccountID: "owner-2", UpdatedAt: now,
	}, 5); err != nil {
		t.Fatalf("create ws_2: %v", err)
	}
	if _, err := st.UpsertWorkspaceBindingAtomic(ctx, "owner-1", store.WorkspaceBinding{
		WorkspaceID: "ws_1", Platform: "youtube", ExternalID: "dQw4w9WgXcQ", Role: "source", Enabled: true,
		ConfigJSON: `{"api_key":"key-v1"}`, UpdatedAt: now,
	}, 5, nil); err != nil {
		t.Fatalf("upsert binding ws_1: %v", err)
	}

	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote}}, st, nil, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	// 1. Sleep-Safe: With 0 OBS clients connected, reconcileWorkspaceSourcesWithGen must NOT start any source.
	gen0 := b.markWorkspaceDemand("ws_1", true)
	b.reconcileWorkspaceSourcesWithGen(ctx, "ws_1", gen0)
	b.streamSourceMu.Lock()
	if len(b.globalStreamSources) != 0 {
		b.streamSourceMu.Unlock()
		t.Fatalf("expected 0 stream sources when 0 OBS clients connected, got %d", len(b.globalStreamSources))
	}
	b.streamSourceMu.Unlock()

	// Connect an actual OBS client to ws_1/sess_1 so workspaceOBSClientCount("ws_1") == 1.
	tok := "obs-stream-mgr-token-0123456789ab"
	if err := st.CreateStreamSessionAtomic(ctx, "owner-1", store.StreamSession{
		SessionID: "sess_1", WorkspaceID: "ws_1", OBSTokenHash: obs.HashOBSToken(tok), UpdatedAt: now,
	}, 5); err != nil {
		t.Fatalf("create stream session: %v", err)
	}
	b.EnsureStreamSession(ctx, "sess_1", "ws_1")
	srv := httptest.NewServer(b.obsHub)
	defer srv.Close()

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial obs: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.WriteJSON(obs.ClientMessage{Type: "auth", Token: tok, Caps: obs.ClientCaps{WebCodecs: true}}); err != nil {
		t.Fatalf("auth obs: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := conn.ReadMessage(); err != nil {
		t.Fatalf("read ready: %v", err)
	}

	// 2. Inject a stub global source owned by owner-1 and verify cross-owner attach (ws_2) is refused.
	stubSrc := &stubChatSource{key: "youtube:dQw4w9WgXcQ"}
	b.streamSourceMu.Lock()
	b.globalStreamSources["youtube:dQw4w9WgXcQ"] = &managedStreamSource{
		key:               "youtube:dQw4w9WgXcQ",
		ownerAccountID:    "owner-1",
		configFingerprint: bindingConfigFingerprint(`{"api_key":"key-v1"}`),
		workspaces:        map[string]struct{}{"ws_1": {}},
		source:            stubSrc,
	}
	b.streamSourceMu.Unlock()

	// Seed a disabled binding + live OBS client on ws_2 (owner-2) and force-insert a conflicting
	// enabled binding row pointing at the same YouTube video to verify reconcile refuses cross-owner attach.
	tok2 := "obs-stream-mgr-token-ws2-01234567"
	if err := st.CreateStreamSessionAtomic(ctx, "owner-2", store.StreamSession{
		SessionID: "sess_2", WorkspaceID: "ws_2", OBSTokenHash: obs.HashOBSToken(tok2), UpdatedAt: now,
	}, 5); err != nil {
		t.Fatalf("create ws_2 session: %v", err)
	}
	b.EnsureStreamSession(ctx, "sess_2", "ws_2")
	conn2, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial obs ws_2: %v", err)
	}
	defer func() { _ = conn2.Close() }()
	if err := conn2.WriteJSON(obs.ClientMessage{Type: "auth", Token: tok2, Caps: obs.ClientCaps{WebCodecs: true}}); err != nil {
		t.Fatalf("auth obs ws_2: %v", err)
	}
	_ = conn2.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := conn2.ReadMessage(); err != nil {
		t.Fatalf("read ready ws_2: %v", err)
	}
	// Inject a second enabled binding pointing to the same key via a distinct source (mocked by
	// setting an enabled binding on ws_2 for a different video and pre-registering an owner-1 source on it).
	if _, err := st.UpsertWorkspaceBindingAtomic(ctx, "owner-2", store.WorkspaceBinding{
		WorkspaceID: "ws_2", Platform: "youtube", ExternalID: "oHg5SJYRHA0", Role: "source", Enabled: true,
		ConfigJSON: `{"api_key":"key-other"}`, UpdatedAt: now,
	}, 5, nil); err != nil {
		t.Fatalf("upsert binding ws_2: %v", err)
	}
	owner1Other := &stubChatSource{key: "youtube:oHg5SJYRHA0"}
	b.streamSourceMu.Lock()
	b.globalStreamSources["youtube:oHg5SJYRHA0"] = &managedStreamSource{
		key:               "youtube:oHg5SJYRHA0",
		ownerAccountID:    "owner-1", // different owner than ws_2 (owner-2)
		configFingerprint: bindingConfigFingerprint(`{"api_key":"key-other"}`),
		workspaces:        map[string]struct{}{"ws_1": {}},
		source:            owner1Other,
	}
	b.streamSourceMu.Unlock()
	genWS2 := b.markWorkspaceDemand("ws_2", true)
	b.reconcileWorkspaceSourcesWithGen(ctx, "ws_2", genWS2)
	b.streamSourceMu.Lock()
	_, ws2Attached := b.globalStreamSources["youtube:oHg5SJYRHA0"].workspaces["ws_2"]
	b.streamSourceMu.Unlock()
	if ws2Attached {
		t.Fatal("cross-owner reconcile must refuse attaching ws_2 (owner-2) to owner-1 global stream source")
	}

	// Stale generation must abort without modifying existing globalStreamSources.
	staleGen := b.markWorkspaceDemand("ws_1", true)
	_ = b.markWorkspaceDemand("ws_1", true) // bump gen
	b.reconcileWorkspaceSourcesWithGen(ctx, "ws_1", staleGen)
	if stubSrc.stopCalls.Load() != 0 {
		t.Fatalf("stale generation should not stop active source, stopCalls=%d", stubSrc.stopCalls.Load())
	}

	// 3. dispatchGlobalStreamMessage & dispatchGlobalStreamModeration deliver cleanly to ws_1's session
	// (verified via ReadingSession.Metrics) and leave unattached ws_2 untouched.
	rs1 := b.GetStreamSession("sess_1")
	rs2 := b.GetStreamSession("sess_2")
	b.dispatchGlobalStreamMessage("youtube:dQw4w9WgXcQ", session.InboundMessage{
		Source:          "youtube",
		SourceMessageID: "yt-msg-1",
		Actor:           session.ActorRef{Platform: "youtube", ExternalID: "viewer-1", DisplayName: "Viewer"},
		RawText:         "テストメッセージ",
		ReceivedAt:      now,
	})
	b.dispatchGlobalStreamModeration("youtube:dQw4w9WgXcQ", session.ModerationEvent{
		Source:          "youtube",
		TargetMessageID: "yt-msg-1",
	})
	if m1 := rs1.Metrics(); m1.Enqueued < 1 {
		t.Fatalf("expected dispatchGlobalStreamMessage to enqueue into ws_1 ReadingSession, got %+v", m1)
	}
	if m2 := rs2.Metrics(); m2.Enqueued != 0 || m2.ModCancelled != 0 {
		t.Fatalf("expected unattached ws_2 ReadingSession to remain untouched, got %+v", m2)
	}

	// 4. Updating config_json fingerprint causes reconcile to stop old source and start recreated one.
	recreatedSrc := &stubChatSource{}
	var factoryCalls atomic.Int32
	b.streamSourceFactory = func(sourceKey, ownerAccountID string, binding store.WorkspaceBinding) streamsource.ChatSource {
		factoryCalls.Add(1)
		return recreatedSrc
	}
	if _, err := st.UpsertWorkspaceBindingAtomic(ctx, "owner-1", store.WorkspaceBinding{
		WorkspaceID: "ws_1", Platform: "youtube", ExternalID: "dQw4w9WgXcQ", Role: "source", Enabled: true,
		ConfigJSON: `{"api_key":"key-v2"}`, UpdatedAt: now.Add(time.Second),
	}, 5, nil); err != nil {
		t.Fatalf("update binding config_json: %v", err)
	}
	genRecreate := b.markWorkspaceDemand("ws_1", true)
	b.reconcileWorkspaceSourcesWithGen(ctx, "ws_1", genRecreate)
	if stubSrc.stopCalls.Load() != 1 {
		t.Fatalf("expected config_json change to stop previous source once, got %d", stubSrc.stopCalls.Load())
	}
	if factoryCalls.Load() != 1 || recreatedSrc.startCalls.Load() != 1 {
		t.Fatalf("expected recreated source built and started once, got factory=%d starts=%d", factoryCalls.Load(), recreatedSrc.startCalls.Load())
	}
	b.stopWorkspaceSources("ws_1")
	if recreatedSrc.stopCalls.Load() != 1 {
		t.Fatalf("expected recreated source stopped cleanly, got %d", recreatedSrc.stopCalls.Load())
	}
}

// GO-04, OBS-02 & BUG-01: After OBS disconnect and streamIdleGrace elapsing, idle ReadingSessions are
// closed and removed from b.streamSessions while preserving bounded NextSeq/SeenMsgHashes
// snapshots in b.restoredStreams so reconnect resumes monotonically without goroutine leaks.
// Concurrent reconnects during reaping must never have their live Coordinator demand wiped or receive 4010.
func TestStreamManagerIdleSessionReapingAndMonotonicRestore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close(ctx) }()

	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote}}, st, nil, nil)
	b.streamIdleGrace = 35 * time.Millisecond
	defer func() { _ = b.Shutdown(ctx) }()

	rs, _ := b.EnsureStreamSession(ctx, "sess_reap", "ws_reap")
	if rs == nil {
		t.Fatal("expected non-nil ReadingSession")
	}
	rs.SeedUtteranceSeq(42)
	rs.SeedSeenMsgHashes([]string{"hash-abc"})

	// OBS-02: Passing a stale non-zero ClientCount when obsHub actually has 0 clients must NOT
	// keep workspace demand alive; handleOBSClientCountChanged must trust obsHub.ClientCount (0)
	// and schedule idle reaping.
	b.handleOBSClientCountChanged(obs.SessionClientChange{
		SessionID:   "sess_reap",
		WorkspaceID: "ws_reap",
		ClientCount: 1, // stale snapshot — real hub count is 0
	})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if b.GetStreamSession("sess_reap") == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if b.GetStreamSession("sess_reap") != nil {
		t.Fatal("GO-04 regression: expected idle ReadingSession to be reaped after streamIdleGrace")
	}

	// Reconnecting must restore NextSeq (42) and SeenMsgHashes from b.restoredStreams.
	rs2, _ := b.EnsureStreamSession(ctx, "sess_reap", "ws_reap")
	if rs2 == nil {
		t.Fatal("expected new ReadingSession on reconnect")
	}
	if got := rs2.CurrentUtteranceSeq(); got != 42 {
		t.Fatalf("expected restored monotonic NextSeq=42 after reap, got %d", got)
	}
	if hashes := rs2.SeenMsgHashes(); len(hashes) != 1 || hashes[0] != "hash-abc" {
		t.Fatalf("expected restored SeenMsgHashes=[hash-abc], got %v", hashes)
	}

	// BUG-01: Coordinator.RemoveStreamSessionIfInactive must NOT wipe demand for an audible session
	// (simulating an OBS client reconnecting right after reapIdleWorkspaceSessions releases streamMu).
	key := session.StreamSessionKey("ws_reap", "sess_reap")
	b.coordinator.SetStreamSession(key, session.StreamDemand{Audible: true})
	b.reapIdleWorkspaceSessions("ws_reap")
	if got := b.coordinator.TotalActiveSessions(); got != 1 {
		t.Fatalf("BUG-01 regression: reapIdleWorkspaceSessions wiped audible Coordinator demand (want 1, got %d)", got)
	}
	// Once genuinely non-audible, RemoveStreamSessionIfInactive removes it cleanly.
	b.coordinator.SetStreamSession(key, session.StreamDemand{Audible: false})
	b.coordinator.RemoveStreamSessionIfInactive(key)
	if got := b.coordinator.TotalActiveSessions(); got != 0 {
		t.Fatalf("expected inactive stream session to be removed, got TotalActiveSessions=%d", got)
	}

	// Verify b.restoredStreams stays strictly bounded at maxRestoredStreams.
	b.streamMu.Lock()
	for i := range maxRestoredStreams + 20 {
		b.saveRestoredStreamLocked(HandoffStreamSession{
			SessionID:   "bounded_" + string(rune('A'+i%26)) + "_" + time.Duration(i).String(),
			WorkspaceID: "ws_bound",
			NextSeq:     uint64(i),
		})
	}
	gotLen := len(b.restoredStreams)
	b.streamMu.Unlock()
	if gotLen > maxRestoredStreams {
		t.Fatalf("expected restoredStreams bounded to <=%d, got %d", maxRestoredStreams, gotLen)
	}
}

func TestParseYouTubeBindingConfigAndBuildStreamSource(t *testing.T) {
	t.Parallel()

	if k, g := parseYouTubeBindingConfig(""); k != "" || g != "" {
		t.Fatalf("empty config = (%q, %q)", k, g)
	}
	if k, g := parseYouTubeBindingConfig("{}"); k != "" || g != "" {
		t.Fatalf("empty object = (%q, %q)", k, g)
	}
	if k, g := parseYouTubeBindingConfig("{bad-json"); k != "" || g != "" {
		t.Fatalf("malformed json = (%q, %q)", k, g)
	}
	if k, g := parseYouTubeBindingConfig(`{"api_key":"  AIzaTest  ","google_account_id":" g-42 "}`); k != "AIzaTest" || g != "g-42" {
		t.Fatalf("parsed config = (%q, %q), want (AIzaTest, g-42)", k, g)
	}

	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote}}, nil, nil, nil)
	defer func() { _ = b.Shutdown(context.Background()) }()

	// Missing TwitchClientID/token client returns nil safely.
	if src := b.buildStreamSource("twitch:123", "owner-1", store.WorkspaceBinding{Platform: "twitch", ExternalID: "123"}); src != nil {
		t.Fatalf("expected nil twitch source when token client missing, got %v", src)
	}
	// Missing YouTube BYO key and token client returns nil safely.
	if src := b.buildStreamSource("youtube:UC1", "owner-1", store.WorkspaceBinding{Platform: "youtube", ExternalID: "UC1"}); src != nil {
		t.Fatalf("expected nil youtube source when both BYO key and token client missing, got %v", src)
	}
	// Valid YouTube BYO API key builds a real YouTubeLiveChatSource without token client.
	src := b.buildStreamSource("youtube:UC1234567890123456789012", "owner-1", store.WorkspaceBinding{
		Platform:   "youtube",
		ExternalID: "UC1234567890123456789012",
		ConfigJSON: `{"api_key":"AIzaValidKey"}`,
	})
	if src == nil {
		t.Fatal("expected non-nil YouTube source when BYO api_key is configured")
	}
	st := src.Status()
	if st.Platform != "youtube" || st.ExternalID != "UC1234567890123456789012" {
		t.Fatalf("unexpected YouTube source status: %+v", st)
	}
}
