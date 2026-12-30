package obs

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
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
	if err == nil || !websocket.IsCloseError(err, CloseCodeUnauthorized) {
		t.Fatalf("expected close 4001 for bad token, got %v", err)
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

func TestHubSecurityLimitsRevocationAndLeaderDisconnectCancel(t *testing.T) {
	t.Parallel()

	// 1. ValidateRawTokenSyntax enforces trimmed length in [16, 256].
	if ValidateRawTokenSyntax("") || ValidateRawTokenSyntax("   too-short   ") || ValidateRawTokenSyntax(strings.Repeat("a", 257)) {
		t.Fatal("expected invalid OBS raw tokens rejected")
	}
	if !ValidateRawTokenSyntax("obs-valid-token-0123456789abcdef") {
		t.Fatal("expected valid OBS raw token accepted")
	}

	// 2. AuthTimeout closes silent pre-auth socket promptly without registering a client.
	token := "obs-revoke-test-token-0123456789"
	hash := HashOBSToken(token)
	auth := &stubTokenAuth{
		byHash: map[string]*store.StreamSession{
			hash: {SessionID: "sess_rev", WorkspaceID: "ws_rev"},
		},
	}
	hub := NewHub(HubConfig{
		Authenticator: auth,
		AuthTimeout:   80 * time.Millisecond,
	})
	srv := httptest.NewServer(hub)
	defer srv.Close()

	silentConn, _, err := websocket.DefaultDialer.Dial(wsURL(srv), nil)
	if err != nil {
		t.Fatalf("dial silent pre-auth: %v", err)
	}
	defer silentConn.Close()
	_ = silentConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := silentConn.ReadMessage(); err == nil {
		t.Fatal("expected silent pre-auth connection closed after AuthTimeout")
	}

	// 3. RevokeTokenHashAndDisconnect kicks active clients holding the revoked token hash.
	conn1, _ := dialAndAuth(t, wsURL(srv), ClientMessage{Type: "auth", Token: token, Visible: boolPtr(true), Caps: ClientCaps{WebCodecs: true}})
	defer conn1.Close()
	hub.RevokeTokenHashAndDisconnect("sess_rev", hash, CloseCodeUnauthorized, "token rotated")
	_ = conn1.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := conn1.ReadMessage(); err == nil {
		t.Fatal("expected revoked token connection to close")
	}
	deadline := time.Now().Add(2 * time.Second)
	for hub.ClientCount("sess_rev") != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := hub.ClientCount("sess_rev"); got != 0 {
		t.Fatalf("expected 0 clients after revocation, got %d", got)
	}

	// 4. OBSSink mid-utterance leader disconnect emits cancel_utterance to remaining caption follower.
	token2 := "obs-cancel-test-token-0123456789"
	auth.byHash[HashOBSToken(token2)] = &store.StreamSession{SessionID: "sess_cancel", WorkspaceID: "ws_cancel"}
	leaderConn, _ := dialAndAuth(t, wsURL(srv), ClientMessage{Type: "auth", Token: token2, Visible: boolPtr(true), Caps: ClientCaps{WebCodecs: true}})
	defer leaderConn.Close()
	followerConn, _ := dialAndAuth(t, wsURL(srv), ClientMessage{Type: "auth", Token: token2, Visible: boolPtr(false), Caps: ClientCaps{WebCodecs: true}})
	defer followerConn.Close()

	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseStream := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseStream()

	stream := newGatedOpusStream(DefaultWebCodecsBatchFrames, DefaultWebCodecsBatchFrames*2, release)
	sink := NewOBSSink(hub, "sess_cancel")
	playDone := make(chan error, 1)
	go func() {
		playDone <- sink.PlayStream(context.Background(), session.UtteranceMeta{
			UtteranceSeq:  77,
			VolumePercent: 100,
			CaptionText:   "aborted caption",
		}, stream)
	}()

	// Wait until leader receives utterance_start AND the first binary Opus batch (utterance truly mid-flight).
	var gotStart, gotBatch bool
	for !(gotStart && gotBatch) {
		_ = leaderConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		mt, raw, rErr := leaderConn.ReadMessage()
		if rErr != nil {
			t.Fatalf("read mid-flight leader frame (gotStart=%v gotBatch=%v): %v", gotStart, gotBatch, rErr)
		}
		if mt == websocket.TextMessage {
			var env map[string]any
			_ = json.Unmarshal(raw, &env)
			if env["type"] == "utterance_start" && env["seq"] == float64(77) {
				gotStart = true
			}
		} else if mt == websocket.BinaryMessage && len(raw) > 0 && raw[0] == BinaryKindRawOpusBatch {
			gotBatch = true
		}
	}

	// Disconnect audible leader mid-utterance and wait until Hub evicts it before releasing batch 2.
	_ = leaderConn.Close()
	evictDeadline := time.Now().Add(2 * time.Second)
	for hub.ClientCount("sess_cancel") != 1 && time.Now().Before(evictDeadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := hub.ClientCount("sess_cancel"); got != 1 {
		t.Fatalf("expected 1 remaining client (follower) after leader disconnect, got %d", got)
	}

	releaseStream()
	select {
	case pErr := <-playDone:
		if pErr != nil {
			t.Fatalf("PlayStream mid-utterance disconnect returned error: %v", pErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for PlayStream to finish after leader disconnect")
	}

	gotCancel := false
	for range 6 {
		_ = followerConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, raw, rErr := followerConn.ReadMessage()
		if rErr != nil {
			t.Fatalf("read follower cancel_utterance: %v", rErr)
		}
		var env map[string]any
		_ = json.Unmarshal(raw, &env)
		if env["type"] == "utterance_end" {
			t.Fatalf("follower must NOT receive utterance_end after mid-utterance leader disconnect: %s", string(raw))
		}
		if env["type"] == "cancel_utterance" && env["seq"] == float64(77) {
			gotCancel = true
			break
		}
	}
	if !gotCancel {
		t.Fatal("expected cancel_utterance(seq=77) broadcast to follower when leader disconnects mid-utterance")
	}
}

type gatedOpusStream struct {
	mu          sync.Mutex
	emitted     int
	batch1Limit int
	totalLimit  int
	release     <-chan struct{}
	done        chan struct{}
	doneOnce    sync.Once
}

func newGatedOpusStream(batch1Limit, totalLimit int, release <-chan struct{}) *gatedOpusStream {
	return &gatedOpusStream{
		batch1Limit: batch1Limit,
		totalLimit:  totalLimit,
		release:     release,
		done:        make(chan struct{}),
	}
}

func (s *gatedOpusStream) WaitPrebuffer(ctx context.Context, minFrames int) error {
	if minFrames <= s.batch1Limit {
		return nil
	}
	select {
	case <-s.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *gatedOpusStream) TryNextFrame() ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.emitted < s.batch1Limit {
		s.emitted++
		return []byte{0xF8, 0xFF, 0xFE}, true, nil
	}
	select {
	case <-s.release:
	default:
		return nil, false, nil
	}
	if s.emitted < s.totalLimit {
		s.emitted++
		return []byte{0xF8, 0xFF, 0xFE}, true, nil
	}
	s.doneOnce.Do(func() { close(s.done) })
	return nil, false, io.EOF
}

func (s *gatedOpusStream) UpstreamDone() <-chan struct{} { return s.done }
func (s *gatedOpusStream) UpstreamErr() error            { return nil }
func (s *gatedOpusStream) TotalFrames() (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.emitted, s.emitted >= s.totalLimit
}
func (s *gatedOpusStream) LastUpstreamProgressUnixNano() int64 { return time.Now().UnixNano() }
func (s *gatedOpusStream) Close()                              { s.doneOnce.Do(func() { close(s.done) }) }

// Verify concurrent ServeHTTP registration and CloseAllForHandoff never panic on WaitGroup reuse or leak goroutines.
func TestHubConcurrentServeHTTPAndCloseAllForHandoff(t *testing.T) {
	t.Parallel()
	token := "obs-race-token-0123456789abcdef"
	auth := &stubTokenAuth{
		byHash: map[string]*store.StreamSession{
			HashOBSToken(token): {SessionID: "sess_race", WorkspaceID: "ws_race"},
		},
	}

	for range 8 {
		hub := NewHub(HubConfig{
			Authenticator: auth,
			PingInterval:  500 * time.Millisecond,
		})
		srv := httptest.NewServer(hub)

		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				conn, _, err := websocket.DefaultDialer.Dial(wsURL(srv), nil)
				if err != nil {
					return
				}
				_ = conn.WriteJSON(ClientMessage{Type: "auth", Token: token, Caps: ClientCaps{WebCodecs: true}})
				_ = conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
				_, _, _ = conn.ReadMessage()
				_ = conn.Close()
			})
		}
		time.Sleep(5 * time.Millisecond)
		hub.CloseAllForHandoff(context.Background())
		wg.Wait()
		srv.Close()
	}
}

// Verify every OnClientCountChanged callback receives the live authoritative ClientCount even under concurrent connect/disconnect.
func TestHubClientCountCallbacksReflectLiveCount(t *testing.T) {
	t.Parallel()
	token := "obs-order-token-0123456789abcdef"
	auth := &stubTokenAuth{
		byHash: map[string]*store.StreamSession{
			HashOBSToken(token): {SessionID: "sess_order", WorkspaceID: "ws_order"},
		},
	}

	var (
		mu       sync.Mutex
		observed []int
		inCB     atomic.Int32
	)
	hub := NewHub(HubConfig{
		Authenticator: auth,
		PingInterval:  500 * time.Millisecond,
		OnClientCountChanged: func(ch SessionClientChange) {
			if inCB.Add(1) == 1 {
				time.Sleep(25 * time.Millisecond)
			}
			mu.Lock()
			observed = append(observed, ch.ClientCount)
			mu.Unlock()
		},
	})
	srv := httptest.NewServer(hub)
	defer srv.Close()

	c1, _ := dialAndAuth(t, wsURL(srv), ClientMessage{Type: "auth", Token: token, Caps: ClientCaps{WebCodecs: true}})
	c2, _ := dialAndAuth(t, wsURL(srv), ClientMessage{Type: "auth", Token: token, Caps: ClientCaps{WebCodecs: true}})
	_ = c1.Close()
	_ = c2.Close()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if hub.ClientCount("sess_order") == 0 {
			mu.Lock()
			last := -1
			if len(observed) > 0 {
				last = observed[len(observed)-1]
			}
			mu.Unlock()
			if last == 0 {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	t.Fatalf("expected final OnClientCountChanged to reflect live count 0, observed=%v live=%d", observed, hub.ClientCount("sess_order"))
}

func TestHubLeaderInfoDisconnectActiveSessionsAndGenerateToken(t *testing.T) {
	t.Parallel()

	t1, err := GenerateOBSToken()
	if err != nil || !ValidateRawTokenSyntax(t1) {
		t.Fatalf("GenerateOBSToken 1 invalid syntax: len=%d err=%v", len(t1), err)
	}
	if raw1, decErr := hex.DecodeString(t1); decErr != nil || len(raw1) < 16 {
		t.Fatalf("GenerateOBSToken 1 must decode as >=128-bit hex: bytes=%d err=%v", len(raw1), decErr)
	}
	t2, err := GenerateOBSToken()
	if err != nil || !ValidateRawTokenSyntax(t2) || t2 == t1 {
		t.Fatalf("GenerateOBSToken 2 must be valid and distinct from token 1: err=%v", err)
	}
	if raw2, decErr := hex.DecodeString(t2); decErr != nil || len(raw2) < 16 {
		t.Fatalf("GenerateOBSToken 2 must decode as >=128-bit hex: bytes=%d err=%v", len(raw2), decErr)
	}

	auth := &stubTokenAuth{
		byHash: map[string]*store.StreamSession{
			HashOBSToken(t1): {SessionID: "sess_info", WorkspaceID: "ws_info"},
		},
	}
	hub := NewHub(HubConfig{Authenticator: auth, PingInterval: time.Second})
	srv := httptest.NewServer(hub)
	defer srv.Close()

	if hub.IsDraining() {
		t.Fatal("fresh hub must not be draining")
	}
	if _, _, ok := hub.LeaderInfo("sess_info"); ok {
		t.Fatal("expected no leader before connection")
	}

	conn, _ := dialAndAuth(t, wsURL(srv), ClientMessage{Type: "auth", Token: t1, Visible: boolPtr(true), Caps: ClientCaps{WebCodecs: true}})
	defer conn.Close()

	leaderID, webcodecs, ok := hub.LeaderInfo("sess_info")
	if !ok || leaderID == 0 || !webcodecs {
		t.Fatalf("LeaderInfo = (%d, %v, %v), want active WebCodecs leader", leaderID, webcodecs, ok)
	}
	activeIDs := hub.ActiveSessionIDs()
	if len(activeIDs) != 1 || activeIDs[0] != "sess_info" {
		t.Fatalf("ActiveSessionIDs = %v, want [sess_info]", activeIDs)
	}

	sink := NewOBSSink(hub, "sess_info")
	if sink.Kind() != "obs_ws" || sink.ActiveClientCount() != 1 {
		t.Fatalf("unexpected OBSSink Kind=%q ActiveClientCount=%d", sink.Kind(), sink.ActiveClientCount())
	}
	if err := sink.Close(context.Background()); err != nil {
		t.Fatalf("OBSSink.Close: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("expected client connection closed after OBSSink.Close / DisconnectSession")
	}
	deadline := time.Now().Add(2 * time.Second)
	for hub.ClientCount("sess_info") != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if hub.ClientCount("sess_info") != 0 {
		t.Fatalf("expected 0 clients after DisconnectSession, got %d", hub.ClientCount("sess_info"))
	}

	if err := hub.CloseAllForHandoff(context.Background()); err != nil {
		t.Fatalf("CloseAllForHandoff: %v", err)
	}
	if !hub.IsDraining() {
		t.Fatal("expected hub.IsDraining() == true after CloseAllForHandoff")
	}
}
