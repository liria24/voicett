package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/liria24/voicett/internal/oidc"
	"github.com/liria24/voicett/internal/supervisor"
)

type stubVerifier struct {
	validToken string
	forceErr   error
}

func (s stubVerifier) Verify(_ context.Context, rawToken string) (oidc.VerifiedClaims, error) {
	if s.forceErr != nil {
		return oidc.VerifiedClaims{}, s.forceErr
	}
	if rawToken == s.validToken {
		return oidc.VerifiedClaims{
			Issuer:  "https://oidc.cloudflare.com/accounts/acc123",
			Subject: "worker:voicett-web",
		}, nil
	}
	return oidc.VerifiedClaims{}, errors.New("bad token")
}

func doTestReq(srv *Server, method, path, token, body string) *httptest.ResponseRecorder {
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rdr)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func getRev(t *testing.T, srv *Server, path string) int {
	t.Helper()
	rec := doTestReq(srv, http.MethodGet, path, "oidc-jwt", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: expected 200, got %d", path, rec.Code)
	}
	var out struct {
		Rev int `json:"rev"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal %s: %v", path, err)
	}
	return out.Rev
}

func TestHealthEndpoint(t *testing.T) {
	t.Parallel()
	srv := NewServer(Config{}, func() map[string]bool {
		return map[string]bool{"voicett": true, "http": true}
	}, nil)

	rec := doTestReq(srv, http.MethodGet, "/health", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("expected nosniff header")
	}
	var resp struct {
		Status  string          `json:"status"`
		BootID  string          `json:"boot_id"`
		Modules map[string]bool `json:"modules"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal health: %v", err)
	}
	if resp.Status != "ok" || !resp.Modules["voicett"] || !resp.Modules["http"] {
		t.Fatalf("unexpected health response: %+v", resp)
	}
	if strings.TrimSpace(resp.BootID) == "" {
		t.Fatalf("expected non-empty boot_id in health response")
	}

	// Repeated requests to the same process return the exact same boot_id.
	rec2 := doTestReq(srv, http.MethodGet, "/health", "", "")
	var resp2 struct {
		BootID string `json:"boot_id"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("unmarshal second health: %v", err)
	}
	if resp2.BootID != resp.BootID {
		t.Fatalf("expected stable boot_id across requests: got %q want %q", resp2.BootID, resp.BootID)
	}

	// A new Server instance generates a distinct boot_id to signal restarts.
	srvRestarted := NewServer(Config{}, nil, nil)
	rec3 := doTestReq(srvRestarted, http.MethodGet, "/health", "", "")
	var resp3 struct {
		BootID string `json:"boot_id"`
	}
	if err := json.Unmarshal(rec3.Body.Bytes(), &resp3); err != nil {
		t.Fatalf("unmarshal restarted health: %v", err)
	}
	if resp3.BootID == "" || resp3.BootID == resp.BootID {
		t.Fatalf("expected distinct boot_id on restarted server: got %q vs %q", resp3.BootID, resp.BootID)
	}
}

func TestHealthEndpointMetaDrainingAndShutdownPriority(t *testing.T) {
	t.Parallel()
	var draining atomic.Bool
	var bootMode atomic.Value
	bootMode.Store("handoff_pending")

	srvDefault := NewServer(Config{}, nil, nil)
	if got := srvDefault.ShutdownPriority(); got != supervisor.ShutdownPriorityIngress {
		t.Fatalf("expected default ShutdownPriority=%d, got %d", supervisor.ShutdownPriorityIngress, got)
	}

	srv := NewServer(Config{
		ShutdownPriority: supervisor.ShutdownPriorityDispatcher,
		OIDCVerifier:     stubVerifier{validToken: "oidc-jwt"},
		HealthMetaProvider: func() HealthMeta {
			return HealthMeta{
				BootMode: bootMode.Load().(string),
				Draining: draining.Load(),
			}
		},
	}, func() map[string]bool {
		return map[string]bool{"voicett": true, "http": true}
	}, nil)
	srv.SetHandlers(Handlers{
		AdminFeedbackUpdate: func(_ context.Context, id int64, status string) (any, error) {
			return map[string]any{"id": id, "status": status}, nil
		},
	})

	if got := srv.ShutdownPriority(); got != supervisor.ShutdownPriorityDispatcher {
		t.Fatalf("expected custom ShutdownPriority=%d, got %d", supervisor.ShutdownPriorityDispatcher, got)
	}

	checkHealth := func(wantMode string, wantDraining bool) {
		t.Helper()
		rec := doTestReq(srv, http.MethodGet, "/health", "", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		var resp struct {
			Status   string          `json:"status"`
			BootID   string          `json:"boot_id"`
			BootMode string          `json:"boot_mode"`
			Draining bool            `json:"draining"`
			Modules  map[string]bool `json:"modules"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal health: %v (%s)", err, rec.Body.String())
		}
		if resp.Status != "ok" || resp.BootMode != wantMode || resp.Draining != wantDraining || !resp.Modules["voicett"] {
			t.Fatalf("unexpected health response: got %+v want mode=%q draining=%v", resp, wantMode, wantDraining)
		}
	}

	checkHealth("handoff_pending", false)

	bootMode.Store("handoff_resumed")
	checkHealth("handoff_resumed", false)

	// Entering drain keeps GET /health returning 200 with draining=true, while PATCH rejects with 503.
	draining.Store(true)
	checkHealth("handoff_resumed", true)

	recPatch := doTestReq(srv, http.MethodPatch, "/v1/admin/feedback/42", "oidc-jwt", `{"status":"resolved"}`)
	if recPatch.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for PATCH while draining, got %d: %s", recPatch.Code, recPatch.Body.String())
	}

	// Verify strict RFC 8259 JSON escaping for control characters and quotes in /health strings.
	srvEsc := NewServer(Config{
		BootID: "boot\x07\"\\\nend",
		HealthMetaProvider: func() HealthMeta {
			return HealthMeta{BootMode: "cold\x0b", Draining: false}
		},
	}, func() map[string]bool {
		return map[string]bool{"mod\t1": true}
	}, nil)
	recEsc := doTestReq(srvEsc, http.MethodGet, "/health", "", "")
	var escaped struct {
		BootID   string          `json:"boot_id"`
		BootMode string          `json:"boot_mode"`
		Modules  map[string]bool `json:"modules"`
		Status   string          `json:"status"`
	}
	if err := json.Unmarshal(recEsc.Body.Bytes(), &escaped); err != nil {
		t.Fatalf("RFC 8259 JSON unmarshal failed: %v (%s)", err, recEsc.Body.String())
	}
	if escaped.BootID != "boot\x07\"\\\nend" || escaped.BootMode != "cold\x0b" || !escaped.Modules["mod\t1"] {
		t.Fatalf("unexpected escaped health round-trip: %+v", escaped)
	}
}
