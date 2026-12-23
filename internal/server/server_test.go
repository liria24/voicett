package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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
		Modules map[string]bool `json:"modules"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal health: %v", err)
	}
	if resp.Status != "ok" || !resp.Modules["voicett"] || !resp.Modules["http"] {
		t.Fatalf("unexpected health response: %+v", resp)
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
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Header.Set("Authorization", "Bearer oidc-jwt")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d: %s", tc.path, rec.Code, rec.Body.String())
		}
	}
}
