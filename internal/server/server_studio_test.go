package server

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/liria24/voicett/internal/oidc"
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
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	pubPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	dv, err := oidc.NewDelegationVerifier(oidc.DelegationConfig{
		Audience:   oidc.DefaultStudioOIDCAudience,
		PublicKeys: map[string]string{"studio-v1": pubPEM},
		Now:        func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	sign := func(claims map[string]any) string {
		hb, _ := json.Marshal(map[string]any{"alg": "ES256", "typ": "JWT", "kid": "studio-v1"})
		cb, _ := json.Marshal(claims)
		input := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(cb)
		sum := sha256.Sum256([]byte(input))
		r, s, err := ecdsa.Sign(rand.Reader, priv, sum[:])
		if err != nil {
			t.Fatal(err)
		}
		var sig [64]byte
		r.FillBytes(sig[:32])
		s.FillBytes(sig[32:])
		return input + "." + base64.RawURLEncoding.EncodeToString(sig[:])
	}
	return dv, sign
}

func TestStudioAuthTwoStageIsolationAndScopeEnforcement(t *testing.T) {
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
