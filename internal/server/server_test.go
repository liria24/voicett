package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/liria24/voicett/internal/oidc"
)

type stubVerifier struct {
	validToken string
}

func (s stubVerifier) Verify(_ context.Context, rawToken string) (oidc.VerifiedClaims, error) {
	if rawToken == s.validToken {
		return oidc.VerifiedClaims{
			Issuer:  "https://oidc.cloudflare.com/accounts/acc123",
			Subject: "worker:voicett-web",
		}, nil
	}
	return oidc.VerifiedClaims{}, errors.New("bad token")
}

func TestHealthEndpoint(t *testing.T) {
	srv := NewServer(Config{}, func() map[string]bool {
		return map[string]bool{"voicett": true, "http": true}
	}, nil)

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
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
	rec2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/health", nil))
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
	rec3 := httptest.NewRecorder()
	srvRestarted.Handler().ServeHTTP(rec3, httptest.NewRequest(http.MethodGet, "/health", nil))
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

func TestTelemetryEndpointBearerAndOIDCAuth(t *testing.T) {
	// Unconfigured returns 503.
	srvUnconf := NewServer(Config{}, nil, nil)
	rec503 := httptest.NewRecorder()
	srvUnconf.Handler().ServeHTTP(rec503, httptest.NewRequest(http.MethodGet, "/v1/telemetry", nil))
	if rec503.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when auth unset, got %d", rec503.Code)
	}

	// Static bearer works when OIDC is unset.
	srvStatic := NewServer(Config{TelemetryBearerToken: "secret-token"}, nil, nil)
	srvStatic.SetTelemetryProvider(func(_ context.Context) (any, error) {
		return map[string]any{"status": "alive"}, nil
	})
	reqOK := httptest.NewRequest(http.MethodGet, "/v1/telemetry", nil)
	reqOK.Header.Set("Authorization", "Bearer secret-token")
	recOK := httptest.NewRecorder()
	srvStatic.Handler().ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 with static bearer when OIDC unset, got %d", recOK.Code)
	}

	// When OIDC is configured and AllowStaticBearer is false, static token is rejected and OIDC succeeds.
	srvOIDC := NewServer(Config{
		TelemetryBearerToken: "secret-token",
		OIDCVerifier:         stubVerifier{validToken: "oidc-jwt"},
		AllowStaticBearer:    false,
	}, nil, nil)
	srvOIDC.SetTelemetryProvider(func(_ context.Context) (any, error) {
		return map[string]any{"status": "oidc-ok"}, nil
	})

	reqStaticDenied := httptest.NewRequest(http.MethodGet, "/v1/telemetry", nil)
	reqStaticDenied.Header.Set("Authorization", "Bearer secret-token")
	recStaticDenied := httptest.NewRecorder()
	srvOIDC.Handler().ServeHTTP(recStaticDenied, reqStaticDenied)
	if recStaticDenied.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for static bearer when OIDC configured, got %d", recStaticDenied.Code)
	}

	reqOIDCOK := httptest.NewRequest(http.MethodGet, "/v1/telemetry", nil)
	reqOIDCOK.Header.Set("Authorization", "Bearer oidc-jwt")
	recOIDCOK := httptest.NewRecorder()
	srvOIDC.Handler().ServeHTTP(recOIDCOK, reqOIDCOK)
	if recOIDCOK.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid OIDC token, got %d", recOIDCOK.Code)
	}
}

func TestAdminEndpointsStrictlyRequireOIDC(t *testing.T) {
	// Static bearer alone must never unlock /v1/admin/* endpoints.
	srvNoOIDC := NewServer(Config{
		TelemetryBearerToken: "secret-token",
		AllowStaticBearer:    true,
	}, nil, nil)
	srvNoOIDC.SetAdminOverviewProvider(func(_ context.Context) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	req503 := httptest.NewRequest(http.MethodGet, "/v1/admin/overview", nil)
	req503.Header.Set("Authorization", "Bearer secret-token")
	rec503 := httptest.NewRecorder()
	srvNoOIDC.Handler().ServeHTTP(rec503, req503)
	if rec503.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for /v1/admin/overview without OIDC, got %d", rec503.Code)
	}

	srv := NewServer(Config{
		TelemetryBearerToken: "secret-token",
		AllowStaticBearer:    true,
		OIDCVerifier:         stubVerifier{validToken: "oidc-jwt"},
	}, nil, nil)
	srv.SetAdminOwnersProvider(func(_ context.Context) (any, error) {
		return map[string]any{"owner_ids": []string{"123"}}, nil
	})
	srv.SetAdminOverviewProvider(func(_ context.Context) (any, error) {
		return map[string]any{"status": "ok"}, nil
	})
	srv.SetAdminTimeSeriesProvider(func(_ context.Context, r string) (any, error) {
		return map[string]any{"range": r}, nil
	})
	srv.SetAdminGuildsProvider(func(_ context.Context, r string, limit int) (any, error) {
		return map[string]any{"range": r, "limit": limit}, nil
	})
	srv.SetAdminActivityProvider(func(_ context.Context, days int) (any, error) {
		return map[string]any{"days": days}, nil
	})
	srv.SetAdminFeedbackListProvider(func(_ context.Context, status string, limit int) (any, error) {
		return map[string]any{"status": status, "limit": limit}, nil
	})
	srv.SetAdminFeedbackUpdateProvider(func(_ context.Context, id int64, status string) (any, error) {
		if id == 404 {
			return nil, ErrNotFound
		}
		return map[string]any{"id": id, "status": status}, nil
	})

	// Static bearer rejected even when AllowStaticBearer=true.
	reqBad := httptest.NewRequest(http.MethodGet, "/v1/admin/owners", nil)
	reqBad.Header.Set("Authorization", "Bearer secret-token")
	recBad := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for static bearer on /v1/admin/owners, got %d", recBad.Code)
	}

	for _, tc := range []struct {
		path string
		want string
	}{
		{"/v1/admin/owners", "123"},
		{"/v1/admin/overview", "ok"},
		{"/v1/admin/timeseries?range=7d", "7d"},
		{"/v1/admin/guilds?range=30d&limit=25", "30d"},
		{"/v1/admin/activity?days=365", "365"},
		{"/v1/admin/feedback?status=open&limit=25", "open"},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Header.Set("Authorization", "Bearer oidc-jwt")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d: %s", tc.path, rec.Code, rec.Body.String())
		}
	}

	// PATCH /v1/admin/feedback/{id} validation & status codes.
	reqPatchOK := httptest.NewRequest(http.MethodPatch, "/v1/admin/feedback/42", strings.NewReader(`{"status":"resolved"}`))
	reqPatchOK.Header.Set("Authorization", "Bearer oidc-jwt")
	recPatchOK := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recPatchOK, reqPatchOK)
	if recPatchOK.Code != http.StatusOK {
		t.Fatalf("PATCH valid feedback: expected 200, got %d: %s", recPatchOK.Code, recPatchOK.Body.String())
	}

	reqPatch404 := httptest.NewRequest(http.MethodPatch, "/v1/admin/feedback/404", strings.NewReader(`{"status":"resolved"}`))
	reqPatch404.Header.Set("Authorization", "Bearer oidc-jwt")
	recPatch404 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recPatch404, reqPatch404)
	if recPatch404.Code != http.StatusNotFound {
		t.Fatalf("PATCH missing feedback: expected 404, got %d", recPatch404.Code)
	}

	reqPatchBadStatus := httptest.NewRequest(http.MethodPatch, "/v1/admin/feedback/42", strings.NewReader(`{"status":"deleted"}`))
	reqPatchBadStatus.Header.Set("Authorization", "Bearer oidc-jwt")
	recPatchBadStatus := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recPatchBadStatus, reqPatchBadStatus)
	if recPatchBadStatus.Code != http.StatusBadRequest {
		t.Fatalf("PATCH invalid status: expected 400, got %d", recPatchBadStatus.Code)
	}

	reqPatchBadID := httptest.NewRequest(http.MethodPatch, "/v1/admin/feedback/not-a-num", strings.NewReader(`{"status":"open"}`))
	reqPatchBadID.Header.Set("Authorization", "Bearer oidc-jwt")
	recPatchBadID := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recPatchBadID, reqPatchBadID)
	if recPatchBadID.Code != http.StatusBadRequest {
		t.Fatalf("PATCH invalid id: expected 400, got %d", recPatchBadID.Code)
	}

	reqPatchNoAuth := httptest.NewRequest(http.MethodPatch, "/v1/admin/feedback/42", strings.NewReader(`{"status":"open"}`))
	reqPatchNoAuth.Header.Set("Authorization", "Bearer secret-token")
	recPatchNoAuth := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recPatchNoAuth, reqPatchNoAuth)
	if recPatchNoAuth.Code != http.StatusUnauthorized {
		t.Fatalf("PATCH static bearer: expected 401, got %d", recPatchNoAuth.Code)
	}
}
