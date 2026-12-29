package bot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/liria24/voicett/internal/obs"
	"github.com/liria24/voicett/internal/server"
	"github.com/liria24/voicett/internal/session"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

func TestHandoffStateVersion1And2BidirectionalCompatibility(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	dir := t.TempDir()

	// Version 1 with additive StreamSessions must be accepted by CanResume and HasResumableStreams.
	v1 := HandoffState{
		Version: 1,
		SavedAt: now,
		Gateway: HandoffGatewayState{SessionID: "gw-1", Sequence: 42},
		StreamSessions: []HandoffStreamSession{
			{SessionID: "sess_1", WorkspaceID: "ws_1", NextSeq: 12, SeenMsgHashes: []string{"abc123"}},
		},
	}
	if err := WriteHandoffState(dir, v1); err != nil {
		t.Fatalf("WriteHandoffState v1: %v", err)
	}
	loaded1, err := ConsumeHandoffState(dir)
	if err != nil || loaded1 == nil || !loaded1.CanResume(now) || !loaded1.HasResumableStreams(now) {
		t.Fatalf("v1 compatibility failed: loaded=%+v err=%v", loaded1, err)
	}
	if len(loaded1.StreamSessions) != 1 || loaded1.StreamSessions[0].NextSeq != 12 {
		t.Fatalf("unexpected v1 stream sessions: %+v", loaded1.StreamSessions)
	}

	// Version 2 snapshot (e.g. rollback from a newer binary) must also be accepted seamlessly.
	v2 := v1
	v2.Version = 2
	if err := WriteHandoffState(dir, v2); err != nil {
		t.Fatalf("WriteHandoffState v2: %v", err)
	}
	loaded2, err := ConsumeHandoffState(dir)
	if err != nil || loaded2 == nil || !loaded2.CanResume(now) || !loaded2.HasResumableStreams(now) {
		t.Fatalf("v2 rollback compatibility failed: loaded=%+v err=%v", loaded2, err)
	}

	// Unsupported version (e.g. 99) must still be rejected.
	v99 := v1
	v99.Version = 99
	if err := WriteHandoffState(dir, v99); err != nil {
		t.Fatalf("WriteHandoffState v99: %v", err)
	}
	if _, err := ConsumeHandoffState(dir); err == nil {
		t.Fatal("expected error for unsupported handoff version 99")
	}
}

func TestBotPriority20OBSHandoffPrivacyAndRestartRestore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dataDir := t.TempDir()

	st, err := store.Open(ctx, dataDir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() {
		cCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = st.Close(cCtx)
	}()

	rawToken := "obs-handoff-secret-token-9876543210"
	if err := st.UpsertWorkspace(ctx, store.Workspace{
		WorkspaceID:     "ws_handoff",
		Kind:            store.WorkspaceKindStreamChannel,
		DefaultProvider: speech.ProviderVoicevox,
		DefaultStyleID:  3,
		SpeedScale:      1.15,
		VolumePercent:   80,
		MaxChars:        60,
	}); err != nil {
		t.Fatalf("UpsertWorkspace: %v", err)
	}
	if err := st.UpsertStreamSession(ctx, store.StreamSession{
		SessionID:    "sess_handoff",
		WorkspaceID:  "ws_handoff",
		OBSTokenHash: obs.HashOBSToken(rawToken),
		Status:       store.StreamStatusActive,
		SpeakerMode:  store.SpeakerModeFixed,
	}); err != nil {
		t.Fatalf("UpsertStreamSession: %v", err)
	}

	b1 := NewBot(Config{
		DataDir:  dataDir,
		Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: "http://127.0.0.1:1"},
	}, st, nil, nil)

	httpSrv := server.NewServer(server.Config{
		Addr: ":0",
		HealthMetaProvider: func() server.HealthMeta {
			return server.HealthMeta{BootMode: b1.BootMode(), Draining: b1.Draining()}
		},
	}, nil, nil)
	httpSrv.SetHandlers(server.Handlers{
		OBSWebSocket: b1.OBSHub().ServeHTTP,
	})
	ts := httptest.NewServer(httpSrv.Handler())
	defer ts.Close()

	// Connect an OBS Browser Source over GET /v1/obs/ws.
	wsAddr := "ws" + strings.TrimPrefix(ts.URL, "http") + "/v1/obs/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsAddr, nil)
	if err != nil {
		t.Fatalf("dial /v1/obs/ws: %v", err)
	}
	defer conn.Close()
	if err := conn.WriteJSON(obs.ClientMessage{
		Type:  "auth",
		Token: rawToken,
		Caps:  obs.ClientCaps{WebCodecs: true},
	}); err != nil {
		t.Fatalf("write auth: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, readyRaw, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read ready: %v", err)
	}
	var ready obs.ServerReadyMessage
	if err := json.Unmarshal(readyRaw, &ready); err != nil || ready.Type != "ready" || !ready.AudibleLeader {
		t.Fatalf("unexpected ready: %s err=%v", string(readyRaw), err)
	}

	// Wait for Bot.handleOBSClientCountChanged to register stream session and mark coordinator awake.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && b1.ActiveSessionCount() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if b1.ActiveSessionCount() != 1 {
		t.Fatalf("expected ActiveSessionCount=1 when OBS connected, got %d", b1.ActiveSessionCount())
	}

	rs := b1.GetStreamSession("sess_handoff")
	if rs == nil {
		t.Fatal("expected stream ReadingSession created automatically on OBS connect")
	}
	rs.SeedUtteranceSeq(25)
	// Enqueue one message with a unique SourceMessageID (and secret raw text that MUST NOT hit disk).
	const secretChatText = "秘密の視聴者チャット本文絶対保存禁止"
	rs.Enqueue(ctx, session.InboundMessage{
		Source:          "twitch",
		SourceMessageID: "twitch-msg-unique-777",
		Actor:           session.ActorRef{Platform: "twitch", ExternalID: "viewer_99", DisplayName: "SecretViewer"},
		RawText:         secretChatText,
	})

	// Run Priority 20 Shutdown -> must broadcast drain_notice, persist handoff.json (ZERO raw text),
	// reject new /v1/obs/ws with 503, and close hijacked OBS WS with Close 4000.
	sdCtx, sdCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer sdCancel()
	if err := b1.Shutdown(sdCtx); err != nil {
		t.Fatalf("b1.Shutdown: %v", err)
	}

	// Verify /v1/obs/ws now returns HTTP 503 Service Unavailable while draining.
	_, resp503, dialErr := websocket.DefaultDialer.Dial(wsAddr, nil)
	if dialErr == nil || resp503 == nil || resp503.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected HTTP 503 after Shutdown drain, got err=%v resp=%+v", dialErr, resp503)
	}

	// Read remaining frames on conn until Close 4000; verify drain_notice was delivered.
	sawDrainNotice := false
	sawClose4000 := false
	for range 8 {
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		mt, raw, rErr := conn.ReadMessage()
		if rErr != nil {
			if websocket.IsCloseError(rErr, obs.CloseCodeHandoff) {
				sawClose4000 = true
			}
			break
		}
		if mt == websocket.TextMessage {
			var dn obs.ServerDrainNoticeMessage
			if json.Unmarshal(raw, &dn) == nil && dn.Type == "drain_notice" {
				sawDrainNotice = true
			}
		}
	}
	if !sawDrainNotice || !sawClose4000 {
		t.Fatalf("expected drain_notice (%v) and Close 4000 (%v) during Priority 20 Shutdown", sawDrainNotice, sawClose4000)
	}

	// Privacy invariant: handoff.json on disk must NEVER contain raw chat text or display name!
	rawHandoff, err := os.ReadFile(filepath.Join(dataDir, handoffFileName))
	if err != nil {
		t.Fatalf("expected handoff.json persisted for stream session: %v", err)
	}
	if strings.Contains(string(rawHandoff), secretChatText) || strings.Contains(string(rawHandoff), "SecretViewer") {
		t.Fatalf("PRIVACY VIOLATION: raw chat text or display name leaked into handoff.json: %s", string(rawHandoff))
	}

	// Boot a fresh Bot against the same dataDir -> must consume handoff.json and restore NextSeq & SeenMsgHashes.
	b2 := NewBot(Config{
		DataDir:  dataDir,
		Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: "http://127.0.0.1:1"},
	}, st, nil, nil)
	defer func() {
		cCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = b2.Shutdown(cCtx)
	}()
	_, _ = b2.consumeResumableHandoff()

	rs2, _ := b2.EnsureStreamSession(ctx, "sess_handoff", "ws_handoff")
	if rs2.CurrentUtteranceSeq() < 25 {
		t.Fatalf("expected restored utterance seq >= 25, got %d", rs2.CurrentUtteranceSeq())
	}
	if len(rs2.SeenMsgHashes()) == 0 {
		t.Fatal("expected restored SeenMsgHashes from handoff.json")
	}

	// Reconnect an OBS client to b2 and re-enqueue the same SourceMessageID -> must be deduped!
	ts2 := httptest.NewServer(b2.OBSHub())
	defer ts2.Close()
	conn2, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts2.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial b2: %v", err)
	}
	defer conn2.Close()
	_ = conn2.WriteJSON(obs.ClientMessage{Type: "auth", Token: rawToken, LastAckSeq: 25})
	_ = conn2.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _, _ = conn2.ReadMessage()
	if rs2.Enqueue(ctx, session.InboundMessage{
		Source:          "twitch",
		SourceMessageID: "twitch-msg-unique-777",
		Actor:           session.ActorRef{Platform: "twitch", ExternalID: "viewer_99"},
		RawText:         "再送された重複メッセージ",
	}) {
		t.Fatal("expected duplicate SourceMessageID rejected after handoff restore")
	}
	if rs2.Metrics().DroppedDedup != 1 {
		t.Fatalf("expected DroppedDedup=1 after handoff restore, got %+v", rs2.Metrics())
	}
}
