package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/liria24/voicett/internal/oidc"
	"github.com/liria24/voicett/internal/testkit"
)

type stubAudienceTokenVerifier struct {
	aud      string
	accepted string
}

func (v *stubAudienceTokenVerifier) Audience() string { return v.aud }

func (v *stubAudienceTokenVerifier) Verify(_ context.Context, rawToken string) (oidc.VerifiedClaims, error) {
	if rawToken != v.accepted {
		return oidc.VerifiedClaims{}, oidc.ErrInvalidToken
	}
	return oidc.VerifiedClaims{Subject: "workers", Audience: []string{v.aud}}, nil
}

func newTestDelegationSigner(t *testing.T, now time.Time) (*oidc.DelegationVerifier, func(claims map[string]any) string) {
	t.Helper()
	priv, pubPEM := testkit.GenerateP256Key(t)
	dv, err := oidc.NewDelegationVerifier(oidc.DelegationConfig{
		Audience:   oidc.DefaultLiveOIDCAudience,
		PublicKeys: map[string]string{"live-v1": pubPEM},
		Now:        func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	sign := func(claims map[string]any) string {
		return testkit.SignES256JWT(t, priv, map[string]any{"alg": "ES256", "typ": "JWT", "kid": "live-v1"}, claims)
	}
	return dv, sign
}

func TestLiveAuthTwoStageIsolationAndScopeEnforcement(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	adminOIDC := &stubAudienceTokenVerifier{aud: oidc.DefaultAdminOIDCAudience, accepted: "admin-oidc-jwt"}
	liveOIDC := &stubAudienceTokenVerifier{aud: oidc.DefaultLiveOIDCAudience, accepted: "live-oidc-jwt"}
	dv, signActor := newTestDelegationSigner(t, now)

	draining := false
	srv := NewServer(Config{
		OIDCVerifier:           adminOIDC,
		LiveOIDCVerifier:       liveOIDC,
		LiveDelegationVerifier: dv,
		HealthMetaProvider:     func() HealthMeta { return HealthMeta{Draining: draining} },
	}, nil, nil)

	var seenSub, seenWS string
	srv.SetHandlers(Handlers{
		AdminOverview: func(context.Context) (any, error) {
			return map[string]any{"ok": true}, nil
		},
		LiveWorkspaceGet: func(_ context.Context, actor oidc.LiveActorClaims, wsID string) (any, error) {
			seenSub = actor.Subject
			seenWS = wsID
			return map[string]any{"workspace_id": wsID, "owner": actor.Subject}, nil
		},
		LiveWorkspaceUpdate: func(_ context.Context, actor oidc.LiveActorClaims, wsID string, _ []byte) (any, error) {
			if actor.Subject != "usr_owner" {
				return nil, ErrForbidden
			}
			return map[string]any{"updated": wsID}, nil
		},
	})
	handler := srv.Handler()

	// 1. Admin OIDC token MUST be rejected on /v1/live/* (401).
	req := httptest.NewRequest(http.MethodGet, "/v1/live/workspaces/ws_1", nil)
	req.Header.Set("Authorization", "Bearer admin-oidc-jwt")
	req.Header.Set("X-Voicett-Actor-Token", signActor(map[string]any{
		"iss": oidc.LiveDelegationIssuer, "aud": oidc.DefaultLiveOIDCAudience,
		"sub": "usr_owner", "scope": "live:read", "jti": "aaaaaaaaaaaaaaaa1111",
		"iat": now.Unix(), "exp": now.Add(60 * time.Second).Unix(),
	}))
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("admin OIDC on live expected 401, got %d", rr.Code)
	}
	if !strings.Contains(rr.Header().Get("Cache-Control"), "no-store") || rr.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("missing privacy headers: %v", rr.Header())
	}

	// 2. Live OIDC token MUST be rejected on /v1/admin/* (401).
	reqAdmin := httptest.NewRequest(http.MethodGet, "/v1/admin/overview", nil)
	reqAdmin.Header.Set("Authorization", "Bearer live-oidc-jwt")
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, reqAdmin)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("live OIDC on admin expected 401, got %d", rr.Code)
	}

	// 3. Live OIDC without X-Voicett-Actor-Token MUST be rejected (401).
	reqNoActor := httptest.NewRequest(http.MethodGet, "/v1/live/workspaces/ws_1", nil)
	reqNoActor.Header.Set("Authorization", "Bearer live-oidc-jwt")
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, reqNoActor)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("missing actor token expected 401, got %d", rr.Code)
	}

	// 4. Scoped actor token targeting ws_other MUST be rejected for ws_1 (403).
	reqWrongWS := httptest.NewRequest(http.MethodGet, "/v1/live/workspaces/ws_1", nil)
	reqWrongWS.Header.Set("Authorization", "Bearer live-oidc-jwt")
	reqWrongWS.Header.Set("X-Voicett-Actor-Token", signActor(map[string]any{
		"iss": oidc.LiveDelegationIssuer, "aud": oidc.DefaultLiveOIDCAudience,
		"sub": "usr_owner", "workspace_id": "ws_other", "scope": "live:read", "jti": "bbbbbbbbbbbbbbbb2222",
		"iat": now.Unix(), "exp": now.Add(60 * time.Second).Unix(),
	}))
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, reqWrongWS)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("workspace_id scope mismatch expected 403, got %d", rr.Code)
	}

	// 5. Read-only actor token MUST be rejected on PATCH write (403).
	reqReadOnly := httptest.NewRequest(http.MethodPatch, "/v1/live/workspaces/ws_1", bytes.NewBufferString(`{"max_chars":50}`))
	reqReadOnly.Header.Set("Authorization", "Bearer live-oidc-jwt")
	reqReadOnly.Header.Set("X-Voicett-Actor-Token", signActor(map[string]any{
		"iss": oidc.LiveDelegationIssuer, "aud": oidc.DefaultLiveOIDCAudience,
		"sub": "usr_owner", "workspace_id": "ws_1", "scope": "live:read", "jti": "cccccccccccccccc3333",
		"iat": now.Unix(), "exp": now.Add(60 * time.Second).Unix(),
	}))
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, reqReadOnly)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("read-only scope on write expected 403, got %d", rr.Code)
	}

	// 6. Valid two-stage request succeeds, and replaying the exact same actor JWT fails (401).
	goodActor := signActor(map[string]any{
		"iss": oidc.LiveDelegationIssuer, "aud": oidc.DefaultLiveOIDCAudience,
		"sub": "usr_owner", "workspace_id": "ws_1", "scope": "live:read", "jti": "dddddddddddddddd4444",
		"iat": now.Unix(), "exp": now.Add(60 * time.Second).Unix(),
	})
	reqGood := httptest.NewRequest(http.MethodGet, "/v1/live/workspaces/ws_1", nil)
	reqGood.Header.Set("Authorization", "Bearer live-oidc-jwt")
	reqGood.Header.Set("X-Voicett-Actor-Token", goodActor)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, reqGood)
	if rr.Code != http.StatusOK || seenSub != "usr_owner" || seenWS != "ws_1" {
		t.Fatalf("valid two-stage request failed: code=%d sub=%q ws=%q", rr.Code, seenSub, seenWS)
	}

	reqReplay := httptest.NewRequest(http.MethodGet, "/v1/live/workspaces/ws_1", nil)
	reqReplay.Header.Set("Authorization", "Bearer live-oidc-jwt")
	reqReplay.Header.Set("X-Voicett-Actor-Token", goodActor)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, reqReplay)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("replayed actor token expected 401, got %d", rr.Code)
	}

	// 7. Handler ErrForbidden maps to HTTP 403.
	reqOtherUser := httptest.NewRequest(http.MethodPatch, "/v1/live/workspaces/ws_1", bytes.NewBufferString(`{"max_chars":50}`))
	reqOtherUser.Header.Set("Authorization", "Bearer live-oidc-jwt")
	reqOtherUser.Header.Set("X-Voicett-Actor-Token", signActor(map[string]any{
		"iss": oidc.LiveDelegationIssuer, "aud": oidc.DefaultLiveOIDCAudience,
		"sub": "usr_attacker", "workspace_id": "ws_1", "scope": "live:write", "jti": "eeeeeeeeeeeeeeee5555",
		"iat": now.Unix(), "exp": now.Add(60 * time.Second).Unix(),
	}))
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, reqOtherUser)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("non-owner PATCH expected 403, got %d", rr.Code)
	}

	// 8. Draining rejects write with 503.
	draining = true
	reqDrain := httptest.NewRequest(http.MethodPatch, "/v1/live/workspaces/ws_1", bytes.NewBufferString(`{"max_chars":50}`))
	reqDrain.Header.Set("Authorization", "Bearer live-oidc-jwt")
	reqDrain.Header.Set("X-Voicett-Actor-Token", signActor(map[string]any{
		"iss": oidc.LiveDelegationIssuer, "aud": oidc.DefaultLiveOIDCAudience,
		"sub": "usr_owner", "workspace_id": "ws_1", "scope": "live:write", "jti": "ffffffffffffffff6666",
		"iat": now.Unix(), "exp": now.Add(60 * time.Second).Unix(),
	}))
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, reqDrain)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("draining write expected 503, got %d", rr.Code)
	}
}

func TestLiveAuthRejectsAdminAudienceCollision(t *testing.T) {
	now := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	shared := &stubAudienceTokenVerifier{aud: oidc.DefaultAdminOIDCAudience, accepted: "shared-jwt"}
	dv, _ := newTestDelegationSigner(t, now)

	srv := NewServer(Config{
		OIDCVerifier:           shared,
		LiveOIDCVerifier:       shared,
		LiveDelegationVerifier: dv,
	}, nil, nil)

	req := httptest.NewRequest(http.MethodGet, "/v1/live/workspaces", nil)
	req.Header.Set("Authorization", "Bearer shared-jwt")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected fail-closed 503 on audience collision, got %d", rr.Code)
	}
}

func TestLiveAllRoutesScopeIsolationMisconfigAndBodyLimit413(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	adminOIDC := &stubAudienceTokenVerifier{aud: oidc.DefaultAdminOIDCAudience, accepted: "admin-jwt"}
	liveOIDC := &stubAudienceTokenVerifier{aud: oidc.DefaultLiveOIDCAudience, accepted: "live-jwt"}
	dv, signActor := newTestDelegationSigner(t, now)

	srv := NewServer(Config{
		OIDCVerifier:           adminOIDC,
		LiveOIDCVerifier:       liveOIDC,
		LiveDelegationVerifier: dv,
	}, nil, nil)

	called := make(map[string]int)
	okPayload := func(name string) any {
		called[name]++
		return map[string]any{"route": name}
	}
	srv.SetHandlers(Handlers{
		LiveWorkspacesList:   func(context.Context, oidc.LiveActorClaims) (any, error) { return okPayload("ws_list"), nil },
		LiveWorkspacesCreate: func(context.Context, oidc.LiveActorClaims, []byte) (any, error) { return okPayload("ws_create"), nil },
		LiveWorkspaceGet:     func(context.Context, oidc.LiveActorClaims, string) (any, error) { return okPayload("ws_get"), nil },
		LiveWorkspaceUpdate: func(context.Context, oidc.LiveActorClaims, string, []byte) (any, error) {
			return okPayload("ws_update"), nil
		},
		LiveWorkspaceDelete: func(context.Context, oidc.LiveActorClaims, string) (any, error) { return okPayload("ws_delete"), nil },
		LiveSessionsList:    func(context.Context, oidc.LiveActorClaims, string) (any, error) { return okPayload("sess_list"), nil },
		LiveSessionsCreate: func(context.Context, oidc.LiveActorClaims, string, []byte) (any, error) {
			return okPayload("sess_create"), nil
		},
		LiveSessionUpdate: func(context.Context, oidc.LiveActorClaims, string, string, []byte) (any, error) {
			return okPayload("sess_update"), nil
		},
		LiveSessionDelete: func(context.Context, oidc.LiveActorClaims, string, string) (any, error) {
			return okPayload("sess_delete"), nil
		},
		LiveSessionRotateToken: func(context.Context, oidc.LiveActorClaims, string, string) (any, error) {
			return okPayload("sess_rotate"), nil
		},
		LiveBindingsList: func(context.Context, oidc.LiveActorClaims, string) (any, error) { return okPayload("bind_list"), nil },
		LiveBindingsUpsert: func(context.Context, oidc.LiveActorClaims, string, []byte) (any, error) {
			return okPayload("bind_upsert"), nil
		},
		LiveBindingsDelete: func(context.Context, oidc.LiveActorClaims, string, int64) (any, error) {
			return okPayload("bind_delete"), nil
		},
		LiveDictList: func(context.Context, oidc.LiveActorClaims, string) (any, error) { return okPayload("dict_list"), nil },
		LiveDictUpsert: func(context.Context, oidc.LiveActorClaims, string, []byte) (any, error) {
			return okPayload("dict_upsert"), nil
		},
		LiveDictDelete: func(context.Context, oidc.LiveActorClaims, string, int64) (any, error) {
			return okPayload("dict_delete"), nil
		},
		LiveWorkspaceStatus: func(context.Context, oidc.LiveActorClaims, string) (any, error) { return okPayload("ws_status"), nil },
	})
	handler := srv.Handler()

	jtiSeq := 0
	doLive := func(method, path, scope, wsID, body string) *httptest.ResponseRecorder {
		jtiSeq++
		claims := map[string]any{
			"iss":   oidc.LiveDelegationIssuer,
			"aud":   oidc.DefaultLiveOIDCAudience,
			"sub":   "usr_owner",
			"scope": scope,
			"jti":   strings.Repeat("a", 16) + string(rune('a'+(jtiSeq/26))) + string(rune('a'+(jtiSeq%26))),
			"iat":   now.Unix(),
			"exp":   now.Add(60 * time.Second).Unix(),
		}
		if wsID != "" {
			claims["workspace_id"] = wsID
		}
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer live-jwt")
		req.Header.Set("X-Voicett-Actor-Token", signActor(claims))
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		return rr
	}

	routes := []struct {
		method string
		path   string
		scope  string
		wsID   string
		body   string
		want   int
		key    string
	}{
		{http.MethodGet, "/v1/live/workspaces", "live:read", "", "", http.StatusOK, "ws_list"},
		{http.MethodPost, "/v1/live/workspaces", "live:write", "", `{}`, http.StatusCreated, "ws_create"},
		{http.MethodGet, "/v1/live/workspaces/ws1", "live:read", "ws1", "", http.StatusOK, "ws_get"},
		{http.MethodPatch, "/v1/live/workspaces/ws1", "live:write", "ws1", `{}`, http.StatusOK, "ws_update"},
		{http.MethodDelete, "/v1/live/workspaces/ws1", "live:write", "ws1", "", http.StatusOK, "ws_delete"},
		{http.MethodGet, "/v1/live/workspaces/ws1/sessions", "live:read", "ws1", "", http.StatusOK, "sess_list"},
		{http.MethodPost, "/v1/live/workspaces/ws1/sessions", "live:write", "ws1", `{}`, http.StatusCreated, "sess_create"},
		{http.MethodPatch, "/v1/live/workspaces/ws1/sessions/s1", "live:write", "ws1", `{}`, http.StatusOK, "sess_update"},
		{http.MethodDelete, "/v1/live/workspaces/ws1/sessions/s1", "live:write", "ws1", "", http.StatusOK, "sess_delete"},
		{http.MethodPost, "/v1/live/workspaces/ws1/sessions/s1/rotate-token", "live:token:rotate", "ws1", "", http.StatusOK, "sess_rotate"},
		{http.MethodGet, "/v1/live/workspaces/ws1/bindings", "live:read", "ws1", "", http.StatusOK, "bind_list"},
		{http.MethodPut, "/v1/live/workspaces/ws1/bindings", "live:write", "ws1", `{}`, http.StatusOK, "bind_upsert"},
		{http.MethodDelete, "/v1/live/workspaces/ws1/bindings/7", "live:write", "ws1", "", http.StatusOK, "bind_delete"},
		{http.MethodGet, "/v1/live/workspaces/ws1/dict", "live:read", "ws1", "", http.StatusOK, "dict_list"},
		{http.MethodPut, "/v1/live/workspaces/ws1/dict", "live:write", "ws1", `{}`, http.StatusOK, "dict_upsert"},
		{http.MethodDelete, "/v1/live/workspaces/ws1/dict/9", "live:write", "ws1", "", http.StatusOK, "dict_delete"},
		{http.MethodGet, "/v1/live/workspaces/ws1/status", "live:read", "ws1", "", http.StatusOK, "ws_status"},
	}
	for _, rt := range routes {
		rr := doLive(rt.method, rt.path, rt.scope, rt.wsID, rt.body)
		if rr.Code != rt.want || called[rt.key] != 1 {
			t.Errorf("%s %s: code=%d (want %d) calls=%d", rt.method, rt.path, rr.Code, rt.want, called[rt.key])
		}
	}

	// Privilege separation: live:write MUST NOT authorize POST .../rotate-token (requires live:token:rotate).
	if rr := doLive(http.MethodPost, "/v1/live/workspaces/ws1/sessions/s1/rotate-token", "live:write", "ws1", ""); rr.Code != http.StatusForbidden {
		t.Fatalf("rotate-token with live:write expected 403, got %d", rr.Code)
	}

	// Oversized JSON body (> maxLiveBodyBytes = 16 KiB) MUST return 413 Payload Too Large.
	bigBody := `{"pad":"` + strings.Repeat("x", maxLiveBodyBytes+64) + `"}`
	if rr := doLive(http.MethodPost, "/v1/live/workspaces", "live:write", "", bigBody); rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize Live body expected 413, got %d", rr.Code)
	}

	// Invalid non-positive numeric binding/dict delete IDs rejected with 400.
	if rr := doLive(http.MethodDelete, "/v1/live/workspaces/ws1/bindings/0", "live:write", "ws1", ""); rr.Code != http.StatusBadRequest {
		t.Fatalf("binding delete id=0 expected 400, got %d", rr.Code)
	}
	if rr := doLive(http.MethodDelete, "/v1/live/workspaces/ws1/dict/abc", "live:write", "ws1", ""); rr.Code != http.StatusBadRequest {
		t.Fatalf("dict delete id=abc expected 400, got %d", rr.Code)
	}

	// Misconfigured Live auth (missing verifier, no Audience() getter, empty audience, or default-admin audience) fails closed with 503.
	misconfigs := []Config{
		{LiveOIDCVerifier: liveOIDC}, // missing delegation verifier
		{LiveDelegationVerifier: dv}, // missing live OIDC verifier
		{
			OIDCVerifier:           adminOIDC,
			LiveOIDCVerifier:       stubVerifier{validToken: "live-jwt"}, // lacks Audience() method
			LiveDelegationVerifier: dv,
		},
		{
			OIDCVerifier:           adminOIDC,
			LiveOIDCVerifier:       &stubAudienceTokenVerifier{aud: "", accepted: "live-jwt"},
			LiveDelegationVerifier: dv,
		},
		{
			OIDCVerifier:           adminOIDC,
			LiveOIDCVerifier:       &stubAudienceTokenVerifier{aud: oidc.DefaultAdminOIDCAudience, accepted: "live-jwt"},
			LiveDelegationVerifier: dv,
		},
	}
	for i, cfg := range misconfigs {
		s := NewServer(cfg, nil, nil)
		req := httptest.NewRequest(http.MethodGet, "/v1/live/workspaces", nil)
		req.Header.Set("Authorization", "Bearer live-jwt")
		rr := httptest.NewRecorder()
		s.Handler().ServeHTTP(rr, req)
		if rr.Code != http.StatusServiceUnavailable {
			t.Errorf("misconfig[%d] expected 503 fail-closed, got %d", i, rr.Code)
		}
	}
}

func TestLiveAccountSuspendedErrorMapping(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	liveOIDC := &stubAudienceTokenVerifier{aud: oidc.DefaultLiveOIDCAudience, accepted: "live-oidc-jwt"}
	dv, signActor := newTestDelegationSigner(t, now)
	srv := NewServer(Config{
		LiveOIDCVerifier:       liveOIDC,
		LiveDelegationVerifier: dv,
	}, nil, nil)
	srv.SetHandlers(Handlers{
		LiveWorkspacesList: func(context.Context, oidc.LiveActorClaims) (any, error) {
			return nil, ErrAccountSuspended
		},
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/live/workspaces", nil)
	req.Header.Set("Authorization", "Bearer live-oidc-jwt")
	req.Header.Set("X-Voicett-Actor-Token", signActor(map[string]any{
		"iss": oidc.LiveDelegationIssuer, "aud": oidc.DefaultLiveOIDCAudience,
		"sub": "usr_banned", "scope": "live:read", "jti": "suspended00000000001",
		"iat": now.Unix(), "exp": now.Add(60 * time.Second).Unix(),
	}))
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), `"account_suspended"`) {
		t.Fatalf("expected 403 account_suspended, got %d body=%s", rr.Code, rr.Body.String())
	}
}
