package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// GO-01: Verify InvalidateAdminCache evicts matching snapCache prefixes immediately and
// Cache-Control: no-cache bypasses cached responses without waiting for the 2s TTL.
func TestAdminSnapCacheInvalidationAndNoCacheBypass(t *testing.T) {
	t.Parallel()
	var listCalls atomic.Int32
	srv := NewServer(Config{
		OIDCVerifier: stubVerifier{validToken: "oidc-tok"},
	}, nil, nil)
	srv.SetHandlers(Handlers{
		AdminChangelogList: func(_ context.Context, _ string, _ int) (any, error) {
			n := listCalls.Add(1)
			return map[string]any{"call": n}, nil
		},
	})

	getCallNum := func(cacheControl string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/admin/changelog?status=published&limit=100", nil)
		req.Header.Set("Authorization", "Bearer oidc-tok")
		if cacheControl != "" {
			req.Header.Set("Cache-Control", cacheControl)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET changelog status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out struct {
			Call int `json:"call"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		return out.Call
	}

	if got := getCallNum(""); got != 1 {
		t.Fatalf("expected first call=1, got %d", got)
	}
	// Second normal GET within 2s hits snapCache.
	if got := getCallNum(""); got != 1 {
		t.Fatalf("expected cached call=1, got %d", got)
	}
	// Cache-Control: no-cache bypasses snapCache even before explicit invalidation.
	if got := getCallNum("no-cache"); got != 2 {
		t.Fatalf("expected no-cache bypass call=2, got %d", got)
	}
	// InvalidateAdminCache("changelog:") evicts cached entry immediately (e.g. on Discord publish).
	srv.InvalidateAdminCache("changelog:")
	if got := getCallNum(""); got != 3 {
		t.Fatalf("expected post-invalidation call=3, got %d", got)
	}
}

// Verify ErrServiceUnavailable maps to HTTP 503 on both GET and PUT official-server endpoints.
func TestAdminOfficialServerErrorMapping503(t *testing.T) {
	t.Parallel()
	srv := NewServer(Config{
		OIDCVerifier: stubVerifier{validToken: "oidc-tok"},
	}, nil, nil)
	srv.SetHandlers(Handlers{
		AdminOfficialServerGet: func(context.Context, string, string) (any, error) {
			return nil, fmt.Errorf("discord offline: %w", ErrServiceUnavailable)
		},
		AdminOfficialServerUpdate: func(context.Context, string, []byte) (any, error) {
			return nil, fmt.Errorf("discord offline: %w", ErrServiceUnavailable)
		},
	})

	recGet := doTestReq(srv, http.MethodGet, "/v1/admin/official-server?user_id=1", "oidc-tok", "")
	if recGet.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET official-server expected 503, got %d body=%s", recGet.Code, recGet.Body.String())
	}
	recPut := doTestReq(srv, http.MethodPut, "/v1/admin/official-server?user_id=1", "oidc-tok", `{"guild_id":"100"}`)
	if recPut.Code != http.StatusServiceUnavailable {
		t.Fatalf("PUT official-server expected 503, got %d body=%s", recPut.Code, recPut.Body.String())
	}
}
