package server

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/liria24/voicett/internal/oidc"
	"github.com/liria24/voicett/internal/security"
)

func TestTelemetryEndpointBearerAndOIDCAuth(t *testing.T) {
	t.Parallel()
	// Unconfigured returns 503.
	srvUnconf := NewServer(Config{}, nil, nil)
	if rec := doTestReq(srvUnconf, http.MethodGet, "/v1/telemetry", "", ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when auth unset, got %d", rec.Code)
	}

	// Static bearer works when OIDC is unset.
	srvStatic := NewServer(Config{TelemetryBearerToken: "secret-token"}, nil, nil)
	srvStatic.SetHandlers(Handlers{
		Telemetry: func(_ context.Context) (any, error) {
			return map[string]any{"status": "alive"}, nil
		},
	})
	if rec := doTestReq(srvStatic, http.MethodGet, "/v1/telemetry", "secret-token", ""); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with static bearer when OIDC unset, got %d", rec.Code)
	}

	// When OIDC is configured and AllowStaticBearer is false, static token is rejected and OIDC succeeds.
	srvOIDC := NewServer(Config{
		TelemetryBearerToken: "secret-token",
		OIDCVerifier:         stubVerifier{validToken: "oidc-jwt"},
		AllowStaticBearer:    false,
	}, nil, nil)
	srvOIDC.SetHandlers(Handlers{
		Telemetry: func(_ context.Context) (any, error) {
			return map[string]any{"status": "oidc-ok"}, nil
		},
	})

	if rec := doTestReq(srvOIDC, http.MethodGet, "/v1/telemetry", "secret-token", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for static bearer when OIDC configured, got %d", rec.Code)
	}
	if rec := doTestReq(srvOIDC, http.MethodGet, "/v1/telemetry", "oidc-jwt", ""); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid OIDC token, got %d", rec.Code)
	}
}

func TestAdminEndpointsStrictlyRequireOIDC(t *testing.T) {
	t.Parallel()
	// Static bearer alone must never unlock /v1/admin/* endpoints.
	srvNoOIDC := NewServer(Config{
		TelemetryBearerToken: "secret-token",
		AllowStaticBearer:    true,
	}, nil, nil)
	srvNoOIDC.SetHandlers(Handlers{
		AdminOverview: func(_ context.Context) (any, error) {
			return map[string]any{"ok": true}, nil
		},
	})
	if rec := doTestReq(srvNoOIDC, http.MethodGet, "/v1/admin/overview", "secret-token", ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for /v1/admin/overview without OIDC, got %d", rec.Code)
	}

	srv := NewServer(Config{
		TelemetryBearerToken: "secret-token",
		AllowStaticBearer:    true,
		OIDCVerifier:         stubVerifier{validToken: "oidc-jwt"},
	}, nil, nil)
	srv.SetHandlers(Handlers{
		AdminOwners: func(_ context.Context) (any, error) {
			return map[string]any{"owner_ids": []string{"123"}}, nil
		},
		AdminOverview: func(_ context.Context) (any, error) {
			return map[string]any{"status": "ok"}, nil
		},
		AdminTimeSeries: func(_ context.Context, r string) (any, error) {
			return map[string]any{"range": r}, nil
		},
		AdminGuilds: func(_ context.Context, r string, limit int) (any, error) {
			return map[string]any{"range": r, "limit": limit}, nil
		},
		AdminActivity: func(_ context.Context, days int) (any, error) {
			return map[string]any{"days": days}, nil
		},
		AdminFeedbackList: func(_ context.Context, status string, limit int) (any, error) {
			return map[string]any{"status": status, "limit": limit}, nil
		},
		AdminFeedbackUpdate: func(_ context.Context, id int64, status string) (any, error) {
			if id == 404 {
				return nil, ErrNotFound
			}
			return map[string]any{"id": id, "status": status}, nil
		},
	})

	// Static bearer rejected even when AllowStaticBearer=true.
	if rec := doTestReq(srv, http.MethodGet, "/v1/admin/owners", "secret-token", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for static bearer on /v1/admin/owners, got %d", rec.Code)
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
		rec := doTestReq(srv, http.MethodGet, tc.path, "oidc-jwt", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d: %s", tc.path, rec.Code, rec.Body.String())
		}
	}

	// PATCH /v1/admin/feedback/{id} validation & status codes.
	for _, tc := range []struct {
		name  string
		path  string
		token string
		body  string
		want  int
	}{
		{"valid feedback", "/v1/admin/feedback/42", "oidc-jwt", `{"status":"resolved"}`, http.StatusOK},
		{"missing feedback", "/v1/admin/feedback/404", "oidc-jwt", `{"status":"resolved"}`, http.StatusNotFound},
		{"invalid status", "/v1/admin/feedback/42", "oidc-jwt", `{"status":"deleted"}`, http.StatusBadRequest},
		{"invalid id", "/v1/admin/feedback/not-a-num", "oidc-jwt", `{"status":"open"}`, http.StatusBadRequest},
		{"static bearer", "/v1/admin/feedback/42", "secret-token", `{"status":"open"}`, http.StatusUnauthorized},
	} {
		rec := doTestReq(srv, http.MethodPatch, tc.path, tc.token, tc.body)
		if rec.Code != tc.want {
			t.Fatalf("PATCH %s: expected %d, got %d: %s", tc.name, tc.want, rec.Code, rec.Body.String())
		}
	}
}

func TestAdminSecurityEndpointAndHTTPTracking(t *testing.T) {
	t.Parallel()
	tr := security.NewTracker(nil)
	srv := NewServer(Config{
		TelemetryBearerToken: "static-tel",
		OIDCVerifier:         stubVerifier{validToken: "oidc-jwt"},
		AllowStaticBearer:    true,
	}, nil, nil)
	tr.SetBootID(srv.BootID())
	srv.SetSecurityTracker(tr)
	srv.SetHandlers(Handlers{
		Telemetry: func(_ context.Context) (any, error) {
			return map[string]any{"ok": true}, nil
		},
		AdminSecurity: func(_ context.Context) (any, error) {
			return tr.Snapshot(), nil
		},
		AdminFeedbackUpdate: func(_ context.Context, id int64, _ string) (any, error) {
			if id == 404 {
				return nil, ErrNotFound
			}
			return map[string]any{"id": id}, nil
		},
	})

	// 1-2. Missing and invalid bearer fail with 401 and increment auth failures.
	if rec := doTestReq(srv, http.MethodGet, "/v1/admin/security", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
	if rec := doTestReq(srv, http.MethodGet, "/v1/admin/security", "bogus", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}

	// 3. Static bearer on /v1/telemetry is recorded.
	if rec := doTestReq(srv, http.MethodGet, "/v1/telemetry", "static-tel", ""); rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	// 4. Wrong method on existing route must return 405 and NOT increment 404 probes.
	if rec := doTestReq(srv, http.MethodPost, "/health", "", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST /health, got %d", rec.Code)
	}

	// 5. Resource 404 on valid route must NOT increment 404 probes.
	if rec := doTestReq(srv, http.MethodPatch, "/v1/admin/feedback/404", "oidc-jwt", `{"status":"resolved"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing feedback, got %d", rec.Code)
	}

	// 6. Unknown path triggers 404 and records probe.
	if rec := doTestReq(srv, http.MethodGet, "/.env?leak=1", "", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}

	// 7. Valid OIDC request returns snapshot with recorded counters.
	recOK := doTestReq(srv, http.MethodGet, "/v1/admin/security", "oidc-jwt", "")
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", recOK.Code, recOK.Body.String())
	}
	var snap security.Snapshot
	if err := json.Unmarshal(recOK.Body.Bytes(), &snap); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if snap.BootID != srv.BootID() {
		t.Fatalf("boot_id = %q, want %q", snap.BootID, srv.BootID())
	}
	if snap.Counters.HTTPAuthFailures != 2 {
		t.Fatalf("http_auth_failures = %d, want 2", snap.Counters.HTTPAuthFailures)
	}
	if snap.Counters.HTTPStaticBearerUses != 1 {
		t.Fatalf("http_static_bearer_uses = %d, want 1", snap.Counters.HTTPStaticBearerUses)
	}
	if snap.Counters.HTTPNotFoundProbes != 1 {
		t.Fatalf("http_not_found_probes = %d, want 1", snap.Counters.HTTPNotFoundProbes)
	}
}

func TestAdminOIDCJWKSFetchErrorReturns503WithoutAuthFailureCount(t *testing.T) {
	t.Parallel()
	tr := security.NewTracker(nil)
	srv := NewServer(Config{
		OIDCVerifier: stubVerifier{forceErr: oidc.ErrJWKSFetch},
	}, nil, nil)
	srv.SetSecurityTracker(tr)
	srv.SetHandlers(Handlers{
		AdminSecurity: func(_ context.Context) (any, error) {
			return tr.Snapshot(), nil
		},
	})

	if rec := doTestReq(srv, http.MethodGet, "/v1/admin/security", "valid-looking-jwt", ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on JWKS fetch error, got %d", rec.Code)
	}
	if got := tr.Snapshot().Counters.HTTPAuthFailures; got != 0 {
		t.Fatalf("expected 0 http_auth_failures on JWKS fetch error, got %d", got)
	}
}
