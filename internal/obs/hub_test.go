package obs

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/liria24/voicett/internal/session"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

type stubTokenAuth struct {
	mu     sync.RWMutex
	byHash map[string]*store.StreamSession
}

func (a *stubTokenAuth) GetStreamSessionByTokenHash(_ context.Context, hash string) (*store.StreamSession, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.byHash[hash], nil
}

func makeOpusBlob(nFrames int) []byte {
	pkt := []byte{0xF8, 0xFF, 0xFE}
	buf := make([]byte, 0, nFrames*(4+len(pkt)))
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], uint32(len(pkt)))
	for range nFrames {
		buf = append(buf, hdr[:]...)
		buf = append(buf, pkt...)
	}
	return buf
}

func wsURL(srv *httptest.Server) string {
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

func dialAndAuth(t *testing.T, url string, authMsg ClientMessage) (*websocket.Conn, ServerReadyMessage) {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	if err := conn.WriteJSON(authMsg); err != nil {
		_ = conn.Close()
		t.Fatalf("write auth: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, raw, err := conn.ReadMessage()
	if err != nil {
		_ = conn.Close()
		t.Fatalf("read ready: %v", err)
	}
	var ready ServerReadyMessage
	if err := json.Unmarshal(raw, &ready); err != nil || ready.Type != "ready" {
		_ = conn.Close()
		t.Fatalf("unexpected ready frame: %s err=%v", string(raw), err)
	}
	return conn, ready
}

func boolPtr(v bool) *bool { return &v }

func TestHubAuthLeaderFailoverAudioDeliveryAndDrain(t *testing.T) {
	t.Parallel()
	token := "obs-secret-token-0123456789abcdef"
	auth := &stubTokenAuth{
		byHash: map[string]*store.StreamSession{
			HashOBSToken(token): {
				SessionID:   "sess_obs1",
				WorkspaceID: "ws_obs1",
			},
		},
	}

	var (
		changesMu sync.Mutex
		changes   []SessionClientChange
	)
	hub := NewHub(HubConfig{
		Authenticator: auth,
		PingInterval:  500 * time.Millisecond,
		OnClientCountChanged: func(ch SessionClientChange) {
			changesMu.Lock()
			changes = append(changes, ch)
			changesMu.Unlock()
		},
		NextSeqProvider: func(string) uint64 { return 7 },
	})
	srv := httptest.NewServer(hub)
	defer srv.Close()

	// 1. Invalid token must be rejected with CloseCodeUnauthorized (4001).
	badConn, _, err := websocket.DefaultDialer.Dial(wsURL(srv), nil)
	if err != nil {
		t.Fatalf("dial bad: %v", err)
	}
	_ = badConn.WriteJSON(ClientMessage{Type: "auth", Token: "wrong-token"})
	_ = badConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _, err = badConn.ReadMessage()
	var ce *websocket.CloseError
	if err == nil || !websocket.IsCloseError(err, CloseCodeUnauthorized) {
		t.Fatalf("expected close 4001 for bad token, got %v (ce=%v)", err, ce)
	}
	_ = badConn.Close()

	// 2. Connect Scene A (WebCodecs, visible=true) -> becomes audible leader.
	connA, readyA := dialAndAuth(t, wsURL(srv), ClientMessage{
		Type:       "auth",
		Token:      token,
		LastAckSeq: 5,
		Caps:       ClientCaps{WebCodecs: true},
		Visible:    boolPtr(true),
	})
	defer connA.Close()
	if !readyA.AudibleLeader || !readyA.Resumed || readyA.NextSeq != 7 {
		t.Fatalf("unexpected readyA: %+v", readyA)
	}

	// 3. Connect Scene B (fallback Ogg Opus, visible=false) -> NOT audible leader (prevents echo).
	connB, readyB := dialAndAuth(t, wsURL(srv), ClientMessage{
		Type:    "auth",
		Token:   token,
		Caps:    ClientCaps{WebCodecs: false},
		Visible: boolPtr(false),
	})
	defer connB.Close()
	if readyB.AudibleLeader {
		t.Fatalf("expected Scene B non-leader while Scene A is visible: %+v", readyB)
	}

	// 4. Play utterance via OBSSink -> Scene A receives WebCodecs binary batches (kind=0x01);
	// Scene B receives caption_only JSON and ZERO binary frames!
	sink := NewOBSSink(hub, "sess_obs1")
	if sink.NeedsServerVolumeRescale() {
		t.Fatal("OBSSink must report NeedsServerVolumeRescale() == false")
	}
	err = sink.PlayStream(context.Background(), session.UtteranceMeta{
		UtteranceSeq:    8,
		SourceMessageID: "msg-8",
		VolumePercent:   75,
		CaptionText:     "こんにちは",
		CaptionAuthor:   "ViewerA",
		CreditLabel:     "VOICEVOX:ずんだもん",
	}, speech.NewStaticOpusStream(makeOpusBlob(6)))
	if err != nil {
		t.Fatalf("PlayStream WebCodecs: %v", err)
	}

	// Verify Scene A received: utterance_start(codec=opus, vol=75), 2 binary batches (4+2 frames), utterance_end(6).
	var aFrames int
	var gotStartA, gotEndA bool
	for !gotEndA {
		_ = connA.SetReadDeadline(time.Now().Add(2 * time.Second))
		mt, raw, err := connA.ReadMessage()
		if err != nil {
			t.Fatalf("read Scene A: %v", err)
		}
		if mt == websocket.BinaryMessage {
			seq, _, pkts, err := DecodeRawOpusBatchFrame(raw)
			if err != nil || seq != 8 {
				t.Fatalf("decode Scene A binary: seq=%d err=%v", seq, err)
			}
			aFrames += len(pkts)
		} else {
			var env map[string]any
			_ = json.Unmarshal(raw, &env)
			switch env["type"] {
			case "utterance_start":
				gotStartA = true
				if env["codec"] != "opus" || env["volume_pct"] != float64(75) || env["credit_label"] != "VOICEVOX:ずんだもん" {
					t.Fatalf("unexpected Scene A start: %v", env)
				}
			case "utterance_end":
				gotEndA = true
			}
		}
	}
	if !gotStartA || aFrames != 6 {
		t.Fatalf("Scene A expected start + 6 opus frames, got start=%v frames=%d", gotStartA, aFrames)
	}

	// Verify Scene B received caption_only start + end and ZERO binary frames.
	var gotEndB bool
	for !gotEndB {
		_ = connB.SetReadDeadline(time.Now().Add(2 * time.Second))
		mt, raw, err := connB.ReadMessage()
		if err != nil {
			t.Fatalf("read Scene B: %v", err)
		}
		if mt == websocket.BinaryMessage {
			t.Fatal("non-leader Scene B must NOT receive binary audio frames")
		}
		var env map[string]any
		_ = json.Unmarshal(raw, &env)
		if env["type"] == "utterance_start" && env["codec"] != "caption_only" {
			t.Fatalf("expected Scene B codec=caption_only, got %v", env["codec"])
		}
		if env["type"] == "utterance_end" {
			gotEndB = true
		}
	}

	// 5. Switch visibility: Scene A hidden, Scene B visible -> leader migrates to Scene B (Ogg fallback!).
	_ = connA.WriteJSON(ClientMessage{Type: "client_state", Visible: boolPtr(false)})
	_ = connB.WriteJSON(ClientMessage{Type: "client_state", Visible: boolPtr(true)})

	// Wait until Scene B receives leader_state{audible_leader:true}.
	deadline := time.Now().Add(2 * time.Second)
	promoted := false
	for time.Now().Before(deadline) && !promoted {
		_ = connB.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		_, raw, err := connB.ReadMessage()
		if err != nil {
			t.Fatalf("read Scene B leader_state: %v", err)
		}
		var ls ServerLeaderStateMessage
		if json.Unmarshal(raw, &ls) == nil && ls.Type == "leader_state" && ls.AudibleLeader {
			promoted = true
		}
	}
	if !promoted {
		t.Fatal("Scene B was not promoted to audible leader on visibility switch")
	}

	// Next utterance must deliver whole-utterance Ogg Opus (kind=0x02) to Scene B.
	err = sink.PlayStream(context.Background(), session.UtteranceMeta{
		UtteranceSeq:  9,
		VolumePercent: 100,
	}, speech.NewStaticOpusStream(makeOpusBlob(5)))
	if err != nil {
		t.Fatalf("PlayStream Ogg fallback: %v", err)
	}
	gotOgg := false
	for {
		_ = connB.SetReadDeadline(time.Now().Add(2 * time.Second))
		mt, raw, err := connB.ReadMessage()
		if err != nil {
			t.Fatalf("read Scene B ogg: %v", err)
		}
		if mt == websocket.BinaryMessage {
			seq, total, oggBlob, err := DecodeOggOpusUtteranceFrame(raw)
			if err != nil || seq != 9 || total != 5 || len(oggBlob) < 60 {
				t.Fatalf("invalid Ogg utterance frame: seq=%d total=%d len=%d err=%v", seq, total, len(oggBlob), err)
			}
			pages := parseOggPages(t, oggBlob)
			if len(pages) < 3 {
				t.Fatalf("expected >= 3 Ogg pages, got %d", len(pages))
			}
			gotOgg = true
		} else {
			var env map[string]any
			_ = json.Unmarshal(raw, &env)
			if env["type"] == "utterance_end" {
				break
			}
		}
	}
	if !gotOgg {
		t.Fatal("Scene B did not receive whole-utterance Ogg Opus binary frame")
	}

	// 6. Enforce max 4 connections/session (currently 2 connected -> +2 allowed, 5th gets Close 4008).
	connC, _ := dialAndAuth(t, wsURL(srv), ClientMessage{Type: "auth", Token: token})
	defer connC.Close()
	connD, _ := dialAndAuth(t, wsURL(srv), ClientMessage{Type: "auth", Token: token})
	defer connD.Close()

	conn5, _, err := websocket.DefaultDialer.Dial(wsURL(srv), nil)
	if err != nil {
		t.Fatalf("dial 5th: %v", err)
	}
	_ = conn5.WriteJSON(ClientMessage{Type: "auth", Token: token})
	_ = conn5.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _, err = conn5.ReadMessage()
	if err == nil || !websocket.IsCloseError(err, CloseCodeTooManyConnections) {
		t.Fatalf("expected Close 4008 on 5th connection, got %v", err)
	}
	_ = conn5.Close()

	// 7. Priority 20 Drain: BeginDrain -> HTTP 503 for new upgrades + drain_notice + Close 4000 on CloseAllForHandoff.
	hub.BeginDrain(1500)
	_, resp, err := websocket.DefaultDialer.Dial(wsURL(srv), nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected HTTP 503 during drain, got err=%v resp=%+v", err, resp)
	}

	// Scene B must receive drain_notice.
	_ = connB.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, rawDrain, err := connB.ReadMessage()
	if err != nil {
		t.Fatalf("read drain_notice: %v", err)
	}
	var dn ServerDrainNoticeMessage
	if err := json.Unmarshal(rawDrain, &dn); err != nil || dn.Type != "drain_notice" || dn.ReconnectAfterMs != 1500 {
		t.Fatalf("unexpected drain_notice: %s err=%v", string(rawDrain), err)
	}

	// CloseAllForHandoff must send Close 4000 and cleanly tear down all 4 hijacked sockets.
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer closeCancel()
	if err := hub.CloseAllForHandoff(closeCtx); err != nil {
		t.Fatalf("CloseAllForHandoff: %v", err)
	}
	if hub.ActiveConnections() != 0 {
		t.Fatalf("expected 0 active connections after CloseAllForHandoff, got %d", hub.ActiveConnections())
	}
	_ = connB.SetReadDeadline(time.Now().Add(1 * time.Second))
	_, _, closeErr := connB.ReadMessage()
	if closeErr == nil || !websocket.IsCloseError(closeErr, CloseCodeHandoff) {
		t.Fatalf("expected WS Close 4000 on handoff, got %v", closeErr)
	}
}

func TestHubLongWebCodecsUtteranceAndQueryTokenRejection(t *testing.T) {
	t.Parallel()
	token := "obs-long-utt-token-0123456789abcdef"
	auth := &stubTokenAuth{
		byHash: map[string]*store.StreamSession{
			HashOBSToken(token): {SessionID: "sess_long", WorkspaceID: "ws_long"},
		},
	}
	hub := NewHub(HubConfig{
		Authenticator:      auth,
		ClientSendQueueCap: 8, // intentionally tiny to force backpressure across 100 batches (400 frames = 8s)
		WriteTimeout:       2 * time.Second,
	})
	srv := httptest.NewServer(hub)
	defer srv.Close()

	// Token in query string must be rejected with HTTP 400 (never logged in URLs).
	_, resp400, err := websocket.DefaultDialer.Dial(wsURL(srv)+"?token="+token, nil)
	if err == nil || resp400 == nil || resp400.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 when token passed in query string, got err=%v resp=%+v", err, resp400)
	}

	conn, _ := dialAndAuth(t, wsURL(srv), ClientMessage{
		Type:    "auth",
		Token:   token,
		Caps:    ClientCaps{WebCodecs: true},
		Visible: boolPtr(true),
	})
	defer conn.Close()

	sink := NewOBSSink(hub, "sess_long")
	const wantFrames = 400 // 8.0 seconds -> 100 batches (> ClientSendQueueCap=8)
	playErrCh := make(chan error, 1)
	go func() {
		playErrCh <- sink.PlayStream(context.Background(), session.UtteranceMeta{
			UtteranceSeq:  1,
			VolumePercent: 100,
		}, speech.NewStaticOpusStream(makeOpusBlob(wantFrames)))
	}()

	gotFrames := 0
	gotEnd := false
	for !gotEnd {
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		mt, raw, rErr := conn.ReadMessage()
		if rErr != nil {
			t.Fatalf("long utterance read failed after %d frames (leader must NOT be evicted): %v", gotFrames, rErr)
		}
		if mt == websocket.BinaryMessage {
			_, _, pkts, dErr := DecodeRawOpusBatchFrame(raw)
			if dErr != nil {
				t.Fatalf("decode batch: %v", dErr)
			}
			gotFrames += len(pkts)
		} else {
			var env map[string]any
			_ = json.Unmarshal(raw, &env)
			if env["type"] == "utterance_end" {
				gotEnd = true
			}
		}
	}
	if err := <-playErrCh; err != nil {
		t.Fatalf("PlayStream error: %v", err)
	}
	if gotFrames != wantFrames {
		t.Fatalf("expected %d frames delivered cleanly, got %d", wantFrames, gotFrames)
	}
}

func TestHubSlowClientEvictionDoesNotBlockHealthyClient(t *testing.T) {
	t.Parallel()
	token := "obs-slow-client-token-0123456789"
	auth := &stubTokenAuth{
		byHash: map[string]*store.StreamSession{
			HashOBSToken(token): {SessionID: "sess_slow", WorkspaceID: "ws_slow"},
		},
	}
	hub := NewHub(HubConfig{
		Authenticator:      auth,
		ClientSendQueueCap: 4,
		WriteTimeout:       200 * time.Millisecond,
	})
	srv := httptest.NewServer(hub)
	defer srv.Close()

	// Connect one healthy reader and one stalled reader (which never reads from its TCP socket).
	healthyConn, _ := dialAndAuth(t, wsURL(srv), ClientMessage{Type: "auth", Token: token, Visible: boolPtr(true)})
	defer healthyConn.Close()
	slowConn, _ := dialAndAuth(t, wsURL(srv), ClientMessage{Type: "auth", Token: token, Visible: boolPtr(false)})
	defer slowConn.Close()

	// Send large frames one by one, waiting for healthyConn to receive each frame;
	// slowConn never reads, so its TCP send buffer + sendCh saturate and trigger async eviction
	// without ever stalling or evicting healthyConn.
	payload := strings.Repeat("x", 65536)
	evicted := false
	for i := range 256 {
		hub.BroadcastJSON("sess_slow", ServerUtteranceStartMessage{
			Type:    "utterance_start",
			Seq:     uint64(i + 1),
			Caption: payload,
		})
		_ = healthyConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, _, err := healthyConn.ReadMessage(); err != nil {
			t.Fatalf("healthy client failed at broadcast %d: %v", i, err)
		}
		if hub.ClientCount("sess_slow") == 1 {
			evicted = true
			break
		}
	}
	if !evicted {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && hub.ClientCount("sess_slow") > 1 {
			time.Sleep(15 * time.Millisecond)
		}
	}
	if hub.ClientCount("sess_slow") != 1 {
		t.Fatalf("expected slow client evicted while healthy client stays connected (count=1), got %d", hub.ClientCount("sess_slow"))
	}
}
