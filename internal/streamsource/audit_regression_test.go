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
)

type invalidatingTokenProvider struct {
	mu          sync.Mutex
	tok         AccessToken
	invalidated []string
}

func (p *invalidatingTokenProvider) GetAccessToken(_ context.Context, _, _, _ string, _ bool) (AccessToken, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.tok, nil
}

func (p *invalidatingTokenProvider) Invalidate(provider, providerAccountID, expectedUserID string) {
	p.mu.Lock()
	p.invalidated = append(p.invalidated, provider+":"+providerAccountID+":"+expectedUserID)
	p.mu.Unlock()
}

// GO-02 & PERF-02: Verify YouTube fields projection, default maxResults=100, response-size limit
// auto-halving (100 -> 50 -> 25), BYO offline exponential backoff, and post-refresh 401 invalidation.
func TestYouTubeFieldsProjectionOversizeAutoHalveAndBYOBackoff(t *testing.T) {
	t.Parallel()

	// 1. BYO offline exponential backoff escalates 60s -> 120s -> 300s -> 600s cap.
	src := NewYouTubeLiveChatSource(YouTubeConfig{
		WorkspaceID: "ws_yt",
		ExternalID:  "UC1234567890123456789012",
		APIKey:      "AIza-test-key",
	})
	w1 := src.nextBYOSearchOfflineWait(0)
	w2 := src.nextBYOSearchOfflineWait(w1)
	w3 := src.nextBYOSearchOfflineWait(w2)
	w4 := src.nextBYOSearchOfflineWait(w3)
	w5 := src.nextBYOSearchOfflineWait(w4)
	if w1 != 60*time.Second || w2 != 120*time.Second || w3 != 300*time.Second || w4 != 600*time.Second || w5 != 600*time.Second {
		t.Fatalf("unexpected BYO backoff progression: %s -> %s -> %s -> %s -> %s", w1, w2, w3, w4, w5)
	}

	// 2. pollLiveChatMessages sends fields projection + maxResults=100, detects >2MiB truncation as
	// errYouTubeResponseTooLarge, and runLoop shrinks maxResults down cleanly without livelock.
	var (
		mu             sync.Mutex
		seenFields     []string
		seenMaxResults []string
		oversizedOnce  atomic.Bool
	)
	msgDelivered := make(chan session.InboundMessage, 1)
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/youtube/v3/videos":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"liveStreamingDetails": map[string]any{"activeLiveChatId": "LC_BIG"}},
				},
			})
		case "/youtube/v3/liveChat/messages":
			mu.Lock()
			seenFields = append(seenFields, r.URL.Query().Get("fields"))
			seenMaxResults = append(seenMaxResults, r.URL.Query().Get("maxResults"))
			mu.Unlock()
			if oversizedOnce.CompareAndSwap(false, true) {
				// Return >2 MiB body to force errYouTubeResponseTooLarge and verify auto-halving.
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"items":[{"id":"big","pad":"` + strings.Repeat("a", youtubeMaxResponseBytes+64) + `"}]}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"nextPageToken":         "NEXT_OK",
				"pollingIntervalMillis": 20,
				"items": []map[string]any{
					{
						"id": "m1",
						"snippet": map[string]any{
							"type":               "textMessageEvent",
							"publishedAt":        now.Format(time.RFC3339),
							"textMessageDetails": map[string]any{"messageText": "こんにちは"},
						},
						"authorDetails": map[string]any{
							"channelId":   "UC_VIEWER",
							"displayName": "Viewer",
						},
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	yt := NewYouTubeLiveChatSource(YouTubeConfig{
		WorkspaceID:    "ws_yt",
		SessionKey:     session.StreamSessionKey("ws_yt", "s1"),
		ExternalID:     "dQw4w9WgXcQ", // 11-char video ID (1 unit/call)
		APIKey:         "AIza-test-key",
		APIBaseURL:     srv.URL,
		BackoffInitial: 5 * time.Millisecond,
		BackoffMax:     20 * time.Millisecond,
		Now:            func() time.Time { return now },
		OnMessage: func(msg session.InboundMessage) {
			select {
			case msgDelivered <- msg:
			default:
			}
		},
	})
	yt.Start(context.Background())
	defer yt.Stop()

	select {
	case msg := <-msgDelivered:
		if msg.RawText != "こんにちは" {
			t.Fatalf("unexpected message text: %q", msg.RawText)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for YouTube message after oversized response auto-halve")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seenFields) < 2 || seenFields[0] != youtubeLiveChatFields {
		t.Fatalf("expected fields projection %q, got %v", youtubeLiveChatFields, seenFields)
	}
	if len(seenMaxResults) < 2 || seenMaxResults[0] != "100" || seenMaxResults[1] != "50" {
		t.Fatalf("expected maxResults to shrink 100 -> 50 after oversized response, got %v", seenMaxResults)
	}

	// 3. Post-refresh persistent 401 invalidates the cached Google token.
	tokProv := &invalidatingTokenProvider{
		tok: AccessToken{Provider: "google", ProviderAccountID: "g-1", AccessToken: "stale-tok", ExpiresAt: now.Add(time.Hour)},
	}
	srv401 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"code":401,"errors":[{"reason":"authError"}]}}`))
	}))
	defer srv401.Close()

	yt401 := NewYouTubeLiveChatSource(YouTubeConfig{
		WorkspaceID:     "ws_401",
		ExternalID:      "UC1234567890123456789012",
		ExpectedUserID:  "user-1",
		GoogleAccountID: "g-1",
		TokenProvider:   tokProv,
		APIBaseURL:      srv401.URL,
	})
	var dummy map[string]any
	err := yt401.doYouTubeGet(context.Background(), "stale-tok", "/youtube/v3/liveBroadcasts", nil, &dummy)
	var apiErr *youtubeAPIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized {
		t.Fatalf("expected 401 *youtubeAPIError from doYouTubeGet, got %v", err)
	}
	// First 401 triggers a forced token refresh without invalidating yet.
	_, retryForce, _, nextRetried := yt401.handleAPIError(apiErr, time.Second, false)
	if !retryForce || !nextRetried {
		t.Fatalf("expected first 401 to request forced refresh, got retryForce=%v nextRetried=%v", retryForce, nextRetried)
	}
	tokProv.mu.Lock()
	if len(tokProv.invalidated) != 0 {
		tokProv.mu.Unlock()
		t.Fatalf("did not expect invalidation before forced refresh retry, got %v", tokProv.invalidated)
	}
	tokProv.mu.Unlock()
	// Second 401 after forced refresh invalidates the cached Google token and enters terminal auth backoff.
	wait, retryForce2, _, nextRetried2 := yt401.handleAPIError(apiErr, time.Second, true)
	if retryForce2 || nextRetried2 || wait != youtubeTerminalAuthBackoff {
		t.Fatalf("expected terminal backoff after persistent 401, got wait=%s retryForce=%v nextRetried=%v", wait, retryForce2, nextRetried2)
	}
	tokProv.mu.Lock()
	inv := append([]string(nil), tokProv.invalidated...)
	tokProv.mu.Unlock()
	if len(inv) != 1 || inv[0] != "google:g-1:user-1" {
		t.Fatalf("expected post-refresh 401 to invalidate google token, got %v", inv)
	}
}

// GO-05: Verify Twitch required subscription 403 returns ErrTokenForbidden (terminal backoff),
// optional moderation revocation does NOT disconnect WS, and required chat revocation DOES disconnect.
func TestTwitchGO05Required403AndSelectiveRevocation(t *testing.T) {
	t.Parallel()

	// 1. Required channel.chat.message HTTP 403 returns ErrTokenForbidden.
	helix403 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"Forbidden","status":403,"message":"missing user:read:chat"}`))
	}))
	defer helix403.Close()

	tokProv := &invalidatingTokenProvider{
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

	// 2. Post-refresh persistent 401 invalidates Twitch token.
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
	tokProv.mu.Lock()
	inv := append([]string(nil), tokProv.invalidated...)
	tokProv.mu.Unlock()
	if len(inv) != 1 || inv[0] != "twitch:1001:user-1" {
		t.Fatalf("expected persistent 401 to invalidate twitch token, got %v", inv)
	}

	// 3. Optional moderation revocation keeps WS alive & still delivers subsequent chat messages;
	// required channel.chat.message revocation terminates runConnection with "subscription_revoked".
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	gotChat := make(chan string, 1)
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
		// Wait briefly for subscriptions to complete, then revoke an OPTIONAL moderation subscription.
		time.Sleep(30 * time.Millisecond)
		_ = conn.WriteJSON(map[string]any{
			"metadata": map[string]any{"message_type": "revocation", "subscription_type": "channel.chat.message_delete"},
			"payload": map[string]any{
				"subscription": map[string]any{"type": "channel.chat.message_delete", "status": "authorization_revoked"},
			},
		})
		// Send a real chat notification afterwards — connection MUST still be open to receive it!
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
		// Now revoke the REQUIRED channel.chat.message subscription -> connection must close with subscription_revoked.
		time.Sleep(30 * time.Millisecond)
		_ = conn.WriteJSON(map[string]any{
			"metadata": map[string]any{"message_type": "revocation"},
			"payload": map[string]any{
				"subscription": map[string]any{"type": "channel.chat.message", "status": "authorization_revoked"},
			},
		})
		time.Sleep(500 * time.Millisecond)
	}))
	defer wsSrv.Close()

	helixOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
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
