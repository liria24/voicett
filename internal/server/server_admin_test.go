package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAdminChangelogEndpointsAuthDrainingAndCacheInvalidation(t *testing.T) {
	t.Parallel()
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

	if rec := doTestReq(srv, http.MethodPost, "/v1/admin/changelog", "oidc-jwt", `{"slug":"dup"}`); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on duplicate slug, got %d", rec.Code)
	}
	if rec := doTestReq(srv, http.MethodPost, "/v1/admin/changelog", "oidc-jwt", `{"slug":"ok"}`); rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 on create, got %d", rec.Code)
	}
	if rAfter := getRev(t, srv, listPath); rAfter != 2 {
		t.Fatalf("expected cache invalidated rev=2, got %d", rAfter)
	}

	if rec := doTestReq(srv, http.MethodPut, "/v1/admin/changelog/slug/test-slug", "oidc-jwt", `{"title_ja":"a"}`); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on PUT slug, got %d", rec.Code)
	}
	if rAfterPut := getRev(t, srv, listPath); rAfterPut != 3 {
		t.Fatalf("expected cache invalidated rev=3, got %d", rAfterPut)
	}

	if rec := doTestReq(srv, http.MethodPatch, "/v1/admin/changelog/999", "oidc-jwt", `{"status":"published"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on missing id, got %d", rec.Code)
	}
	if rec := doTestReq(srv, http.MethodDelete, "/v1/admin/changelog/1", "oidc-jwt", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 deleting published entry, got %d", rec.Code)
	}

	draining.Store(true)
	if rec := doTestReq(srv, http.MethodPost, "/v1/admin/changelog", "oidc-jwt", `{"slug":"x"}`); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 while draining, got %d", rec.Code)
	}
}

func TestAdminPresenceEndpointsAuthDrainingRateLimitAndCacheInvalidation(t *testing.T) {
	t.Parallel()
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

	if rec := doTestReq(srv, http.MethodPut, "/v1/admin/presence", "oidc-jwt", `{"status":"idle"}`); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid PUT, got %d", rec.Code)
	}
	if rAfterPut := getRev(t, srv, "/v1/admin/presence"); rAfterPut != 2 {
		t.Fatalf("expected invalidated presence rev=2, got %d", rAfterPut)
	}
	if oAfterPut := getRev(t, srv, "/v1/admin/overview"); oAfterPut != 2 {
		t.Fatalf("expected invalidated overview rev=2, got %d", oAfterPut)
	}

	if rec := doTestReq(srv, http.MethodDelete, "/v1/admin/presence", "oidc-jwt", ""); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on DELETE, got %d", rec.Code)
	}
	if rAfterDel := getRev(t, srv, "/v1/admin/presence"); rAfterDel != 3 {
		t.Fatalf("expected invalidated presence rev=3, got %d", rAfterDel)
	}
	if oAfterDel := getRev(t, srv, "/v1/admin/overview"); oAfterDel != 3 {
		t.Fatalf("expected invalidated overview rev=3, got %d", oAfterDel)
	}

	draining.Store(true)
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		if rec := doTestReq(srv, method, "/v1/admin/presence", "oidc-jwt", `{"status":"online"}`); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s while draining: expected 503, got %d", method, rec.Code)
		}
	}
}

func TestAdminFlagsEndpoints(t *testing.T) {
	t.Parallel()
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

	if rec := doTestReq(srv, http.MethodPut, "/v1/admin/flags/prewarm.typing", "oidc-jwt", `{bad`); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid JSON, got %d", rec.Code)
	}
	if rec := doTestReq(srv, http.MethodPut, "/v1/admin/flags/prewarm.typing", "oidc-jwt", `{"rollout_scope":"bad"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on ErrBadRequest, got %d", rec.Code)
	}
	if rec := doTestReq(srv, http.MethodPut, "/v1/admin/flags/unknown.flag", "oidc-jwt", `{"enabled":true}`); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on ErrNotFound, got %d", rec.Code)
	}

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

	draining.Store(true)
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		if rec := doTestReq(srv, method, "/v1/admin/flags/prewarm.typing", "oidc-jwt", `{"enabled":true}`); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s while draining: expected 503, got %d", method, rec.Code)
		}
	}
}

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
