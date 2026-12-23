package oidc

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func signES256Token(t *testing.T, priv *ecdsa.PrivateKey, header, claims map[string]any) string {
	t.Helper()
	hb, err := json.Marshal(header)
	if err != nil {
		t.Fatalf("marshal header: %v", err)
	}
	pb, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	input := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(pb)
	digest := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("sign ES256: %v", err)
	}
	sig := make([]byte, p256CoordBytes*2)
	r.FillBytes(sig[:p256CoordBytes])
	s.FillBytes(sig[p256CoordBytes:])
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func signRS256Token(t *testing.T, priv *rsa.PrivateKey, header, claims map[string]any) string {
	t.Helper()
	hb, err := json.Marshal(header)
	if err != nil {
		t.Fatalf("marshal header: %v", err)
	}
	pb, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	input := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(pb)
	digest := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatalf("sign RS256: %v", err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func ecJWK(kid string, pub *ecdsa.PublicKey) jwkEntry {
	xBuf := make([]byte, p256CoordBytes)
	yBuf := make([]byte, p256CoordBytes)
	pub.X.FillBytes(xBuf)
	pub.Y.FillBytes(yBuf)
	return jwkEntry{
		Kty: "EC",
		Use: "sig",
		Alg: "ES256",
		Kid: kid,
		Crv: "P-256",
		X:   base64.RawURLEncoding.EncodeToString(xBuf),
		Y:   base64.RawURLEncoding.EncodeToString(yBuf),
	}
}

func rsaJWK(kid string, pub *rsa.PublicKey) jwkEntry {
	eBytes := big.NewInt(int64(pub.E)).Bytes()
	return jwkEntry{
		Kty: "RSA",
		Use: "sig",
		Alg: "RS256",
		Kid: kid,
		N:   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		E:   base64.RawURLEncoding.EncodeToString(eBytes),
	}
}

func TestVerifierES256AndRS256AndClaims(t *testing.T) {
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate EC key: %v", err)
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}

	var fetches atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetches.Add(1)
		_ = json.NewEncoder(w).Encode(jwksDocument{
			Keys: []jwkEntry{
				ecJWK("ec-1", &ecKey.PublicKey),
				rsaJWK("rsa-1", &rsaKey.PublicKey),
			},
		})
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	v, err := NewVerifier(Config{
		Issuer:          "https://oidc.cloudflare.com/accounts/acc123",
		Audience:        "https://voicett-api.internal",
		JWKSURL:         srv.URL,
		AllowedSubjects: []string{"worker:voicett-web"},
		Now:             func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}

	validClaims := map[string]any{
		"iss": "https://oidc.cloudflare.com/accounts/acc123",
		"sub": "worker:voicett-web",
		"aud": "https://voicett-api.internal",
		"iat": now.Add(-10 * time.Second).Unix(),
		"nbf": now.Add(-10 * time.Second).Unix(),
		"exp": now.Add(5 * time.Minute).Unix(),
	}

	// Valid ES256 token with string aud.
	esToken := signES256Token(t, ecKey, map[string]any{"alg": "ES256", "kid": "ec-1", "typ": "JWT"}, validClaims)
	got, err := v.Verify(context.Background(), esToken)
	if err != nil {
		t.Fatalf("Verify ES256 failed: %v", err)
	}
	if got.Subject != "worker:voicett-web" || got.Issuer != "https://oidc.cloudflare.com/accounts/acc123" {
		t.Fatalf("unexpected verified claims: %+v", got)
	}

	// Valid RS256 token with array aud (should reuse cached JWKS).
	rsClaims := map[string]any{
		"iss": "https://oidc.cloudflare.com/accounts/acc123",
		"sub": "worker:voicett-web",
		"aud": []string{"other", "https://voicett-api.internal"},
		"exp": now.Add(5 * time.Minute).Unix(),
	}
	rsToken := signRS256Token(t, rsaKey, map[string]any{"alg": "RS256", "kid": "rsa-1"}, rsClaims)
	if _, err := v.Verify(context.Background(), rsToken); err != nil {
		t.Fatalf("Verify RS256 failed: %v", err)
	}
	if fetches.Load() != 1 {
		t.Fatalf("expected 1 cached JWKS fetch, got %d", fetches.Load())
	}

	// Preview subject must be rejected (exact sub match required).
	previewClaims := map[string]any{
		"iss": "https://oidc.cloudflare.com/accounts/acc123",
		"sub": "worker:voicett-web:preview:pr42",
		"aud": "https://voicett-api.internal",
		"exp": now.Add(5 * time.Minute).Unix(),
	}
	previewTok := signES256Token(t, ecKey, map[string]any{"alg": "ES256", "kid": "ec-1"}, previewClaims)
	if _, err := v.Verify(context.Background(), previewTok); !errors.Is(err, ErrInvalidClaims) {
		t.Fatalf("expected ErrInvalidClaims for preview subject, got %v", err)
	}

	// Expired token rejected.
	expClaims := map[string]any{
		"iss": "https://oidc.cloudflare.com/accounts/acc123",
		"sub": "worker:voicett-web",
		"aud": "https://voicett-api.internal",
		"exp": now.Add(-2 * time.Minute).Unix(),
	}
	expTok := signES256Token(t, ecKey, map[string]any{"alg": "ES256", "kid": "ec-1"}, expClaims)
	if _, err := v.Verify(context.Background(), expTok); !errors.Is(err, ErrInvalidClaims) {
		t.Fatalf("expected ErrInvalidClaims for expired token, got %v", err)
	}

	// Unsupported alg=none and alg=HS256 rejected.
	noneTok := signES256Token(t, ecKey, map[string]any{"alg": "none", "kid": "ec-1"}, validClaims)
	if _, err := v.Verify(context.Background(), noneTok); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for alg=none, got %v", err)
	}
	hsTok := signES256Token(t, ecKey, map[string]any{"alg": "HS256", "kid": "ec-1"}, validClaims)
	if _, err := v.Verify(context.Background(), hsTok); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for alg=HS256, got %v", err)
	}

	// Tampered payload rejected.
	otherKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	wrongSigTok := signES256Token(t, otherKey, map[string]any{"alg": "ES256", "kid": "ec-1"}, validClaims)
	if _, err := v.Verify(context.Background(), wrongSigTok); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for wrong signature, got %v", err)
	}
}

func TestVerifierJWKSKeyRotationAndRateLimit(t *testing.T) {
	ecKey1, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ecKey2, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)

	var (
		mu      sync.Mutex
		keys    = []jwkEntry{ecJWK("k1", &ecKey1.PublicKey)}
		fetches atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetches.Add(1)
		mu.Lock()
		doc := jwksDocument{Keys: append([]jwkEntry(nil), keys...)}
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(doc)
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	v, err := NewVerifier(Config{
		Issuer:             "https://oidc.cloudflare.com/accounts/acc123",
		Audience:           "https://voicett-api.internal",
		JWKSURL:            srv.URL,
		AllowedSubjects:    []string{"worker:voicett-web"},
		MinRefreshInterval: 30 * time.Second,
		Now:                func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}

	claims := map[string]any{
		"iss": "https://oidc.cloudflare.com/accounts/acc123",
		"sub": "worker:voicett-web",
		"aud": "https://voicett-api.internal",
		"exp": now.Add(10 * time.Minute).Unix(),
	}

	// Prime cache with k1.
	tok1 := signES256Token(t, ecKey1, map[string]any{"alg": "ES256", "kid": "k1"}, claims)
	if _, err := v.Verify(context.Background(), tok1); err != nil {
		t.Fatalf("Verify k1: %v", err)
	}

	// Rotate server keys to k2.
	mu.Lock()
	keys = []jwkEntry{ecJWK("k2", &ecKey2.PublicKey)}
	mu.Unlock()

	// Within MinRefreshInterval, unknown kid does not spam JWKS endpoint.
	tok2 := signES256Token(t, ecKey2, map[string]any{"alg": "ES256", "kid": "k2"}, claims)
	if _, err := v.Verify(context.Background(), tok2); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("expected ErrKeyNotFound within refresh cooldown, got %v", err)
	}
	if fetches.Load() != 1 {
		t.Fatalf("expected 1 fetch during cooldown, got %d", fetches.Load())
	}

	// After cooldown passes, unknown kid triggers refresh and succeeds.
	now = now.Add(31 * time.Second)
	if _, err := v.Verify(context.Background(), tok2); err != nil {
		t.Fatalf("Verify k2 after rotation refresh: %v", err)
	}
	if fetches.Load() != 2 {
		t.Fatalf("expected 2 fetches after rotation, got %d", fetches.Load())
	}
}

func TestVerifierWarmupETag304AndSingleflight(t *testing.T) {
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate EC key: %v", err)
	}

	var (
		fetches   atomic.Int32
		notMods   atomic.Int32
		etagValue = `"jwks-v1"`
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetches.Add(1)
		time.Sleep(15 * time.Millisecond)
		if r.Header.Get("If-None-Match") == etagValue {
			notMods.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etagValue)
		_ = json.NewEncoder(w).Encode(jwksDocument{
			Keys: []jwkEntry{ecJWK("ec-1", &ecKey.PublicKey)},
		})
	}))
	defer srv.Close()

	var nowMu sync.Mutex
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}

	v, err := NewVerifier(Config{
		Issuer:          "https://oidc.cloudflare.com/accounts/acc123",
		Audience:        "https://voicett-api.internal",
		JWKSURL:         srv.URL,
		AllowedSubjects: []string{"worker:voicett-web"},
		CacheTTL:        10 * time.Minute,
		Now:             getNow,
	})
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}

	claims := map[string]any{
		"iss": "https://oidc.cloudflare.com/accounts/acc123",
		"sub": "worker:voicett-web",
		"aud": "https://voicett-api.internal",
		"exp": now.Add(30 * time.Minute).Unix(),
	}
	tok := signES256Token(t, ecKey, map[string]any{"alg": "ES256", "kid": "ec-1"}, claims)

	// 1. Concurrent Verify calls on cold cache coalesce into a single JWKS fetch.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := v.Verify(context.Background(), tok); err != nil {
				t.Errorf("concurrent Verify failed: %v", err)
			}
		}()
	}
	wg.Wait()
	if fetches.Load() != 1 {
		t.Fatalf("expected singleflight to coalesce 8 cold calls into 1 fetch, got %d", fetches.Load())
	}

	// 2. After hard CacheTTL expires, refresh sends If-None-Match and honors 304 Not Modified.
	nowMu.Lock()
	now = now.Add(11 * time.Minute)
	nowMu.Unlock()
	if _, err := v.Verify(context.Background(), tok); err != nil {
		t.Fatalf("Verify after 304 refresh failed: %v", err)
	}
	if notMods.Load() != 1 {
		t.Fatalf("expected 1 conditional 304 JWKS refresh, got %d", notMods.Load())
	}

	// 3. Warmup primes a fresh verifier before the first Verify.
	fetches.Store(0)
	v2, err := NewVerifier(Config{
		Issuer:          "https://oidc.cloudflare.com/accounts/acc123",
		Audience:        "https://voicett-api.internal",
		JWKSURL:         srv.URL,
		AllowedSubjects: []string{"worker:voicett-web"},
		CacheTTL:        10 * time.Minute,
		Now:             getNow,
	})
	if err != nil {
		t.Fatalf("NewVerifier v2: %v", err)
	}
	if err := v2.Warmup(context.Background()); err != nil {
		t.Fatalf("Warmup: %v", err)
	}
	if fetches.Load() != 1 {
		t.Fatalf("expected Warmup to perform 1 JWKS fetch, got %d", fetches.Load())
	}
	if _, err := v2.Verify(context.Background(), tok); err != nil {
		t.Fatalf("Verify after Warmup failed: %v", err)
	}
	if fetches.Load() != 1 {
		t.Fatalf("expected Verify after Warmup to hit cache without refetching, got %d", fetches.Load())
	}
}
