package oidc

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/liria24/voicett/internal/testkit"
)

func generateTestP256Key(t *testing.T) (*ecdsa.PrivateKey, string) {
	t.Helper()
	return testkit.GenerateP256Key(t)
}

func signTestDelegationJWT(t *testing.T, priv *ecdsa.PrivateKey, header, claims map[string]any) string {
	t.Helper()
	return testkit.SignES256JWT(t, priv, header, claims)
}

func TestDelegationVerifierVerifyRotationReplayAndBounds(t *testing.T) {
	t.Parallel()
	priv1, pubPEM1 := generateTestP256Key(t)
	priv2, pubPEM2 := generateTestP256Key(t)

	now := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	v, err := NewDelegationVerifier(DelegationConfig{
		Audience: DefaultLiveOIDCAudience,
		PublicKeys: map[string]string{
			"live-v1": pubPEM1,
			"live-v2": pubPEM2,
		},
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewDelegationVerifier: %v", err)
	}

	tok1 := signTestDelegationJWT(t, priv1,
		map[string]any{"alg": "ES256", "typ": "JWT", "kid": "live-v1"},
		map[string]any{
			"iss":          LiveDelegationIssuer,
			"aud":          DefaultLiveOIDCAudience,
			"sub":          "usr_streamer_1",
			"workspace_id": "ws_alpha",
			"scope":        "live:read live:write",
			"jti":          "0123456789abcdef0123456789abcdef",
			"iat":          now.Unix(),
			"exp":          now.Add(60 * time.Second).Unix(),
		},
	)

	claims, err := v.Verify(tok1)
	if err != nil {
		t.Fatalf("Verify valid v1 token: %v", err)
	}
	if claims.Subject != "usr_streamer_1" || claims.WorkspaceID != "ws_alpha" || claims.Kid != "live-v1" {
		t.Fatalf("unexpected claims: %+v", claims)
	}
	if !claims.HasScope("live:read") || !claims.HasScope("live:write") || claims.HasScope("live:token:rotate") {
		t.Fatalf("expected live:read and live:write without implicit rotate: %+v", claims)
	}

	// Replay must be rejected.
	if _, err := v.Verify(tok1); !errors.Is(err, ErrReplayedToken) {
		t.Fatalf("expected ErrReplayedToken on replay, got %v", err)
	}

	// Rotation to live-v2 must verify cleanly.
	tok2 := signTestDelegationJWT(t, priv2,
		map[string]any{"alg": "ES256", "typ": "JWT", "kid": "live-v2"},
		map[string]any{
			"iss":   LiveDelegationIssuer,
			"aud":   DefaultLiveOIDCAudience,
			"sub":   "usr_streamer_2",
			"scope": "live:read",
			"jti":   "fedcba9876543210fedcba9876543210",
			"iat":   now.Unix(),
			"exp":   now.Add(30 * time.Second).Unix(),
		},
	)
	claims2, err := v.Verify(tok2)
	if err != nil {
		t.Fatalf("Verify rotated v2 token: %v", err)
	}
	if claims2.HasScope("live:write") {
		t.Fatalf("live:read must not grant live:write")
	}

	// Reject wrong audience (admin audience collision).
	badAud := signTestDelegationJWT(t, priv1,
		map[string]any{"alg": "ES256", "typ": "JWT", "kid": "live-v1"},
		map[string]any{
			"iss":   LiveDelegationIssuer,
			"aud":   DefaultAdminOIDCAudience,
			"sub":   "usr_streamer_1",
			"scope": "live:read",
			"jti":   "11111111111111111111111111111111",
			"iat":   now.Unix(),
			"exp":   now.Add(60 * time.Second).Unix(),
		},
	)
	if _, err := v.Verify(badAud); !errors.Is(err, ErrInvalidClaims) {
		t.Fatalf("expected ErrInvalidClaims for admin aud, got %v", err)
	}

	// Reject TTL > 60s.
	longTTL := signTestDelegationJWT(t, priv1,
		map[string]any{"alg": "ES256", "typ": "JWT", "kid": "live-v1"},
		map[string]any{
			"iss":   LiveDelegationIssuer,
			"aud":   DefaultLiveOIDCAudience,
			"sub":   "usr_streamer_1",
			"scope": "live:read",
			"jti":   "22222222222222222222222222222222",
			"iat":   now.Unix(),
			"exp":   now.Add(61 * time.Second).Unix(),
		},
	)
	if _, err := v.Verify(longTTL); !errors.Is(err, ErrInvalidClaims) {
		t.Fatalf("expected ErrInvalidClaims for ttl>60s, got %v", err)
	}

	// Reject unknown kid.
	unknownKid := signTestDelegationJWT(t, priv1,
		map[string]any{"alg": "ES256", "typ": "JWT", "kid": "live-v99"},
		map[string]any{
			"iss":   LiveDelegationIssuer,
			"aud":   DefaultLiveOIDCAudience,
			"sub":   "usr_streamer_1",
			"scope": "live:read",
			"jti":   "33333333333333333333333333333333",
			"iat":   now.Unix(),
			"exp":   now.Add(60 * time.Second).Unix(),
		},
	)
	if _, err := v.Verify(unknownKid); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("expected ErrKeyNotFound for unknown kid, got %v", err)
	}

	// Forged signature must fail AND must NOT pollute replay cache for that jti.
	forged := signTestDelegationJWT(t, priv2, // signed by v2 while claiming v1
		map[string]any{"alg": "ES256", "typ": "JWT", "kid": "live-v1"},
		map[string]any{
			"iss":   LiveDelegationIssuer,
			"aud":   DefaultLiveOIDCAudience,
			"sub":   "usr_streamer_1",
			"scope": "live:read",
			"jti":   "44444444444444444444444444444444",
			"iat":   now.Unix(),
			"exp":   now.Add(60 * time.Second).Unix(),
		},
	)
	if _, err := v.Verify(forged); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for mismatched key signature, got %v", err)
	}
	legitSameJTI := signTestDelegationJWT(t, priv1,
		map[string]any{"alg": "ES256", "typ": "JWT", "kid": "live-v1"},
		map[string]any{
			"iss":   LiveDelegationIssuer,
			"aud":   DefaultLiveOIDCAudience,
			"sub":   "usr_streamer_1",
			"scope": "live:read",
			"jti":   "44444444444444444444444444444444",
			"iat":   now.Unix(),
			"exp":   now.Add(60 * time.Second).Unix(),
		},
	)
	if _, err := v.Verify(legitSameJTI); err != nil {
		t.Fatalf("forged token polluted jti replay cache: %v", err)
	}
}

func TestNewDelegationVerifierRejectsAdminAudienceCollision(t *testing.T) {
	_, pubPEM := generateTestP256Key(t)
	if _, err := NewDelegationVerifier(DelegationConfig{
		Audience:   DefaultAdminOIDCAudience + "/",
		PublicKeys: map[string]string{"live-v1": pubPEM},
	}); err == nil {
		t.Fatal("expected audience collision error")
	}

	keys, err := ParseDelegationPublicKeys(`{"k1":`+mustJSON(t, pubPEM)+`}`, "")
	if err != nil || keys["k1"] == "" {
		t.Fatalf("ParseDelegationPublicKeys JSON failed: %v", err)
	}
	single, err := ParseDelegationPublicKeys(pubPEM, "")
	if err != nil || single[DefaultLiveDelegationKID] == "" {
		t.Fatalf("ParseDelegationPublicKeys single PEM failed: %v", err)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDelegationSecurityBoundariesAndReplayCacheSaturation(t *testing.T) {
	t.Parallel()
	priv, pubPEM := generateTestP256Key(t)
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	v, err := NewDelegationVerifier(DelegationConfig{
		Audience:   DefaultLiveOIDCAudience,
		PublicKeys: map[string]string{"live-v1": pubPEM},
		Now:        func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewDelegationVerifier: %v", err)
	}

	validClaims := func(jti string) map[string]any {
		return map[string]any{
			"iss":   LiveDelegationIssuer,
			"aud":   DefaultLiveOIDCAudience,
			"sub":   "usr_1",
			"scope": "live:read",
			"jti":   jti,
			"iat":   now.Unix(),
			"exp":   now.Add(30 * time.Second).Unix(),
		}
	}

	// Reject alg != ES256, typ != JWT, and out-of-bounds jti lengths (<16 or >128).
	badCases := []struct {
		name   string
		header map[string]any
		claims map[string]any
	}{
		{
			name:   "alg RS256 rejected",
			header: map[string]any{"alg": "RS256", "typ": "JWT", "kid": "live-v1"},
			claims: validClaims("0123456789abcdef"),
		},
		{
			name:   "typ JWE rejected",
			header: map[string]any{"alg": "ES256", "typ": "JWE", "kid": "live-v1"},
			claims: validClaims("0123456789abcdef"),
		},
		{
			name:   "jti too short (<16)",
			header: map[string]any{"alg": "ES256", "typ": "JWT", "kid": "live-v1"},
			claims: validClaims("short-jti"),
		},
		{
			name:   "jti too long (>128)",
			header: map[string]any{"alg": "ES256", "typ": "JWT", "kid": "live-v1"},
			claims: validClaims("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"),
		},
	}
	for _, tc := range badCases {
		tok := signTestDelegationJWT(t, priv, tc.header, tc.claims)
		if _, err := v.Verify(tok); err == nil {
			t.Errorf("%s: expected rejection, got nil", tc.name)
		}
	}

	// HasScope semantics: live:* grants all; live:write implies live:read but not rotate; empty scope rejected.
	star := LiveActorClaims{Scope: "live:*"}
	if !star.HasScope("live:read") || !star.HasScope("live:write") || !star.HasScope("live:token:rotate") || star.HasScope("") {
		t.Fatalf("unexpected live:* HasScope behavior: %+v", star)
	}
	writer := LiveActorClaims{Scope: "live:write"}
	if !writer.HasScope("live:read") || !writer.HasScope("live:write") || writer.HasScope("live:token:rotate") {
		t.Fatalf("unexpected live:write HasScope behavior: %+v", writer)
	}

	// Replay cache saturation (maxSeenDelegationID unexpired entries) must fail closed!
	v.jtiMu.Lock()
	futureExp := now.Add(time.Hour)
	for i := range maxSeenDelegationID {
		v.seenJTI["sat-"+string(rune('0'+(i%10)))+"-"+mustJSON(t, i)] = futureExp
	}
	v.jtiMu.Unlock()

	satTok := signTestDelegationJWT(t, priv,
		map[string]any{"alg": "ES256", "typ": "JWT", "kid": "live-v1"},
		validClaims("brand-new-jti-0123456789abcdef"),
	)
	if _, err := v.Verify(satTok); err == nil {
		t.Fatal("expected replay cache saturation to fail closed, got nil")
	}
}
