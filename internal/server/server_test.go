package server

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/liria24/voicett/internal/oidc"
	"github.com/liria24/voicett/internal/security"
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

func TestHealthEndpoint(t *testing.T) {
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

func TestTelemetryEndpointBearerAndOIDCAuth(t *testing.T) {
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

func TestAdminGzipETagSingleflightAndFeedbackInvalidation(t *testing.T) {
	srv := NewServer(Config{
		OIDCVerifier: stubVerifier{validToken: "oidc-jwt"},
	}, nil, nil)

	var overviewCalls atomic.Int32
	var feedbackCalls atomic.Int32
	srv.SetHandlers(Handlers{
		AdminOverview: func(_ context.Context) (any, error) {
			overviewCalls.Add(1)
			time.Sleep(15 * time.Millisecond)
			// Exceed minGzipBytes (512B) to exercise gzip compression path.
			return map[string]any{
				"status":  "ok",
				"padding": strings.Repeat("voicett-overview-", 64),
			}, nil
		},
		AdminFeedbackList: func(_ context.Context, status string, limit int) (any, error) {
			n := feedbackCalls.Add(1)
			return map[string]any{
				"status": status,
				"limit":  limit,
				"rev":    n,
			}, nil
		},
		AdminFeedbackUpdate: func(_ context.Context, id int64, status string) (any, error) {
			return map[string]any{"id": id, "status": status}, nil
		},
	})

	// 1. Concurrent GET /v1/admin/overview requests coalesce via singleflight + snapshot cache.
	const workers = 6
	var wg sync.WaitGroup
	etags := make([]string, workers)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/v1/admin/overview", nil)
			req.Header.Set("Authorization", "Bearer oidc-jwt")
			req.Header.Set("Accept-Encoding", "gzip")
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("worker %d: expected 200, got %d", idx, rec.Code)
				return
			}
			if rec.Header().Get("Content-Encoding") != "gzip" {
				t.Errorf("worker %d: expected Content-Encoding=gzip, got %q", idx, rec.Header().Get("Content-Encoding"))
			}
			if !strings.Contains(rec.Header().Get("Vary"), "Accept-Encoding") {
				t.Errorf("worker %d: expected Vary to contain Accept-Encoding, got %q", idx, rec.Header().Get("Vary"))
			}
			gr, err := gzip.NewReader(rec.Body)
			if err != nil {
				t.Errorf("worker %d: gzip reader: %v", idx, err)
				return
			}
			raw, err := io.ReadAll(gr)
			_ = gr.Close()
			if err != nil {
				t.Errorf("worker %d: gunzip: %v", idx, err)
				return
			}
			var decoded map[string]any
			if err := json.Unmarshal(raw, &decoded); err != nil || decoded["status"] != "ok" {
				t.Errorf("worker %d: unexpected decoded payload: %v %s", idx, err, string(raw))
			}
			etags[idx] = rec.Header().Get("ETag")
		}(i)
	}
	wg.Wait()

	if overviewCalls.Load() != 1 {
		t.Fatalf("expected singleflight + cache to invoke provider once, got %d", overviewCalls.Load())
	}
	etag := etags[0]
	if etag == "" || !strings.HasPrefix(etag, `W/"`) {
		t.Fatalf("expected weak ETag, got %q", etag)
	}

	// 2. Conditional GET with matching If-None-Match returns 304 Not Modified with empty body.
	req304 := httptest.NewRequest(http.MethodGet, "/v1/admin/overview", nil)
	req304.Header.Set("Authorization", "Bearer oidc-jwt")
	req304.Header.Set("If-None-Match", etag)
	rec304 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified, got %d", rec304.Code)
	}
	if rec304.Body.Len() != 0 {
		t.Fatalf("expected empty body on 304, got %d bytes", rec304.Body.Len())
	}

	// 3. PATCH /v1/admin/feedback/{id} invalidates cached GET /v1/admin/feedback responses.
	getFeedback := func() int {
		rec := doTestReq(srv, http.MethodGet, "/v1/admin/feedback?status=open&limit=25", "oidc-jwt", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET feedback: expected 200, got %d", rec.Code)
		}
		var out struct {
			Rev int `json:"rev"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal feedback: %v", err)
		}
		return out.Rev
	}

	if rev1 := getFeedback(); rev1 != 1 {
		t.Fatalf("expected rev=1 on initial feedback GET, got %d", rev1)
	}
	if revCached := getFeedback(); revCached != 1 {
		t.Fatalf("expected cached rev=1 on repeat feedback GET, got %d", revCached)
	}

	if rec := doTestReq(srv, http.MethodPatch, "/v1/admin/feedback/9", "oidc-jwt", `{"status":"resolved"}`); rec.Code != http.StatusOK {
		t.Fatalf("PATCH feedback: expected 200, got %d", rec.Code)
	}

	if revAfterPatch := getFeedback(); revAfterPatch != 2 {
		t.Fatalf("expected rev=2 after PATCH cache invalidation, got %d", revAfterPatch)
	}
}

func TestAdminSecurityEndpointAndHTTPTracking(t *testing.T) {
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

func TestAcceptsGzipQualityParsing(t *testing.T) {
	cases := []struct {
		header string
		want   bool
	}{
		{"", false},
		{"identity", false},
		{"gzip", true},
		{"deflate, gzip, br", true},
		{"gzip;q=1.0", true},
		{"gzip;q=0.5", true},
		{"gzip; q=0.01", true},
		{"gzip;foo=0", true},
		{"gzip;q=0", false},
		{"gzip;q=0.0", false},
		{"gzip;q=0.000", false},
		{"gzip; q = 0.000", false},
		{"gzip;q=0;ext=0.1", false},
		{"gzip;foo=1;q=0.0", false},
		{"gzip;q=-0.5", false},
		{"gzip;q=invalid", false},
		{"br, gzip;q=0.0", false},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/v1/admin/overview", nil)
		if tc.header != "" {
			req.Header.Set("Accept-Encoding", tc.header)
		}
		if got := acceptsGzip(req); got != tc.want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", tc.header, got, tc.want)
		}
	}
}

func TestAdminFeedbackInvalidationPreventsStaleWriteBack(t *testing.T) {
	srv := NewServer(Config{
		OIDCVerifier: stubVerifier{validToken: "oidc-jwt"},
	}, nil, nil)

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var calls atomic.Int32

	srv.SetHandlers(Handlers{
		AdminFeedbackList: func(_ context.Context, status string, limit int) (any, error) {
			n := calls.Add(1)
			if n == 1 {
				close(firstStarted)
				<-releaseFirst
				return map[string]any{"status": status, "limit": limit, "rev": 1}, nil
			}
			return map[string]any{"status": status, "limit": limit, "rev": 2}, nil
		},
		AdminFeedbackUpdate: func(_ context.Context, id int64, status string) (any, error) {
			return map[string]any{"id": id, "status": status}, nil
		},
	})

	// 1. Start GET #1 before PATCH; it blocks inside provider with stale rev=1.
	get1Done := make(chan int, 1)
	go func() {
		rec := doTestReq(srv, http.MethodGet, "/v1/admin/feedback?status=open&limit=25", "oidc-jwt", "")
		var out struct {
			Rev int `json:"rev"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		get1Done <- out.Rev
	}()

	<-firstStarted

	// 2. PATCH invalidates "feedback:" while GET #1 is still in flight.
	if rec := doTestReq(srv, http.MethodPatch, "/v1/admin/feedback/1", "oidc-jwt", `{"status":"resolved"}`); rec.Code != http.StatusOK {
		t.Fatalf("PATCH feedback failed: code=%d", rec.Code)
	}

	// 3. Release stale GET #1; its completion MUST NOT write stale rev=1 back into cache.
	close(releaseFirst)
	if rev1 := <-get1Done; rev1 != 1 {
		t.Fatalf("expected in-flight GET #1 to receive rev=1, got %d", rev1)
	}

	// 4. Subsequent GET MUST observe fresh rev=2 (cache was not poisoned by stale GET #1).
	rec2 := doTestReq(srv, http.MethodGet, "/v1/admin/feedback?status=open&limit=25", "oidc-jwt", "")
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET #2 failed: code=%d", rec2.Code)
	}
	var out2 struct {
		Rev int `json:"rev"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &out2); err != nil {
		t.Fatalf("unmarshal GET #2: %v", err)
	}
	if out2.Rev != 2 {
		t.Fatalf("expected rev=2 after PATCH invalidation (no stale write-back), got %d", out2.Rev)
	}
}

func TestServeCachedAdminJSONRespectsClientCancel(t *testing.T) {
	srv := NewServer(Config{
		OIDCVerifier: stubVerifier{validToken: "oidc-jwt"},
	}, nil, nil)

	providerStarted := make(chan struct{})
	releaseProvider := make(chan struct{})
	srv.SetHandlers(Handlers{
		AdminOverview: func(_ context.Context) (any, error) {
			close(providerStarted)
			<-releaseProvider
			return map[string]any{"status": "ok"}, nil
		},
	})

	// Request 1 cancels its context while provider is blocked; handler must return promptly.
	ctx1, cancel1 := context.WithCancel(context.Background())
	req1 := httptest.NewRequest(http.MethodGet, "/v1/admin/overview", nil).WithContext(ctx1)
	req1.Header.Set("Authorization", "Bearer oidc-jwt")
	done1 := make(chan struct{})
	go func() {
		defer close(done1)
		srv.Handler().ServeHTTP(httptest.NewRecorder(), req1)
	}()

	<-providerStarted

	// Start concurrent request 2 sharing the same singleflight call.
	var rec2 *httptest.ResponseRecorder
	done2 := make(chan struct{})
	go func() {
		defer close(done2)
		rec2 = doTestReq(srv, http.MethodGet, "/v1/admin/overview", "oidc-jwt", "")
	}()

	// Cancel request 1 and confirm its handler returns immediately without waiting for releaseProvider.
	cancel1()
	select {
	case <-done1:
	case <-time.After(300 * time.Millisecond):
		close(releaseProvider)
		t.Fatal("expected canceled client handler to return immediately via DoChan")
	}

	// Release provider and confirm request 2 completes cleanly with 200 OK.
	close(releaseProvider)
	select {
	case <-done2:
	case <-time.After(time.Second):
		t.Fatal("expected non-canceled request 2 to finish after provider released")
	}
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected request 2 status 200, got %d", rec2.Code)
	}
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

func TestAdminChangelogEndpointsAuthDrainingAndCacheInvalidation(t *testing.T) {
	var draining atomic.Bool
	srv := NewServer(Config{
		OIDCVerifier: stubVerifier{validToken: "oidc-jwt"},
		HealthMetaProvider: func() HealthMeta {
			return HealthMeta{Draining: draining.Load()}
		},
	}, nil, nil)

	var listCalls atomic.Int32
	srv.SetHandlers(Handlers{
		AdminChangelogList: func(_ context.Context, status string, limit int) (any, error) {
			n := listCalls.Add(1)
			return map[string]any{"status": status, "limit": limit, "rev": n}, nil
		},
		AdminChangelogCreate: func(_ context.Context, body []byte) (any, error) {
			if strings.Contains(string(body), "dup") {
				return nil, ErrConflict
			}
			return map[string]any{"created": true}, nil
		},
		AdminChangelogUpsertBySlug: func(_ context.Context, slug string, _ []byte) (any, error) {
			return map[string]any{"slug": slug}, nil
		},
		AdminChangelogUpdate: func(_ context.Context, id int64, _ []byte) (any, error) {
			if id == 999 {
				return nil, ErrNotFound
			}
			return map[string]any{"id": id}, nil
		},
		AdminChangelogDelete: func(_ context.Context, id int64) (any, error) {
			if id == 1 {
				return nil, ErrBadRequest
			}
			return map[string]any{"deleted_id": id}, nil
		},
	})

	if rec := doTestReq(srv, http.MethodGet, "/v1/admin/changelog", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without OIDC token, got %d", rec.Code)
	}

	const listPath = "/v1/admin/changelog?status=published&limit=50"
	if r1 := getRev(t, srv, listPath); r1 != 1 {
		t.Fatalf("expected rev=1, got %d", r1)
	}
	if rCached := getRev(t, srv, listPath); rCached != 1 {
		t.Fatalf("expected cached rev=1, got %d", rCached)
	}

	// POST duplicate returns 409; valid POST returns 201 and invalidates cache.
	if rec := doTestReq(srv, http.MethodPost, "/v1/admin/changelog", "oidc-jwt", `{"slug":"dup"}`); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on duplicate slug, got %d", rec.Code)
	}
	if rec := doTestReq(srv, http.MethodPost, "/v1/admin/changelog", "oidc-jwt", `{"slug":"ok"}`); rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 on create, got %d", rec.Code)
	}
	if rAfter := getRev(t, srv, listPath); rAfter != 2 {
		t.Fatalf("expected cache invalidated rev=2, got %d", rAfter)
	}

	// PUT slug upsert returns 200 and invalidates cache.
	if rec := doTestReq(srv, http.MethodPut, "/v1/admin/changelog/slug/test-slug", "oidc-jwt", `{"title_ja":"a"}`); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on PUT slug, got %d", rec.Code)
	}
	if rAfterPut := getRev(t, srv, listPath); rAfterPut != 3 {
		t.Fatalf("expected cache invalidated rev=3, got %d", rAfterPut)
	}

	// PATCH 404 & DELETE 400 error mapping.
	if rec := doTestReq(srv, http.MethodPatch, "/v1/admin/changelog/999", "oidc-jwt", `{"status":"published"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on missing id, got %d", rec.Code)
	}
	if rec := doTestReq(srv, http.MethodDelete, "/v1/admin/changelog/1", "oidc-jwt", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 deleting published entry, got %d", rec.Code)
	}

	// Draining returns 503 for mutations.
	draining.Store(true)
	if rec := doTestReq(srv, http.MethodPost, "/v1/admin/changelog", "oidc-jwt", `{"slug":"x"}`); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 while draining, got %d", rec.Code)
	}
}

func TestAdminPresenceEndpointsAuthDrainingRateLimitAndCacheInvalidation(t *testing.T) {
	var draining atomic.Bool
	srv := NewServer(Config{
		OIDCVerifier: stubVerifier{validToken: "oidc-jwt"},
		HealthMetaProvider: func() HealthMeta {
			return HealthMeta{Draining: draining.Load()}
		},
	}, nil, nil)

	var presenceCalls atomic.Int32
	var overviewCalls atomic.Int32
	srv.SetHandlers(Handlers{
		AdminPresenceGet: func(_ context.Context) (any, error) {
			return map[string]any{"rev": presenceCalls.Add(1)}, nil
		},
		AdminOverview: func(_ context.Context) (any, error) {
			return map[string]any{"rev": overviewCalls.Add(1)}, nil
		},
		AdminPresenceUpdate: func(_ context.Context, body []byte) (any, error) {
			if strings.Contains(string(body), "limit") {
				return nil, ErrTooManyRequests
			}
			if strings.Contains(string(body), "bad") {
				return nil, ErrBadRequest
			}
			return map[string]any{"updated": true}, nil
		},
		AdminPresenceReset: func(_ context.Context) (any, error) {
			return map[string]any{"reset": true}, nil
		},
	})

	if rec := doTestReq(srv, http.MethodGet, "/v1/admin/presence", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without OIDC token, got %d", rec.Code)
	}
	if r1 := getRev(t, srv, "/v1/admin/presence"); r1 != 1 {
		t.Fatalf("expected presence rev=1, got %d", r1)
	}
	if rCached := getRev(t, srv, "/v1/admin/presence"); rCached != 1 {
		t.Fatalf("expected cached presence rev=1, got %d", rCached)
	}
	if o1 := getRev(t, srv, "/v1/admin/overview"); o1 != 1 {
		t.Fatalf("expected overview rev=1, got %d", o1)
	}

	// PUT invalid JSON -> 400, provider ErrBadRequest -> 400, ErrTooManyRequests -> 429.
	if rec := doTestReq(srv, http.MethodPut, "/v1/admin/presence", "oidc-jwt", `{not-json`); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid JSON, got %d", rec.Code)
	}
	if rec := doTestReq(srv, http.MethodPut, "/v1/admin/presence", "oidc-jwt", `{"status":"bad"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on ErrBadRequest, got %d", rec.Code)
	}
	recLimit := doTestReq(srv, http.MethodPut, "/v1/admin/presence", "oidc-jwt", `{"status":"limit"}`)
	if recLimit.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on ErrTooManyRequests, got %d", recLimit.Code)
	}
	if recLimit.Header().Get("Retry-After") != "20" {
		t.Fatalf("expected Retry-After=20 on 429, got %q", recLimit.Header().Get("Retry-After"))
	}

	// Valid PUT invalidates both presence and overview snapshot caches.
	if rec := doTestReq(srv, http.MethodPut, "/v1/admin/presence", "oidc-jwt", `{"status":"idle"}`); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid PUT, got %d", rec.Code)
	}
	if rAfterPut := getRev(t, srv, "/v1/admin/presence"); rAfterPut != 2 {
		t.Fatalf("expected invalidated presence rev=2, got %d", rAfterPut)
	}
	if oAfterPut := getRev(t, srv, "/v1/admin/overview"); oAfterPut != 2 {
		t.Fatalf("expected invalidated overview rev=2, got %d", oAfterPut)
	}

	// Valid DELETE invalidates both presence and overview snapshot caches.
	if rec := doTestReq(srv, http.MethodDelete, "/v1/admin/presence", "oidc-jwt", ""); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on DELETE, got %d", rec.Code)
	}
	if rAfterDel := getRev(t, srv, "/v1/admin/presence"); rAfterDel != 3 {
		t.Fatalf("expected invalidated presence rev=3, got %d", rAfterDel)
	}
	if oAfterDel := getRev(t, srv, "/v1/admin/overview"); oAfterDel != 3 {
		t.Fatalf("expected invalidated overview rev=3, got %d", oAfterDel)
	}

	// Draining returns 503 for PUT and DELETE.
	draining.Store(true)
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		if rec := doTestReq(srv, method, "/v1/admin/presence", "oidc-jwt", `{"status":"online"}`); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s while draining: expected 503, got %d", method, rec.Code)
		}
	}
}

func TestAdminFlagsEndpoints(t *testing.T) {
	var (
		draining atomic.Bool
		listRev  atomic.Int32
	)
	srv := NewServer(Config{
		OIDCVerifier: stubVerifier{validToken: "oidc-jwt"},
		HealthMetaProvider: func() HealthMeta {
			return HealthMeta{Draining: draining.Load()}
		},
	}, nil, nil)
	srv.SetHandlers(Handlers{
		AdminFlagsList: func(_ context.Context) (any, error) {
			return map[string]any{"rev": listRev.Add(1)}, nil
		},
		AdminFlagsUpdate: func(_ context.Context, key string, raw []byte) (any, error) {
			if key == "unknown.flag" {
				return nil, ErrNotFound
			}
			if strings.Contains(string(raw), `"bad"`) {
				return nil, ErrBadRequest
			}
			return map[string]any{"key": key, "updated": true}, nil
		},
		AdminFlagsReset: func(_ context.Context, key string) (any, error) {
			if key == "unknown.flag" {
				return nil, ErrNotFound
			}
			return map[string]any{"key": key, "reset": true}, nil
		},
	})

	if rec := doTestReq(srv, http.MethodGet, "/v1/admin/flags", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without OIDC token, got %d", rec.Code)
	}
	if r1 := getRev(t, srv, "/v1/admin/flags"); r1 != 1 {
		t.Fatalf("expected flags rev=1, got %d", r1)
	}
	if rCached := getRev(t, srv, "/v1/admin/flags"); rCached != 1 {
		t.Fatalf("expected cached flags rev=1, got %d", rCached)
	}

	// PUT invalid JSON -> 400, provider ErrBadRequest -> 400, ErrNotFound -> 404.
	if rec := doTestReq(srv, http.MethodPut, "/v1/admin/flags/prewarm.typing", "oidc-jwt", `{bad`); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid JSON, got %d", rec.Code)
	}
	if rec := doTestReq(srv, http.MethodPut, "/v1/admin/flags/prewarm.typing", "oidc-jwt", `{"rollout_scope":"bad"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on ErrBadRequest, got %d", rec.Code)
	}
	if rec := doTestReq(srv, http.MethodPut, "/v1/admin/flags/unknown.flag", "oidc-jwt", `{"enabled":true}`); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on ErrNotFound, got %d", rec.Code)
	}

	// Valid PUT & DELETE invalidate flags snapshot cache.
	if rec := doTestReq(srv, http.MethodPut, "/v1/admin/flags/prewarm.typing", "oidc-jwt", `{"enabled":true,"rollout_percent":10,"rollout_scope":"guild"}`); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid PUT, got %d", rec.Code)
	}
	if rAfterPut := getRev(t, srv, "/v1/admin/flags"); rAfterPut != 2 {
		t.Fatalf("expected invalidated flags rev=2, got %d", rAfterPut)
	}
	if rec := doTestReq(srv, http.MethodDelete, "/v1/admin/flags/prewarm.typing", "oidc-jwt", ""); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on DELETE, got %d", rec.Code)
	}
	if rAfterDel := getRev(t, srv, "/v1/admin/flags"); rAfterDel != 3 {
		t.Fatalf("expected invalidated flags rev=3, got %d", rAfterDel)
	}

	// Draining returns 503 for PUT and DELETE.
	draining.Store(true)
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		if rec := doTestReq(srv, method, "/v1/admin/flags/prewarm.typing", "oidc-jwt", `{"enabled":true}`); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s while draining: expected 503, got %d", method, rec.Code)
		}
	}
}
