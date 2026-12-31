package streamsource

import (
	"context"
	"encoding/json"
	"errors"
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
)

func TestParseTwitchChatMessageEmoteSpansBadgesAndPriority(t *testing.T) {
	raw := `{
		"broadcaster_user_id": "1001",
		"chatter_user_id": "2002",
		"chatter_user_name": "ViewerA",
		"message_id": "msg-abc",
		"message": {
			"text": "こんにちは Kappa Cheer100 すごい！",
			"fragments": [
				{"type": "text", "text": "こんにちは "},
				{"type": "emote", "text": "Kappa"},
				{"type": "text", "text": " "},
				{"type": "cheermote", "text": "Cheer100"},
				{"type": "text", "text": " すごい！"}
			]
		},
		"badges": [
			{"set_id": "moderator"},
			{"set_id": "subscriber"}
		],
		"cheer": {"bits": 100}
	}`

	msg, ok := ParseTwitchChatMessage("ws_1", session.StreamSessionKey("ws_1", "sess_1"), []byte(raw), time.Unix(1700000000, 0).UTC())
	if !ok {
		t.Fatal("expected message to parse")
	}
	if msg.Source != "twitch" || msg.SourceMessageID != "msg-abc" || msg.Actor.ExternalID != "2002" {
		t.Fatalf("unexpected envelope: %+v", msg)
	}
	if msg.Priority != 1 {
		t.Fatalf("cheer message expected priority 1, got %d", msg.Priority)
	}
	if msg.Actor.RoleFlags&session.RoleModerator == 0 || msg.Actor.RoleFlags&session.RoleSubscriber == 0 {
		t.Fatalf("unexpected role flags: %v", msg.Actor.RoleFlags)
	}
	if len(msg.EmoteSpans) != 2 {
		t.Fatalf("expected 2 emote/cheermote spans, got %d (%+v)", len(msg.EmoteSpans), msg.EmoteSpans)
	}
	// Strip emote spans using speech.SanitizeLivestreamText and verify clean Japanese text remains.
	opts := speech.DefaultLivestreamSanitizeOptions()
	opts.EmoteSpans = msg.EmoteSpans
	cleaned := speech.SanitizeLivestreamText(msg.RawText, opts)
	if cleaned != "こんにちは すごい！" {
		t.Fatalf("expected emotes stripped cleanly, got %q", cleaned)
	}
}

func TestTwitchEventSubPreConnectFetchReconnectAndModeration(t *testing.T) {
	t.Parallel()
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}

	var (
		mu              sync.Mutex
		order           []string
		wsActive        atomic.Int32
		maxSimultaneous atomic.Int32
		connNum         atomic.Int32
		subsCreated     []string
		got401Once      atomic.Bool
		subOnce         sync.Once
	)
	allSubscribed := make(chan struct{})

	var wsServerURL string
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := connNum.Add(1)
		cur := wsActive.Add(1)
		for {
			prev := maxSimultaneous.Load()
			if cur <= prev || maxSimultaneous.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer wsActive.Add(-1)

		mu.Lock()
		order = append(order, "ws_dial")
		mu.Unlock()

		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()

		// Send session_welcome immediately.
		sid := "sess_ws_1"
		if n == 2 {
			sid = "sess_ws_2"
		}
		_ = conn.WriteJSON(map[string]any{
			"metadata": map[string]any{"message_id": "welcome-" + sid, "message_type": "session_welcome"},
			"payload": map[string]any{
				"session": map[string]any{
					"id":                        sid,
					"status":                    "connected",
					"keepalive_timeout_seconds": 30,
				},
			},
		})

		if n == 1 {
			// Wait deterministically for all 4 Helix subscriptions to succeed before sending notification + reconnect.
			select {
			case <-allSubscribed:
			case <-time.After(3 * time.Second):
				return
			}
			_ = conn.WriteJSON(map[string]any{
				"metadata": map[string]any{
					"message_id":        "notif-1",
					"message_type":      "notification",
					"subscription_type": "channel.chat.message",
				},
				"payload": map[string]any{
					"event": map[string]any{
						"broadcaster_user_id": "1001",
						"chatter_user_id":     "2002",
						"chatter_user_name":   "Viewer1",
						"message_id":          "chat-1",
						"message":             map[string]any{"text": "おはよう"},
					},
				},
			})
			_ = conn.WriteJSON(map[string]any{
				"metadata": map[string]any{
					"message_id":   "reconn-1",
					"message_type": "session_reconnect",
				},
				"payload": map[string]any{
					"session": map[string]any{
						"id":            sid,
						"reconnect_url": wsServerURL + "/ws2",
					},
				},
			})
			// Keep reading until client closes the old connection cleanly.
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}

		// Second connection (after session_reconnect) delivers a moderation event.
		_ = conn.WriteJSON(map[string]any{
			"metadata": map[string]any{
				"message_id":        "notif-2",
				"message_type":      "notification",
				"subscription_type": "channel.chat.message_delete",
			},
			"payload": map[string]any{
				"event": map[string]any{
					"message_id": "chat-1",
				},
			},
		})
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer wsServer.Close()
	wsServerURL = "ws" + strings.TrimPrefix(wsServer.URL, "http")

	helixServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Client-Id") != "cid-test" {
			http.Error(w, "missing client id", http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Authorization") == "Bearer expired_tok" && got401Once.CompareAndSwap(false, true) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var body struct {
			Type string `json:"type"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		subsCreated = append(subsCreated, body.Type)
		doneSubs := len(subsCreated) == len(twitchEventSubSpecs)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"data":[]}`))
		if doneSubs {
			subOnce.Do(func() { close(allSubscribed) })
		}
	}))
	defer helixServer.Close()

	tokens := &sharedStubTokenProvider{
		tokens: []string{"expired_tok", "fresh_tok"},
		onTokenCall: func() {
			mu.Lock()
			order = append(order, "token_fetch")
			mu.Unlock()
		},
	}

	msgCh := make(chan session.InboundMessage, 4)
	modCh := make(chan session.ModerationEvent, 4)

	src := NewTwitchEventSubSource(TwitchConfig{
		WorkspaceID:       "ws_1",
		SessionKey:        session.StreamSessionKey("ws_1", "sess_1"),
		BroadcasterUserID: "1001",
		ExpectedUserID:    "usr_alice",
		TwitchClientID:    "cid-test",
		WSURL:             wsServerURL + "/ws1",
		HelixBaseURL:      helixServer.URL,
		TokenProvider:     tokens,
		HTTPClient:        helixServer.Client(),
		OnMessage:         func(m session.InboundMessage) { msgCh <- m },
		OnModeration:      func(m session.ModerationEvent) { modCh <- m },
		BackoffInitial:    50 * time.Millisecond,
		BackoffMax:        200 * time.Millisecond,
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src.Start(ctx)

	select {
	case m := <-msgCh:
		if m.RawText != "おはよう" || m.SourceMessageID != "chat-1" {
			t.Fatalf("unexpected inbound message: %+v", m)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for chat notification")
	}

	select {
	case mod := <-modCh:
		if mod.TargetMessageID != "chat-1" {
			t.Fatalf("unexpected moderation event: %+v", mod)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for post-reconnect moderation notification")
	}

	// Verify old WS was closed promptly so only 1 active WS remains after reconnect.
	deadline := time.Now().Add(time.Second)
	for wsActive.Load() > 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := wsActive.Load(); got != 1 {
		t.Fatalf("expected 1 active WS after reconnect handoff, got %d", got)
	}
	if maxSimultaneous.Load() > 2 {
		t.Fatalf("max simultaneous WS exceeded 2 during reconnect: %d", maxSimultaneous.Load())
	}

	src.Stop()

	mu.Lock()
	defer mu.Unlock()
	if len(order) < 2 || order[0] != "token_fetch" || order[1] != "ws_dial" {
		t.Fatalf("H4 violation: token must be fetched BEFORE ws dial, got order=%v", order)
	}
	if len(subsCreated) != 4 {
		t.Fatalf("expected all 4 EventSub subscriptions created after 401 refresh retry, got %v", subsCreated)
	}
	if tokens.forceCalls != 1 {
		t.Fatalf("expected exactly 1 forced token refresh on Helix 401, got %d", tokens.forceCalls)
	}
}

func TestTwitchIsAllowedReconnectURLSSRF(t *testing.T) {
	t.Parallel()
	prod := NewTwitchEventSubSource(TwitchConfig{})
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{"official default host", "wss://eventsub.wss.twitch.tv/ws?keepalive_timeout_seconds=30", true},
		{"official subdomain with 443", "wss://cell-a.wss.twitch.tv:443/ws", true},
		{"case-insensitive scheme and host", "WSS://CELL-B.WSS.TWITCH.TV/ws", true},
		{"reject plaintext ws", "ws://eventsub.wss.twitch.tv/ws", false},
		{"reject non-443 port", "wss://eventsub.wss.twitch.tv:8443/ws", false},
		{"reject userinfo bypass", "wss://eventsub.wss.twitch.tv@evil.example/ws", false},
		{"reject private loopback", "wss://127.0.0.1/ws", false},
		{"reject suffix spoofing without dot", "wss://evilwss.twitch.tv/ws", false},
		{"reject unrelated host", "wss://attacker.example/ws", false},
		{"reject empty host", "wss:///ws", false},
		{"reject unparseable url", "://bad", false},
	}
	for _, tc := range cases {
		if got := prod.isAllowedReconnectURL(tc.raw); got != tc.want {
			t.Errorf("%s (%q): got %v, want %v", tc.name, tc.raw, got, tc.want)
		}
	}

	custom := NewTwitchEventSubSource(TwitchConfig{WSURL: "ws://127.0.0.1:18080/ws1"})
	if !custom.isAllowedReconnectURL("ws://127.0.0.1:18080/ws2") {
		t.Fatal("expected custom WSURL same-host reconnect accepted")
	}
	if custom.isAllowedReconnectURL("ws://127.0.0.1:19999/ws2") || custom.isAllowedReconnectURL("wss://eventsub.wss.twitch.tv/ws") {
		t.Fatal("expected custom WSURL mismatched host/port rejected")
	}
}

func TestTwitchRequired403AndSelectiveRevocation(t *testing.T) {
	t.Parallel()

	helix403 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"Forbidden","status":403,"message":"missing user:read:chat"}`))
	}))
	defer helix403.Close()

	tokProv := &sharedStubTokenProvider{
		tok: AccessToken{Provider: "twitch", ProviderAccountID: "1001", AccessToken: "tw-tok", ExpiresAt: time.Now().Add(time.Hour)},
	}
	tw := NewTwitchEventSubSource(TwitchConfig{
		WorkspaceID:       "ws_tw",
		BroadcasterUserID: "1001",
		ExpectedUserID:    "user-1",
		TwitchClientID:    "client-1",
		TokenProvider:     tokProv,
		HelixBaseURL:      helix403.URL,
	})
	if err := tw.subscribeAll(context.Background(), "sess-1", "tw-tok"); !errors.Is(err, ErrTokenForbidden) {
		t.Fatalf("expected ErrTokenForbidden on required 403, got %v", err)
	}

	helix401 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer helix401.Close()
	tw401 := NewTwitchEventSubSource(TwitchConfig{
		WorkspaceID:       "ws_tw401",
		BroadcasterUserID: "1001",
		ExpectedUserID:    "user-1",
		TwitchClientID:    "client-1",
		TokenProvider:     tokProv,
		HelixBaseURL:      helix401.URL,
	})
	if err := tw401.subscribeAll(context.Background(), "sess-1", "tw-tok"); !errors.Is(err, ErrTokenRevoked) {
		t.Fatalf("expected ErrTokenRevoked on persistent 401, got %v", err)
	}
	if inv := tokProv.invalidatedSnapshot(); len(inv) != 1 || inv[0] != "twitch:1001:user-1" {
		t.Fatalf("expected persistent 401 to invalidate twitch token, got %v", inv)
	}

	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	gotChat := make(chan string, 1)
	chatDelivered := make(chan struct{}, 1)
	allSubscribed := make(chan struct{})
	var subCount atomic.Int32
	var subOnce sync.Once
	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.WriteJSON(map[string]any{
			"metadata": map[string]any{"message_type": "session_welcome"},
			"payload": map[string]any{
				"session": map[string]any{"id": "ws-sess-1", "keepalive_timeout_seconds": 30},
			},
		})
		select {
		case <-allSubscribed:
		case <-time.After(3 * time.Second):
			return
		}
		_ = conn.WriteJSON(map[string]any{
			"metadata": map[string]any{"message_type": "revocation", "subscription_type": "channel.chat.message_delete"},
			"payload": map[string]any{
				"subscription": map[string]any{"type": "channel.chat.message_delete", "status": "authorization_revoked"},
			},
		})
		_ = conn.WriteJSON(map[string]any{
			"metadata": map[string]any{"message_type": "notification", "subscription_type": "channel.chat.message"},
			"payload": map[string]any{
				"event": map[string]any{
					"broadcaster_user_id": "1001",
					"chatter_user_id":     "2002",
					"chatter_user_name":   "Viewer",
					"message_id":          "m-after-opt-revoke",
					"message":             map[string]any{"text": "まだ生きてる"},
				},
			},
		})
		select {
		case <-chatDelivered:
		case <-time.After(3 * time.Second):
			return
		}
		_ = conn.WriteJSON(map[string]any{
			"metadata": map[string]any{"message_type": "revocation"},
			"payload": map[string]any{
				"subscription": map[string]any{"type": "channel.chat.message", "status": "authorization_revoked"},
			},
		})
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer wsSrv.Close()

	helixOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		if int(subCount.Add(1)) >= len(twitchEventSubSpecs) {
			subOnce.Do(func() { close(allSubscribed) })
		}
	}))
	defer helixOK.Close()

	twWS := NewTwitchEventSubSource(TwitchConfig{
		WorkspaceID:       "ws_tw_rev",
		SessionKey:        session.StreamSessionKey("ws_tw_rev", "s1"),
		BroadcasterUserID: "1001",
		ExpectedUserID:    "user-1",
		TwitchClientID:    "client-1",
		TokenProvider:     tokProv,
		WSURL:             "ws" + strings.TrimPrefix(wsSrv.URL, "http"),
		HelixBaseURL:      helixOK.URL,
		OnMessage: func(msg session.InboundMessage) {
			select {
			case gotChat <- msg.RawText:
			default:
			}
			select {
			case chatDelivered <- struct{}{}:
			default:
			}
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, errCode := twWS.runConnection(ctx, "tw-tok")
	if errCode != "subscription_revoked" {
		t.Fatalf("expected runConnection to terminate with subscription_revoked on chat revocation, got %q", errCode)
	}
	select {
	case text := <-gotChat:
		if text != "まだ生きてる" {
			t.Fatalf("unexpected chat message after optional revocation: %q", text)
		}
	default:
		t.Fatal("expected chat notification delivered after optional channel.chat.message_delete revocation")
	}
}
