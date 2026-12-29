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
