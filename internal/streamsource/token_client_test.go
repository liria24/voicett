package streamsource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type stubBodyHashSigner struct {
	lastSubject  string
	lastBodyHash string
}

func (s *stubBodyHashSigner) SignWithBodyHash(_ time.Time, subject, bodySHA256Hex string) (string, error) {
	s.lastSubject = subject
	s.lastBodyHash = bodySHA256Hex
	return "jwt." + subject + "." + bodySHA256Hex, nil
}

func TestTokenClientBindsBodyHashOwnerCachesAndForcesRefresh(t *testing.T) {
	now := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	var calls atomic.Int32
	signer := &stubBodyHashSigner{}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != streamTokenRefreshPath || r.Method != http.MethodPost {
			http.Error(w, "unexpected path", http.StatusNotFound)
			return
		}
		rawBody, _ := io.ReadAll(r.Body)
		sum := sha256.Sum256(rawBody)
		expectedAuth := "Bearer jwt.stream-token-refresh." + hex.EncodeToString(sum[:])
		if r.Header.Get("Authorization") != expectedAuth {
			http.Error(w, "bad body hash jwt", http.StatusUnauthorized)
			return
		}
		var reqBody tokenRefreshRequest
		if err := json.Unmarshal(rawBody, &reqBody); err != nil || reqBody.ExpectedUserID != "usr_alice" {
			http.Error(w, "owner mismatch", http.StatusForbidden)
			return
		}
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"account_id":          "acc_1",
			"provider":            "twitch",
			"provider_account_id": "12345",
			"access_token":        "tok_v" + string(rune('0'+n)),
			"expires_at":          now.Add(2 * time.Hour).Unix(),
			"scopes":              "user:read:chat",
			"token_version":       int(n),
			"refreshed":           true,
		})
	}))
	defer ts.Close()

	client := NewTokenClient(TokenClientConfig{
		PublicBaseURL: ts.URL,
		Signer:        signer,
		HTTPClient:    ts.Client(),
		Now:           func() time.Time { return now },
	})

	// First fetch hits Workers with expected_user_id=usr_alice.
	tok1, err := client.GetAccessToken(context.Background(), "twitch", "12345", "usr_alice", false)
	if err != nil {
		t.Fatalf("first fetch: %v", err)
	}
	if tok1.AccessToken != "tok_v1" || calls.Load() != 1 {
		t.Fatalf("unexpected first token: %+v calls=%d", tok1, calls.Load())
	}

	// Cross-tenant caller (usr_bob) MUST miss Alice's cache and get ErrTokenForbidden (#1).
	if _, err := client.GetAccessToken(context.Background(), "twitch", "12345", "usr_bob", false); !errors.Is(err, ErrTokenForbidden) {
		t.Fatalf("expected ErrTokenForbidden for cross-tenant user, got %v", err)
	}

	// Alice's cache entry remains intact after Bob's 403 (#6).
	tok2, err := client.GetAccessToken(context.Background(), "twitch", "12345", "usr_alice", false)
	if err != nil || tok2.AccessToken != "tok_v1" || calls.Load() != 1 {
		t.Fatalf("expected Alice cache hit: tok=%+v err=%v calls=%d", tok2, err, calls.Load())
	}

	// Forced refresh bypasses cache and updates it.
	tok3, err := client.GetAccessToken(context.Background(), "twitch", "12345", "usr_alice", true)
	if err != nil || tok3.AccessToken != "tok_v2" || calls.Load() != 2 {
		t.Fatalf("expected forced refresh: tok=%+v err=%v calls=%d", tok3, err, calls.Load())
	}

	// Near-expiry (within 5m margin) automatically refreshes.
	now = now.Add(2*time.Hour - 4*time.Minute)
	tok4, err := client.GetAccessToken(context.Background(), "twitch", "12345", "usr_alice", false)
	if err != nil || tok4.AccessToken != "tok_v3" || calls.Load() != 3 {
		t.Fatalf("expected near-expiry refresh: tok=%+v err=%v calls=%d", tok4, err, calls.Load())
	}
}

func TestTokenClientMapsRevokedForbiddenAndNotFound(t *testing.T) {
	statusCode := http.StatusNotFound
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "err", statusCode)
	}))
	defer ts.Close()

	client := NewTokenClient(TokenClientConfig{
		PublicBaseURL: ts.URL,
		Signer:        &stubBodyHashSigner{},
		HTTPClient:    ts.Client(),
	})

	if _, err := client.GetAccessToken(context.Background(), "twitch", "999", "usr_1", false); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("expected ErrTokenNotFound, got %v", err)
	}
	statusCode = http.StatusUnauthorized
	if _, err := client.GetAccessToken(context.Background(), "twitch", "999", "usr_1", false); !errors.Is(err, ErrTokenRevoked) {
		t.Fatalf("expected ErrTokenRevoked on 401, got %v", err)
	}
	statusCode = http.StatusForbidden
	if _, err := client.GetAccessToken(context.Background(), "twitch", "999", "usr_1", false); !errors.Is(err, ErrTokenForbidden) {
		t.Fatalf("expected ErrTokenForbidden on 403, got %v", err)
	}
}

func TestTokenClientGoogleAccountSwitchLowerVersion(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	var step atomic.Int32

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := step.Add(1)
		if n == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"account_id":          "google:sub_old",
				"provider":            "google",
				"provider_account_id": "sub_old",
				"access_token":        "tok_old_v10",
				"expires_at":          now.Add(2 * time.Hour).Unix(),
				"token_version":       10,
			})
			return
		}
		// Newly linked Google account has a DIFFERENT account_id and lower token_version=1.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"account_id":          "google:sub_new",
			"provider":            "google",
			"provider_account_id": "sub_new",
			"access_token":        "tok_new_v1",
			"expires_at":          now.Add(2 * time.Hour).Unix(),
			"token_version":       1,
		})
	}))
	defer ts.Close()

	client := NewTokenClient(TokenClientConfig{
		PublicBaseURL: ts.URL,
		Signer:        &stubBodyHashSigner{},
		HTTPClient:    ts.Client(),
		Now:           func() time.Time { return now },
	})

	t1, err := client.GetAccessToken(context.Background(), "google", "", "usr_alice", false)
	if err != nil || t1.AccessToken != "tok_old_v10" || t1.ProviderAccountID != "sub_old" {
		t.Fatalf("first google fetch = %+v, err=%v", t1, err)
	}
	// Force refresh switches to newly linked google:sub_new (token_version=1 < 10) and must cache it.
	t2, err := client.GetAccessToken(context.Background(), "google", "", "usr_alice", true)
	if err != nil || t2.AccessToken != "tok_new_v1" || t2.ProviderAccountID != "sub_new" {
		t.Fatalf("second google fetch = %+v, err=%v", t2, err)
	}
	// Subsequent non-forced call must serve cached google:sub_new (no extra HTTP call).
	t3, err := client.GetAccessToken(context.Background(), "google", "", "usr_alice", false)
	if err != nil || t3.AccessToken != "tok_new_v1" || step.Load() != 2 {
		t.Fatalf("expected cached google:sub_new, got tok=%+v err=%v calls=%d", t3, err, step.Load())
	}
}

func TestTokenClientInvalidationEpochVersionDowngradeAndErrorRedaction(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)

	// 1. Mid-flight Invalidate prevents stale in-flight response from polluting the cache.
	inFlightEntered := make(chan struct{})
	releaseInFlight := make(chan struct{})
	var callNum atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := callNum.Add(1)
		if n == 1 {
			close(inFlightEntered)
			<-releaseInFlight
			_ = json.NewEncoder(w).Encode(map[string]any{
				"account_id":          "twitch:100",
				"provider":            "twitch",
				"provider_account_id": "100",
				"access_token":        "revoked_stale_tok",
				"expires_at":          now.Add(2 * time.Hour).Unix(),
				"token_version":       5,
			})
			return
		}
		if n == 2 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"account_id":          "twitch:100",
				"provider":            "twitch",
				"provider_account_id": "100",
				"access_token":        "fresh_v5_tok",
				"expires_at":          now.Add(2 * time.Hour).Unix(),
				"token_version":       5,
			})
			return
		}
		// Return lower token_version=4 for the SAME account_id -> storeCached must refuse downgrade.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"account_id":          "twitch:100",
			"provider":            "twitch",
			"provider_account_id": "100",
			"access_token":        "downgraded_v4_tok",
			"expires_at":          now.Add(2 * time.Hour).Unix(),
			"token_version":       4,
		})
	}))
	defer ts.Close()

	client := NewTokenClient(TokenClientConfig{
		PublicBaseURL: ts.URL,
		Signer:        &stubBodyHashSigner{},
		HTTPClient:    ts.Client(),
		Now:           func() time.Time { return now },
	})

	done := make(chan error, 1)
	go func() {
		_, err := client.GetAccessToken(context.Background(), "twitch", "100", "usr_1", false)
		done <- err
	}()
	<-inFlightEntered
	// Invalidate while flight 1 is in progress so its result cannot be written to cache.
	client.Invalidate("twitch", "100", "usr_1")
	close(releaseInFlight)
	if err := <-done; err != nil {
		t.Fatalf("flight 1 failed: %v", err)
	}

	// Next call MUST miss cache and fetch fresh_v5_tok (call 2).
	tok2, err := client.GetAccessToken(context.Background(), "twitch", "100", "usr_1", false)
	if err != nil || tok2.AccessToken != "fresh_v5_tok" || callNum.Load() != 2 {
		t.Fatalf("expected cache miss after mid-flight Invalidate, got tok=%+v err=%v calls=%d", tok2, err, callNum.Load())
	}

	// Force refresh receives lower version=4 for SAME account_id -> cache MUST retain v5!
	if _, err := client.GetAccessToken(context.Background(), "twitch", "100", "usr_1", true); err != nil {
		t.Fatalf("force refresh call 3 failed: %v", err)
	}
	cached, err := client.GetAccessToken(context.Background(), "twitch", "100", "usr_1", false)
	if err != nil || cached.AccessToken != "fresh_v5_tok" || cached.TokenVersion != 5 {
		t.Fatalf("same-account version downgrade polluted cache: %+v err=%v", cached, err)
	}

	// 2. Non-2xx response MUST NOT leak sensitive upstream body into returned error; oversize response rejected.
	const secretBody = "SENSITIVE_UPSTREAM_OAUTH_SECRET_TOKEN_XYZ"
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("big") == "1" {
			_, _ = w.Write([]byte(`{"access_token":"` + strings.Repeat("a", maxTokenResponseBytes+128) + `"}`))
			return
		}
		http.Error(w, secretBody, http.StatusInternalServerError)
	}))
	defer errSrv.Close()

	errClient := NewTokenClient(TokenClientConfig{
		PublicBaseURL: errSrv.URL,
		Signer:        &stubBodyHashSigner{},
		HTTPClient:    errSrv.Client(),
	})
	_, err = errClient.GetAccessToken(context.Background(), "twitch", "100", "usr_1", false)
	if err == nil {
		t.Fatal("expected error on HTTP 500")
	}
	if strings.Contains(err.Error(), secretBody) {
		t.Fatalf("token client leaked upstream HTTP 500 response body into error: %v", err)
	}

	bigClient := NewTokenClient(TokenClientConfig{
		PublicBaseURL: errSrv.URL,
		Signer:        &stubBodyHashSigner{},
		HTTPClient:    errSrv.Client(),
	})
	bigClient.endpoint = errSrv.URL + "/?big=1"
	if _, err := bigClient.GetAccessToken(context.Background(), "twitch", "100", "usr_1", false); err == nil {
		t.Fatal("expected oversize token response (> maxTokenResponseBytes) rejected")
	}
}
