package streamsource

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/liria24/voicett/internal/session"
	"github.com/liria24/voicett/internal/store"
)

type ytStubTokenProvider struct {
	mu    sync.Mutex
	calls int
	tok   AccessToken
	err   error
}

func (p *ytStubTokenProvider) GetAccessToken(_ context.Context, _, _, _ string, _ bool) (AccessToken, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if p.err != nil {
		return AccessToken{}, p.err
	}
	return p.tok, nil
}

func TestYouTubeLiveChatSourceOAuthQuotaEnforcementAndModeration(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close(ctx) }()

	now := time.Date(2026, 12, 29, 20, 0, 0, 0, time.UTC)
	var apiCalls atomic.Int32
	var pollCount atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiCalls.Add(1)
		if got := r.Header.Get("Authorization"); got != "Bearer yt_oauth_secret_123" {
			t.Errorf("Authorization = %q, want Bearer yt_oauth_secret_123", got)
		}
		if r.URL.Query().Get("key") != "" {
			t.Errorf("unexpected key in URL query")
		}
		switch r.URL.Path {
		case "/youtube/v3/liveBroadcasts":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{
						"snippet": map[string]any{
							"channelId":  "UC1234567890123456789012",
							"liveChatId": "LC_ACTIVE_1",
						},
					},
				},
			})
		case "/youtube/v3/liveChat/messages":
			n := pollCount.Add(1)
			if n == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"nextPageToken":         "PAGE_2",
					"pollingIntervalMillis": 20,
					"items": []map[string]any{
						{
							"id": "msg_old_backlog",
							"snippet": map[string]any{
								"type":        "textMessageEvent",
								"publishedAt": now.Add(-2 * time.Minute).Format(time.RFC3339),
								"textMessageDetails": map[string]any{
									"messageText": "OLD_BACKLOG_SHOULD_SKIP",
								},
							},
							"authorDetails": map[string]any{
								"channelId":   "UC_OLD",
								"displayName": "OldViewer",
							},
						},
						{
							"id": "msg_live_1",
							"snippet": map[string]any{
								"type":        "textMessageEvent",
								"publishedAt": now.Format(time.RFC3339),
								"textMessageDetails": map[string]any{
									"messageText": "SECRET_LIVE_CHAT_BODY",
								},
							},
							"authorDetails": map[string]any{
								"channelId":       "UC_MOD",
								"displayName":     "SecretModName",
								"isChatModerator": true,
							},
						},
						{
							"id": "msg_super_1",
							"snippet": map[string]any{
								"type":        "superChatEvent",
								"publishedAt": now.Format(time.RFC3339),
								"superChatDetails": map[string]any{
									"userComment": "SUPERCHAT_CHEER",
								},
							},
							"authorDetails": map[string]any{
								"channelId":     "UC_SUP",
								"displayName":   "Supporter",
								"isChatSponsor": true,
							},
						},
						{
							"id": "mod_del_1",
							"snippet": map[string]any{
								"type":        "messageDeletedEvent",
								"publishedAt": now.Format(time.RFC3339),
								"messageDeletedDetails": map[string]any{
									"deletedMessageId": "msg_live_1",
								},
							},
						},
						{
							"id": "mod_ban_1",
							"snippet": map[string]any{
								"type":        "userBannedEvent",
								"publishedAt": now.Format(time.RFC3339),
								"userBannedDetails": map[string]any{
									"bannedUserDetails": map[string]any{
										"channelId": "UC_TROLL",
									},
								},
							},
						},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"nextPageToken":         "PAGE_3",
				"pollingIntervalMillis": 20,
				"items":                 []any{},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	var (
		mu   sync.Mutex
		msgs []session.InboundMessage
		mods []session.ModerationEvent
	)

	// Budget of 6 units allows 1 liveBroadcasts.list (1u) + 1 liveChatMessages.list (5u),
	// then MUST fail closed with quota_exhausted BEFORE a 2nd poll (5u)!
	src := NewYouTubeLiveChatSource(YouTubeConfig{
		WorkspaceID:       "ws_yt_1",
		SessionKey:        session.StreamSessionKey("ws_yt_1", "sess_1"),
		ExternalID:        "UC1234567890123456789012",
		ExpectedUserID:    "usr_owner_1",
		APIBaseURL:        srv.URL,
		TokenProvider:     &ytStubTokenProvider{tok: AccessToken{AccessToken: "yt_oauth_secret_123", ExpiresAt: now.Add(time.Hour)}},
		QuotaStore:        st,
		DailyQuotaBudget:  6,
		Logger:            logger,
		Now:               func() time.Time { return now },
		MinPollInterval:   15 * time.Millisecond,
		QuietPollInterval: 30 * time.Millisecond,
		OfflinePoll:       30 * time.Millisecond,
		OnMessage: func(m session.InboundMessage) {
			mu.Lock()
			msgs = append(msgs, m)
			mu.Unlock()
		},
		OnModeration: func(ev session.ModerationEvent) {
			mu.Lock()
			mods = append(mods, ev)
			mu.Unlock()
		},
	})

	src.Start(ctx)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if src.Status().LastErrorCode == "quota_exhausted" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	src.Stop()

	// Exactly 2 API calls (1 discovery + 1 poll); 2nd poll was blocked BEFORE hitting HTTP.
	if got := apiCalls.Load(); got != 2 {
		t.Fatalf("apiCalls = %d, want 2 (1 discovery + 1 poll before quota cap)", got)
	}
	qDay, err := st.GetYouTubeQuotaDay(ctx, store.YouTubeQuotaDayPT(now), 6)
	if err != nil {
		t.Fatalf("GetYouTubeQuotaDay: %v", err)
	}
	if qDay.UnitsUsed != 6 {
		t.Fatalf("UnitsUsed = %d, want 6", qDay.UnitsUsed)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(msgs) != 2 {
		t.Fatalf("dispatched msgs = %d, want 2 (skipping old backlog)", len(msgs))
	}
	if msgs[0].Actor.RoleFlags != session.RoleModerator || msgs[0].Priority != 0 || msgs[0].RawText != "SECRET_LIVE_CHAT_BODY" {
		t.Fatalf("unexpected msg[0]: %+v", msgs[0])
	}
	if msgs[1].Actor.RoleFlags != session.RoleSubscriber || msgs[1].Priority != 1 || msgs[1].RawText != "SUPERCHAT_CHEER" {
		t.Fatalf("unexpected msg[1]: %+v", msgs[1])
	}
	if len(mods) != 2 || mods[0].TargetMessageID != "msg_live_1" || mods[1].TargetActorID != "UC_TROLL" {
		t.Fatalf("unexpected moderation events: %+v", mods)
	}

	// Privacy invariant: zero chat text, display names, or OAuth tokens in logs!
	logs := logBuf.String()
	for _, forbidden := range []string{"SECRET_LIVE_CHAT_BODY", "SUPERCHAT_CHEER", "SecretModName", "yt_oauth_secret_123"} {
		if strings.Contains(logs, forbidden) {
			t.Fatalf("privacy violation: log leaked %q:\n%s", forbidden, logs)
		}
	}
}

func TestYouTubeLiveChatSourceBYOAPIKeyBypassesSharedQuotaAndUsesHeader(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close(ctx) }()

	now := time.Date(2026, 12, 29, 20, 0, 0, 0, time.UTC)
	const secretKey = "AIzaSySecretBYOKey9999999999"

	var sawHeaderKey atomic.Bool
	var sawQueryKey atomic.Bool
	var gotMsg atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Goog-Api-Key") == secretKey {
			sawHeaderKey.Store(true)
		}
		if r.URL.Query().Get("key") != "" {
			sawQueryKey.Store(true)
		}
		switch r.URL.Path {
		case "/youtube/v3/videos":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{
						"liveStreamingDetails": map[string]any{
							"activeLiveChatId": "LC_BYO_1",
						},
					},
				},
			})
		case "/youtube/v3/liveChat/messages":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"nextPageToken":         "BYO_PAGE_2",
				"pollingIntervalMillis": 20,
				"items": []map[string]any{
					{
						"id": "byo_msg_1",
						"snippet": map[string]any{
							"type":        "textMessageEvent",
							"publishedAt": now.Format(time.RFC3339),
							"textMessageDetails": map[string]any{
								"messageText": "BYO_CHAT_TEXT",
							},
						},
						"authorDetails": map[string]any{
							"channelId":   "UC_OWN",
							"displayName": "Owner",
							"isChatOwner": true,
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	// Exhaust shared quota budget (1 unit budget, pre-consumed) to verify BYO key bypasses shared ledger.
	if ok, _, err := st.ConsumeYouTubeQuota(ctx, now, 1, 1); err != nil || !ok {
		t.Fatalf("pre-consume shared quota: ok=%v err=%v", ok, err)
	}

	src := NewYouTubeLiveChatSource(YouTubeConfig{
		WorkspaceID:      "ws_byo",
		SessionKey:       session.StreamSessionKey("ws_byo", "sess_byo"),
		ExternalID:       "dQw4w9WgXcQ", // 11-char video ID
		APIKey:           secretKey,
		APIBaseURL:       srv.URL,
		QuotaStore:       st,
		DailyQuotaBudget: 1,
		Logger:           logger,
		Now:              func() time.Time { return now },
		MinPollInterval:  15 * time.Millisecond,
		OnMessage: func(m session.InboundMessage) {
			if m.Actor.RoleFlags == session.RoleBroadcaster && m.RawText == "BYO_CHAT_TEXT" {
				gotMsg.Add(1)
			}
		},
	})

	src.Start(ctx)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if gotMsg.Load() >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	src.Stop()

	if gotMsg.Load() != 1 {
		t.Fatalf("expected 1 deduplicated BYO message, got %d", gotMsg.Load())
	}
	if !sawHeaderKey.Load() || sawQueryKey.Load() {
		t.Fatalf("expected API key strictly in X-Goog-Api-Key header (header=%v query=%v)", sawHeaderKey.Load(), sawQueryKey.Load())
	}
	qDay, err := st.GetYouTubeQuotaDay(ctx, store.YouTubeQuotaDayPT(now), 1)
	if err != nil {
		t.Fatalf("GetYouTubeQuotaDay: %v", err)
	}
	if qDay.UnitsUsed != 1 {
		t.Fatalf("BYO key mutated shared quota ledger: UnitsUsed=%d, want 1", qDay.UnitsUsed)
	}
	if strings.Contains(logBuf.String(), secretKey) || strings.Contains(logBuf.String(), "BYO_CHAT_TEXT") {
		t.Fatalf("privacy/secret leak in logs: %s", logBuf.String())
	}
}

func TestYouTubeLiveChatSourceBounded401RetryAndInvalidExternalIDGuard(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close(ctx) }()

	// 1. Repeated HTTP 401 must do at most ONE forced refresh, then escalate to token_revoked (10m backoff).
	var httpHits atomic.Int32
	srv401 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		httpHits.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"errors":[{"reason":"authError\n\tINJECTED_LONG_PAYLOAD_` + strings.Repeat("X", 80) + `"}]}}`))
	}))
	defer srv401.Close()

	tokProv := &ytStubTokenProvider{
		tok: AccessToken{
			AccountID:   "google:sub1",
			Provider:    "google",
			AccessToken: "bad_access_tok",
			ExpiresAt:   time.Now().Add(time.Hour),
		},
	}
	src := NewYouTubeLiveChatSource(YouTubeConfig{
		WorkspaceID:     "ws_401",
		SessionKey:      session.StreamSessionKey("ws_401", "sess_401"),
		ExternalID:      "UC1234567890123456789012",
		ExpectedUserID:  "usr_401",
		APIBaseURL:      srv401.URL,
		TokenProvider:   tokProv,
		QuotaStore:      st,
		MinPollInterval: 10 * time.Millisecond,
		BackoffInitial:  10 * time.Millisecond,
	})
	// Drive handleAPIError directly for deterministic fast verification without 1s wall-clock sleep.
	apiErr := &youtubeAPIError{Status: http.StatusUnauthorized, Reason: sanitizeYouTubeReason("authError\n\t" + strings.Repeat("X", 80))}
	if len(apiErr.Reason) > youtubeMaxErrorReasonBytes || strings.ContainsAny(apiErr.Reason, "\n\t") {
		t.Fatalf("sanitizeYouTubeReason failed: %q (len=%d)", apiErr.Reason, len(apiErr.Reason))
	}
	wait1, force1, _, retried1 := src.handleAPIError(apiErr, 10*time.Millisecond, false)
	if !force1 || !retried1 || wait1 != time.Second {
		t.Fatalf("first 401 expected (1s, force=true, retried=true), got (%v, %v, %v)", wait1, force1, retried1)
	}
	wait2, force2, _, retried2 := src.handleAPIError(apiErr, 10*time.Millisecond, retried1)
	if force2 || retried2 || wait2 != youtubeTerminalAuthBackoff || src.Status().LastErrorCode != "token_revoked" {
		t.Fatalf("second 401 expected terminal token_revoked backoff, got wait=%v force=%v retried=%v status=%+v", wait2, force2, retried2, src.Status())
	}

	// 2. Malformed ExternalID (e.g. "@handle") in BYO mode MUST NOT call search.list (0 HTTP calls).
	srcBadExt := NewYouTubeLiveChatSource(YouTubeConfig{
		WorkspaceID: "ws_badext",
		SessionKey:  session.StreamSessionKey("ws_badext", "sess_badext"),
		ExternalID:  "@notachannelid",
		APIKey:      "AIzaSyByoKey12345678901234",
		APIBaseURL:  srv401.URL,
	})
	srcBadExt.Start(ctx)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if srcBadExt.Status().LastErrorCode == "invalid_external_id" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	srcBadExt.Stop()
	if srcBadExt.Status().LastErrorCode != "" && httpHits.Load() != 0 {
		t.Fatalf("malformed external_id spent HTTP calls: %d", httpHits.Load())
	}
	if httpHits.Load() != 0 {
		t.Fatalf("expected 0 HTTP calls for malformed external_id, got %d", httpHits.Load())
	}

	// 3. Negative DailyQuotaBudget (-1, i.e. YOUTUBE_DAILY_QUOTA_BUDGET=0) disables shared OAuth with 0 HTTP calls.
	srcDisabled := NewYouTubeLiveChatSource(YouTubeConfig{
		WorkspaceID:      "ws_dis",
		SessionKey:       session.StreamSessionKey("ws_dis", "sess_dis"),
		ExternalID:       "UC1234567890123456789012",
		ExpectedUserID:   "usr_dis",
		APIBaseURL:       srv401.URL,
		TokenProvider:    tokProv,
		QuotaStore:       st,
		DailyQuotaBudget: -1,
	})
	srcDisabled.Start(ctx)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if srcDisabled.Status().LastErrorCode == "quota_disabled" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	gotCode := srcDisabled.Status().LastErrorCode
	srcDisabled.Stop()
	if gotCode != "quota_disabled" || httpHits.Load() != 0 {
		t.Fatalf("expected quota_disabled with 0 HTTP calls, got code=%q hits=%d", gotCode, httpHits.Load())
	}
}
