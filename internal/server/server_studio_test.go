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
		Audience:   oidc.DefaultStudioOIDCAudience,
		PublicKeys: map[string]string{"studio-v1": pubPEM},
		Now:        func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	sign := func(claims map[string]any) string {
		return testkit.SignES256JWT(t, priv, map[string]any{"alg": "ES256", "typ": "JWT", "kid": "studio-v1"}, claims)
	}
	return dv, sign
}

func TestStudioAuthTwoStageIsolationAndScopeEnforcement(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	adminOIDC := &stubAudienceTokenVerifier{aud: oidc.DefaultAdminOIDCAudience, accepted: "admin-oidc-jwt"}
	studioOIDC := &stubAudienceTokenVerifier{aud: oidc.DefaultStudioOIDCAudience, accepted: "studio-oidc-jwt"}
	dv, signActor := newTestDelegationSigner(t, now)

	draining := false
	srv := NewServer(Config{
		OIDCVerifier:             adminOIDC,
		StudioOIDCVerifier:       studioOIDC,
		StudioDelegationVerifier: dv,
		HealthMetaProvider:       func() HealthMeta { return HealthMeta{Draining: draining} },
	}, nil, nil)

	var seenSub, seenWS string
	srv.SetHandlers(Handlers{
		AdminOverview: func(context.Context) (any, error) {
			return map[string]any{"ok": true}, nil
		},
		StudioWorkspaceGet: func(_ context.Context, actor oidc.StudioActorClaims, wsID string) (any, error) {
			seenSub = actor.Subject
			seenWS = wsID
			return map[string]any{"workspace_id": wsID, "owner": actor.Subject}, nil
		},
		StudioWorkspaceUpdate: func(_ context.Context, actor oidc.StudioActorClaims, wsID string, _ []byte) (any, error) {
			if actor.Subject != "usr_owner" {
				return nil, ErrForbidden
			}
			return map[string]any{"updated": wsID}, nil
		},
	})
	handler := srv.Handler()

	// 1. Admin OIDC token MUST be rejected on /v1/studio/* (401).
	req := httptest.NewRequest(http.MethodGet, "/v1/studio/workspaces/ws_1", nil)
	req.Header.Set("Authorization", "Bearer admin-oidc-jwt")
	req.Header.Set("X-Voicett-Actor-Token", signActor(map[string]any{
		"iss": oidc.StudioDelegationIssuer, "aud": oidc.DefaultStudioOIDCAudience,
		"sub": "usr_owner", "scope": "studio:read", "jti": "aaaaaaaaaaaaaaaa1111",
		"iat": now.Unix(), "exp": now.Add(60 * time.Second).Unix(),
	}))
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("admin OIDC on studio expected 401, got %d", rr.Code)
	}
	if !strings.Contains(rr.Header().Get("Cache-Control"), "no-store") || rr.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("missing privacy headers: %v", rr.Header())
	}

	// 2. Studio OIDC token MUST be rejected on /v1/admin/* (401).
	reqAdmin := httptest.NewRequest(http.MethodGet, "/v1/admin/overview", nil)
	reqAdmin.Header.Set("Authorization", "Bearer studio-oidc-jwt")
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, reqAdmin)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("studio OIDC on admin expected 401, got %d", rr.Code)
	}

	// 3. Studio OIDC without X-Voicett-Actor-Token MUST be rejected (401).
	reqNoActor := httptest.NewRequest(http.MethodGet, "/v1/studio/workspaces/ws_1", nil)
	reqNoActor.Header.Set("Authorization", "Bearer studio-oidc-jwt")
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, reqNoActor)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("missing actor token expected 401, got %d", rr.Code)
	}

	// 4. Scoped actor token targeting ws_other MUST be rejected for ws_1 (403).
	reqWrongWS := httptest.NewRequest(http.MethodGet, "/v1/studio/workspaces/ws_1", nil)
	reqWrongWS.Header.Set("Authorization", "Bearer studio-oidc-jwt")
	reqWrongWS.Header.Set("X-Voicett-Actor-Token", signActor(map[string]any{
		"iss": oidc.StudioDelegationIssuer, "aud": oidc.DefaultStudioOIDCAudience,
		"sub": "usr_owner", "workspace_id": "ws_other", "scope": "studio:read", "jti": "bbbbbbbbbbbbbbbb2222",
		"iat": now.Unix(), "exp": now.Add(60 * time.Second).Unix(),
	}))
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, reqWrongWS)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("workspace_id scope mismatch expected 403, got %d", rr.Code)
	}

	// 5. Read-only actor token MUST be rejected on PATCH write (403).
	reqReadOnly := httptest.NewRequest(http.MethodPatch, "/v1/studio/workspaces/ws_1", bytes.NewBufferString(`{"max_chars":50}`))
	reqReadOnly.Header.Set("Authorization", "Bearer studio-oidc-jwt")
	reqReadOnly.Header.Set("X-Voicett-Actor-Token", signActor(map[string]any{
		"iss": oidc.StudioDelegationIssuer, "aud": oidc.DefaultStudioOIDCAudience,
		"sub": "usr_owner", "workspace_id": "ws_1", "scope": "studio:read", "jti": "cccccccccccccccc3333",
		"iat": now.Unix(), "exp": now.Add(60 * time.Second).Unix(),
	}))
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, reqReadOnly)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("read-only scope on write expected 403, got %d", rr.Code)
	}

	// 6. Valid two-stage request succeeds, and replaying the exact same actor JWT fails (401).
	goodActor := signActor(map[string]any{
		"iss": oidc.StudioDelegationIssuer, "aud": oidc.DefaultStudioOIDCAudience,
		"sub": "usr_owner", "workspace_id": "ws_1", "scope": "studio:read", "jti": "dddddddddddddddd4444",
		"iat": now.Unix(), "exp": now.Add(60 * time.Second).Unix(),
	})
	reqGood := httptest.NewRequest(http.MethodGet, "/v1/studio/workspaces/ws_1", nil)
	reqGood.Header.Set("Authorization", "Bearer studio-oidc-jwt")
	reqGood.Header.Set("X-Voicett-Actor-Token", goodActor)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, reqGood)
	if rr.Code != http.StatusOK || seenSub != "usr_owner" || seenWS != "ws_1" {
		t.Fatalf("valid two-stage request failed: code=%d sub=%q ws=%q", rr.Code, seenSub, seenWS)
	}

	reqReplay := httptest.NewRequest(http.MethodGet, "/v1/studio/workspaces/ws_1", nil)
	reqReplay.Header.Set("Authorization", "Bearer studio-oidc-jwt")
	reqReplay.Header.Set("X-Voicett-Actor-Token", goodActor)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, reqReplay)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("replayed actor token expected 401, got %d", rr.Code)
	}

	// 7. Handler ErrForbidden maps to HTTP 403.
	reqOtherUser := httptest.NewRequest(http.MethodPatch, "/v1/studio/workspaces/ws_1", bytes.NewBufferString(`{"max_chars":50}`))
	reqOtherUser.Header.Set("Authorization", "Bearer studio-oidc-jwt")
	reqOtherUser.Header.Set("X-Voicett-Actor-Token", signActor(map[string]any{
		"iss": oidc.StudioDelegationIssuer, "aud": oidc.DefaultStudioOIDCAudience,
		"sub": "usr_attacker", "workspace_id": "ws_1", "scope": "studio:write", "jti": "eeeeeeeeeeeeeeee5555",
		"iat": now.Unix(), "exp": now.Add(60 * time.Second).Unix(),
	}))
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, reqOtherUser)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("non-owner PATCH expected 403, got %d", rr.Code)
	}

	// 8. Draining rejects write with 503.
	draining = true
	reqDrain := httptest.NewRequest(http.MethodPatch, "/v1/studio/workspaces/ws_1", bytes.NewBufferString(`{"max_chars":50}`))
	reqDrain.Header.Set("Authorization", "Bearer studio-oidc-jwt")
	reqDrain.Header.Set("X-Voicett-Actor-Token", signActor(map[string]any{
		"iss": oidc.StudioDelegationIssuer, "aud": oidc.DefaultStudioOIDCAudience,
		"sub": "usr_owner", "workspace_id": "ws_1", "scope": "studio:write", "jti": "ffffffffffffffff6666",
		"iat": now.Unix(), "exp": now.Add(60 * time.Second).Unix(),
	}))
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, reqDrain)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("draining write expected 503, got %d", rr.Code)
	}
}

func TestStudioAuthRejectsAdminAudienceCollision(t *testing.T) {
	now := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	shared := &stubAudienceTokenVerifier{aud: oidc.DefaultAdminOIDCAudience, accepted: "shared-jwt"}
	dv, _ := newTestDelegationSigner(t, now)

	srv := NewServer(Config{
		OIDCVerifier:             shared,
		StudioOIDCVerifier:       shared,
		StudioDelegationVerifier: dv,
	}, nil, nil)

	req := httptest.NewRequest(http.MethodGet, "/v1/studio/workspaces", nil)
	req.Header.Set("Authorization", "Bearer shared-jwt")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected fail-closed 503 on audience collision, got %d", rr.Code)
	}
}

func TestStudioAllRoutesScopeIsolationMisconfigAndBodyLimit413(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	adminOIDC := &stubAudienceTokenVerifier{aud: oidc.DefaultAdminOIDCAudience, accepted: "admin-jwt"}
	studioOIDC := &stubAudienceTokenVerifier{aud: oidc.DefaultStudioOIDCAudience, accepted: "studio-jwt"}
	dv, signActor := newTestDelegationSigner(t, now)

	srv := NewServer(Config{
		OIDCVerifier:             adminOIDC,
		StudioOIDCVerifier:       studioOIDC,
		StudioDelegationVerifier: dv,
	}, nil, nil)

	called := make(map[string]int)
	okPayload := func(name string) any {
		called[name]++
		return map[string]any{"route": name}
	}
	srv.SetHandlers(Handlers{
		StudioWorkspacesList:   func(context.Context, oidc.StudioActorClaims) (any, error) { return okPayload("ws_list"), nil },
		StudioWorkspacesCreate: func(context.Context, oidc.StudioActorClaims, []byte) (any, error) { return okPayload("ws_create"), nil },
		StudioWorkspaceGet:     func(context.Context, oidc.StudioActorClaims, string) (any, error) { return okPayload("ws_get"), nil },
		StudioWorkspaceUpdate: func(context.Context, oidc.StudioActorClaims, string, []byte) (any, error) {
			return okPayload("ws_update"), nil
		},
		StudioWorkspaceDelete: func(context.Context, oidc.StudioActorClaims, string) (any, error) { return okPayload("ws_delete"), nil },
		StudioSessionsList:    func(context.Context, oidc.StudioActorClaims, string) (any, error) { return okPayload("sess_list"), nil },
		StudioSessionsCreate: func(context.Context, oidc.StudioActorClaims, string, []byte) (any, error) {
			return okPayload("sess_create"), nil
		},
		StudioSessionUpdate: func(context.Context, oidc.StudioActorClaims, string, string, []byte) (any, error) {
			return okPayload("sess_update"), nil
		},
		StudioSessionDelete: func(context.Context, oidc.StudioActorClaims, string, string) (any, error) {
			return okPayload("sess_delete"), nil
		},
		StudioSessionRotateToken: func(context.Context, oidc.StudioActorClaims, string, string) (any, error) {
			return okPayload("sess_rotate"), nil
		},
		StudioBindingsList: func(context.Context, oidc.StudioActorClaims, string) (any, error) { return okPayload("bind_list"), nil },
		StudioBindingsUpsert: func(context.Context, oidc.StudioActorClaims, string, []byte) (any, error) {
			return okPayload("bind_upsert"), nil
		},
		StudioBindingsDelete: func(context.Context, oidc.StudioActorClaims, string, int64) (any, error) {
			return okPayload("bind_delete"), nil
		},
		StudioDictList: func(context.Context, oidc.StudioActorClaims, string) (any, error) { return okPayload("dict_list"), nil },
		StudioDictUpsert: func(context.Context, oidc.StudioActorClaims, string, []byte) (any, error) {
			return okPayload("dict_upsert"), nil
		},
		StudioDictDelete: func(context.Context, oidc.StudioActorClaims, string, int64) (any, error) {
			return okPayload("dict_delete"), nil
		},
		StudioWorkspaceStatus: func(context.Context, oidc.StudioActorClaims, string) (any, error) { return okPayload("ws_status"), nil },
	})
	handler := srv.Handler()

	jtiSeq := 0
	doStudio := func(method, path, scope, wsID, body string) *httptest.ResponseRecorder {
		jtiSeq++
		claims := map[string]any{
			"iss":   oidc.StudioDelegationIssuer,
			"aud":   oidc.DefaultStudioOIDCAudience,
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
		req.Header.Set("Authorization", "Bearer studio-jwt")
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
		{http.MethodGet, "/v1/studio/workspaces", "studio:read", "", "", http.StatusOK, "ws_list"},
		{http.MethodPost, "/v1/studio/workspaces", "studio:write", "", `{}`, http.StatusCreated, "ws_create"},
		{http.MethodGet, "/v1/studio/workspaces/ws1", "studio:read", "ws1", "", http.StatusOK, "ws_get"},
		{http.MethodPatch, "/v1/studio/workspaces/ws1", "studio:write", "ws1", `{}`, http.StatusOK, "ws_update"},
		{http.MethodDelete, "/v1/studio/workspaces/ws1", "studio:write", "ws1", "", http.StatusOK, "ws_delete"},
		{http.MethodGet, "/v1/studio/workspaces/ws1/sessions", "studio:read", "ws1", "", http.StatusOK, "sess_list"},
		{http.MethodPost, "/v1/studio/workspaces/ws1/sessions", "studio:write", "ws1", `{}`, http.StatusCreated, "sess_create"},
		{http.MethodPatch, "/v1/studio/workspaces/ws1/sessions/s1", "studio:write", "ws1", `{}`, http.StatusOK, "sess_update"},
		{http.MethodDelete, "/v1/studio/workspaces/ws1/sessions/s1", "studio:write", "ws1", "", http.StatusOK, "sess_delete"},
		{http.MethodPost, "/v1/studio/workspaces/ws1/sessions/s1/rotate-token", "studio:token:rotate", "ws1", "", http.StatusOK, "sess_rotate"},
		{http.MethodGet, "/v1/studio/workspaces/ws1/bindings", "studio:read", "ws1", "", http.StatusOK, "bind_list"},
		{http.MethodPut, "/v1/studio/workspaces/ws1/bindings", "studio:write", "ws1", `{}`, http.StatusOK, "bind_upsert"},
		{http.MethodDelete, "/v1/studio/workspaces/ws1/bindings/7", "studio:write", "ws1", "", http.StatusOK, "bind_delete"},
		{http.MethodGet, "/v1/studio/workspaces/ws1/dict", "studio:read", "ws1", "", http.StatusOK, "dict_list"},
		{http.MethodPut, "/v1/studio/workspaces/ws1/dict", "studio:write", "ws1", `{}`, http.StatusOK, "dict_upsert"},
		{http.MethodDelete, "/v1/studio/workspaces/ws1/dict/9", "studio:write", "ws1", "", http.StatusOK, "dict_delete"},
		{http.MethodGet, "/v1/studio/workspaces/ws1/status", "studio:read", "ws1", "", http.StatusOK, "ws_status"},
	}
	for _, rt := range routes {
		rr := doStudio(rt.method, rt.path, rt.scope, rt.wsID, rt.body)
		if rr.Code != rt.want || called[rt.key] != 1 {
			t.Errorf("%s %s: code=%d (want %d) calls=%d", rt.method, rt.path, rr.Code, rt.want, called[rt.key])
		}
	}

	// Privilege separation: studio:write MUST NOT authorize POST .../rotate-token (requires studio:token:rotate).
	if rr := doStudio(http.MethodPost, "/v1/studio/workspaces/ws1/sessions/s1/rotate-token", "studio:write", "ws1", ""); rr.Code != http.StatusForbidden {
		t.Fatalf("rotate-token with studio:write expected 403, got %d", rr.Code)
	}

	// Oversized JSON body (> maxStudioBodyBytes = 16 KiB) MUST return 413 Payload Too Large.
	bigBody := `{"pad":"` + strings.Repeat("x", maxStudioBodyBytes+64) + `"}`
	if rr := doStudio(http.MethodPost, "/v1/studio/workspaces", "studio:write", "", bigBody); rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize Studio body expected 413, got %d", rr.Code)
	}

	// Invalid non-positive numeric binding/dict delete IDs rejected with 400.
	if rr := doStudio(http.MethodDelete, "/v1/studio/workspaces/ws1/bindings/0", "studio:write", "ws1", ""); rr.Code != http.StatusBadRequest {
		t.Fatalf("binding delete id=0 expected 400, got %d", rr.Code)
	}
	if rr := doStudio(http.MethodDelete, "/v1/studio/workspaces/ws1/dict/abc", "studio:write", "ws1", ""); rr.Code != http.StatusBadRequest {
		t.Fatalf("dict delete id=abc expected 400, got %d", rr.Code)
	}

	// Misconfigured Studio auth (missing verifier, no Audience() getter, empty audience, or default-admin audience) fails closed with 503.
	misconfigs := []Config{
		{StudioOIDCVerifier: studioOIDC}, // missing delegation verifier
		{StudioDelegationVerifier: dv},   // missing studio OIDC verifier
		{
			OIDCVerifier:             adminOIDC,
			StudioOIDCVerifier:       stubVerifier{validToken: "studio-jwt"}, // lacks Audience() method
			StudioDelegationVerifier: dv,
		},
		{
			OIDCVerifier:             adminOIDC,
			StudioOIDCVerifier:       &stubAudienceTokenVerifier{aud: "", accepted: "studio-jwt"},
			StudioDelegationVerifier: dv,
		},
		{
			OIDCVerifier:             adminOIDC,
			StudioOIDCVerifier:       &stubAudienceTokenVerifier{aud: oidc.DefaultAdminOIDCAudience, accepted: "studio-jwt"},
			StudioDelegationVerifier: dv,
		},
	}
	for i, cfg := range misconfigs {
		s := NewServer(cfg, nil, nil)
		req := httptest.NewRequest(http.MethodGet, "/v1/studio/workspaces", nil)
		req.Header.Set("Authorization", "Bearer studio-jwt")
		rr := httptest.NewRecorder()
		s.Handler().ServeHTTP(rr, req)
		if rr.Code != http.StatusServiceUnavailable {
			t.Errorf("misconfig[%d] expected 503 fail-closed, got %d", i, rr.Code)
		}
	}
}
