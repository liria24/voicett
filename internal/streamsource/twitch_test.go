package streamsource

import (
	"context"
	"encoding/json"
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

type stubTokenProvider struct {
	mu          sync.Mutex
	tokens      []string
	calls       int
	forceCalls  int
	callOrder   []string
	onTokenCall func()
}

func (p *stubTokenProvider) GetAccessToken(_ context.Context, provider, providerAccountID, expectedUserID string, force bool) (AccessToken, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if force {
		p.forceCalls++
	}
	p.callOrder = append(p.callOrder, "token:"+provider+":"+expectedUserID+":"+providerAccountID)
	if p.onTokenCall != nil {
		p.onTokenCall()
	}
	idx := min(p.calls-1, len(p.tokens)-1)
	return AccessToken{
		Provider:          provider,
		ProviderAccountID: providerAccountID,
		AccessToken:       p.tokens[idx],
		ExpiresAt:         time.Now().Add(time.Hour),
	}, nil
}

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
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}

	var (
		mu              sync.Mutex
		order           []string
		wsActive        atomic.Int32
		maxSimultaneous atomic.Int32
		connNum         atomic.Int32
		subsCreated     []string
		got401Once      atomic.Bool
	)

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
			// Wait briefly for subscriptions, send a chat notification, then trigger session_reconnect.
			time.Sleep(80 * time.Millisecond)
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
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer helixServer.Close()

	tokens := &stubTokenProvider{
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
