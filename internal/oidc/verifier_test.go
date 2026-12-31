package oidc

import (
	"bytes"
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
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/liria24/voicett/internal/testkit"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func signES256Token(t *testing.T, priv *ecdsa.PrivateKey, header, claims map[string]any) string {
	t.Helper()
	return testkit.SignES256JWT(t, priv, header, claims)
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
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("generate EC key: %v", err)
		}
		jwksPayload, err := json.Marshal(jwksDocument{
			Keys: []jwkEntry{ecJWK("ec-1", &ecKey.PublicKey)},
		})
		if err != nil {
			t.Fatalf("marshal jwks: %v", err)
		}

		var (
			fetches     atomic.Int32
			notMods     atomic.Int32
			enteredOnce sync.Once
			etagValue   = `"jwks-v1"`
		)
		firstEntered := make(chan struct{})
		releaseFirst := make(chan struct{})
		gateFirstFetch := atomic.Bool{}
		gateFirstFetch.Store(true)

		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if fetches.Add(1) == 1 && gateFirstFetch.Load() {
					enteredOnce.Do(func() { close(firstEntered) })
					<-releaseFirst
				}
				if r.Header.Get("If-None-Match") == etagValue {
					notMods.Add(1)
					return &http.Response{
						StatusCode: http.StatusNotModified,
						Header:     make(http.Header),
						Body:       io.NopCloser(bytes.NewReader(nil)),
						Request:    r,
					}, nil
				}
				hdr := make(http.Header)
				hdr.Set("ETag", etagValue)
				hdr.Set("Content-Type", "application/json")
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     hdr,
					Body:       io.NopCloser(bytes.NewReader(jwksPayload)),
					Request:    r,
				}, nil
			}),
		}

		const jwksURL = "https://jwks.example.test/keys"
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
			JWKSURL:         jwksURL,
			AllowedSubjects: []string{"worker:voicett-web"},
			CacheTTL:        10 * time.Minute,
			HTTPClient:      client,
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
		<-firstEntered
		synctest.Wait()
		close(releaseFirst)
		wg.Wait()
		if fetches.Load() != 1 {
			t.Fatalf("expected singleflight to coalesce 8 cold calls into 1 fetch, got %d", fetches.Load())
		}

		// 2. After hard CacheTTL expires, refresh sends If-None-Match and honors 304 Not Modified.
		gateFirstFetch.Store(false)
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
			JWKSURL:         jwksURL,
			AllowedSubjects: []string{"worker:voicett-web"},
			CacheTTL:        10 * time.Minute,
			HTTPClient:      client,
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
	})
}

func TestVerifierCooldownOnColdAndExpiredJWKSOutageAndETagClear(t *testing.T) {
	ecKey1, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ecKey2, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)

	var (
		mu          sync.Mutex
		failJWKS    = true
		emitETag    = true
		activeKeys  = []jwkEntry{ecJWK("k1", &ecKey1.PublicKey)}
		ifNoneMatch []string
		fetches     atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetches.Add(1)
		mu.Lock()
		fail := failJWKS
		sendETag := emitETag
		keysCopy := append([]jwkEntry(nil), activeKeys...)
		ifNoneMatch = append(ifNoneMatch, r.Header.Get("If-None-Match"))
		mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if sendETag {
			w.Header().Set("ETag", `"etag-v1"`)
		}
		_ = json.NewEncoder(w).Encode(jwksDocument{Keys: keysCopy})
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advanceNow := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}
	v, err := NewVerifier(Config{
		Issuer:             "https://oidc.cloudflare.com/accounts/acc123",
		Audience:           "https://voicett-api.internal",
		JWKSURL:            srv.URL,
		AllowedSubjects:    []string{"worker:voicett-web"},
		CacheTTL:           5 * time.Minute,
		MinRefreshInterval: 30 * time.Second,
		Now:                getNow,
	})
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}

	makeToken := func(priv *ecdsa.PrivateKey, kid string) string {
		return signES256Token(t, priv, map[string]any{"alg": "ES256", "kid": kid}, map[string]any{
			"iss": "https://oidc.cloudflare.com/accounts/acc123",
			"sub": "worker:voicett-web",
			"aud": "https://voicett-api.internal",
			"exp": getNow().Add(time.Hour).Unix(),
		})
	}

	// 1. Cold start outage: first Verify fails with ErrJWKSFetch; second within cooldown does NOT hammer JWKS.
	tok1 := makeToken(ecKey1, "k1")
	if _, err := v.Verify(context.Background(), tok1); !errors.Is(err, ErrJWKSFetch) {
		t.Fatalf("expected ErrJWKSFetch on cold outage, got %v", err)
	}
	advanceNow(10 * time.Second)
	if _, err := v.Verify(context.Background(), tok1); !errors.Is(err, ErrJWKSFetch) {
		t.Fatalf("expected ErrJWKSFetch during cold cooldown, got %v", err)
	}
	if fetches.Load() != 1 {
		t.Fatalf("expected 1 JWKS fetch during cold failure cooldown, got %d", fetches.Load())
	}

	// 2. After cooldown passes and upstream recovers with ETag, cache populates.
	mu.Lock()
	failJWKS = false
	mu.Unlock()
	advanceNow(25 * time.Second)
	if _, err := v.Verify(context.Background(), tok1); err != nil {
		t.Fatalf("Verify after recovery failed: %v", err)
	}
	if fetches.Load() != 2 {
		t.Fatalf("expected 2 fetches after recovery, got %d", fetches.Load())
	}

	// 3. Cache expires while upstream fails again: first request attempts refresh and falls back to cached key;
	// second request within cooldown also falls back WITHOUT hammering JWKS.
	mu.Lock()
	failJWKS = true
	mu.Unlock()
	advanceNow(6 * time.Minute)
	if _, err := v.Verify(context.Background(), tok1); err != nil {
		t.Fatalf("expected stale key fallback on expired refresh failure, got %v", err)
	}
	advanceNow(5 * time.Second)
	if _, err := v.Verify(context.Background(), tok1); err != nil {
		t.Fatalf("expected stale key fallback during expired cooldown, got %v", err)
	}
	if fetches.Load() != 3 {
		t.Fatalf("expected 3 fetches total (cooldown honored when !cacheFresh), got %d", fetches.Load())
	}

	// 4. Upstream returns 200 OK WITHOUT ETag -> cached jwksETag must be cleared so subsequent refresh omits If-None-Match.
	mu.Lock()
	failJWKS = false
	emitETag = false
	activeKeys = []jwkEntry{ecJWK("k2", &ecKey2.PublicKey)}
	mu.Unlock()
	advanceNow(35 * time.Second)
	tok2 := makeToken(ecKey2, "k2")
	if _, err := v.Verify(context.Background(), tok2); err != nil {
		t.Fatalf("Verify k2 after 200 without ETag failed: %v", err)
	}

	advanceNow(6 * time.Minute)
	if _, err := v.Verify(context.Background(), tok2); err != nil {
		t.Fatalf("Verify k2 on next expired refresh failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(ifNoneMatch) != 5 {
		t.Fatalf("expected 5 total fetches, got %d (%v)", len(ifNoneMatch), ifNoneMatch)
	}
	if ifNoneMatch[3] != `"etag-v1"` {
		t.Fatalf("expected fetch #4 to send previous ETag, got %q", ifNoneMatch[3])
	}
	if ifNoneMatch[4] != "" {
		t.Fatalf("expected fetch #5 to omit If-None-Match after 200 without ETag, got %q", ifNoneMatch[4])
	}
}

func TestVerifierAnonymousKeyIsolationAndDuplicateKid(t *testing.T) {
	anonKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	dupKey1, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	dupKey2, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(jwksDocument{
			Keys: []jwkEntry{
				ecJWK("", &anonKey.PublicKey),
				ecJWK("dup-1", &dupKey1.PublicKey),
				ecJWK("dup-1", &dupKey2.PublicKey),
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

	claims := map[string]any{
		"iss": "https://oidc.cloudflare.com/accounts/acc123",
		"sub": "worker:voicett-web",
		"aud": "https://voicett-api.internal",
		"exp": now.Add(5 * time.Minute).Unix(),
	}

	// Synthetic kid="_anon_0" must NEVER match an anonymous JWK.
	spoofAnonTok := signES256Token(t, anonKey, map[string]any{"alg": "ES256", "kid": "_anon_0"}, claims)
	if _, err := v.Verify(context.Background(), spoofAnonTok); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("expected ErrKeyNotFound for synthetic kid=_anon_0, got %v", err)
	}

	// Duplicate kid "dup-1" deterministically keeps the first key (dupKey1) and rejects dupKey2.
	tokDup1 := signES256Token(t, dupKey1, map[string]any{"alg": "ES256", "kid": "dup-1"}, claims)
	if _, err := v.Verify(context.Background(), tokDup1); err != nil {
		t.Fatalf("expected first duplicate kid key to verify, got %v", err)
	}
	tokDup2 := signES256Token(t, dupKey2, map[string]any{"alg": "ES256", "kid": "dup-1"}, claims)
	if _, err := v.Verify(context.Background(), tokDup2); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected second duplicate kid key rejected with ErrInvalidToken, got %v", err)
	}

	// Single anonymous JWK still verifies a JWT that legitimately omits kid.
	anonSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(jwksDocument{
			Keys: []jwkEntry{ecJWK("", &anonKey.PublicKey)},
		})
	}))
	defer anonSrv.Close()
	vAnon, err := NewVerifier(Config{
		Issuer:          "https://oidc.cloudflare.com/accounts/acc123",
		Audience:        "https://voicett-api.internal",
		JWKSURL:         anonSrv.URL,
		AllowedSubjects: []string{"worker:voicett-web"},
		Now:             func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewVerifier anon: %v", err)
	}
	noKidTok := signES256Token(t, anonKey, map[string]any{"alg": "ES256"}, claims)
	if _, err := vAnon.Verify(context.Background(), noKidTok); err != nil {
		t.Fatalf("expected JWT without kid to match single anonymous key, got %v", err)
	}
	if _, err := vAnon.Verify(context.Background(), spoofAnonTok); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("expected kid=_anon_0 rejected against single anonymous JWK, got %v", err)
	}
}

func TestSharedJWKSCacheDeduplicatesFetchesAcrossVerifiers(t *testing.T) {
	t.Parallel()
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate EC key: %v", err)
	}
	var fetches atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetches.Add(1)
		_ = json.NewEncoder(w).Encode(jwksDocument{
			Keys: []jwkEntry{ecJWK("shared-1", &ecKey.PublicKey)},
		})
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	vAdmin, err := NewVerifier(Config{
		Issuer:          "https://oidc.cloudflare.com/accounts/acc123",
		Audience:        "https://voicett-api.internal/admin",
		JWKSURL:         srv.URL,
		AllowedSubjects: []string{"worker:voicett-web"},
		Now:             func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewVerifier admin: %v", err)
	}
	vStudio, err := NewVerifier(Config{
		Issuer:          "https://oidc.cloudflare.com/accounts/acc123",
		Audience:        "https://voicett-api.internal/studio",
		JWKSURL:         srv.URL,
		JWKSCache:       vAdmin.JWKSCache(),
		AllowedSubjects: []string{"worker:voicett-web"},
		Now:             func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewVerifier studio: %v", err)
	}

	adminTok := signES256Token(t, ecKey, map[string]any{"alg": "ES256", "kid": "shared-1"}, map[string]any{
		"iss": "https://oidc.cloudflare.com/accounts/acc123",
		"sub": "worker:voicett-web",
		"aud": "https://voicett-api.internal/admin",
		"exp": now.Add(5 * time.Minute).Unix(),
	})
	studioTok := signES256Token(t, ecKey, map[string]any{"alg": "ES256", "kid": "shared-1"}, map[string]any{
		"iss": "https://oidc.cloudflare.com/accounts/acc123",
		"sub": "worker:voicett-web",
		"aud": "https://voicett-api.internal/studio",
		"exp": now.Add(5 * time.Minute).Unix(),
	})

	if _, err := vAdmin.Verify(context.Background(), adminTok); err != nil {
		t.Fatalf("vAdmin.Verify: %v", err)
	}
	if _, err := vStudio.Verify(context.Background(), studioTok); err != nil {
		t.Fatalf("vStudio.Verify: %v", err)
	}
	if got := fetches.Load(); got != 1 {
		t.Fatalf("expected shared JWKSCache to fetch JWKS once across both verifiers, got %d", got)
	}
}

func TestVerifierCryptographicAndBoundsHardening(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	weakRSAKey, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}

	// Build a JWKS containing:
	// - valid EC key ("ec-ok")
	// - valid RSA key ("rsa-ok")
	// - off-curve EC key ("ec-offcurve")
	// - weak 1024-bit RSA key ("rsa-weak")
	// - even-exponent RSA key ("rsa-even")
	// - non-sig encryption key ("ec-enc", use="enc")
	offCurveJWK := jwkEntry{
		Kty: "EC", Crv: "P-256", Kid: "ec-offcurve", Use: "sig",
		X: base64.RawURLEncoding.EncodeToString(make([]byte, 32)),
		Y: base64.RawURLEncoding.EncodeToString(make([]byte, 32)),
	}
	weakRSA := rsaJWK("rsa-weak", &weakRSAKey.PublicKey)
	evenRSA := rsaJWK("rsa-even", &rsaKey.PublicKey)
	evenRSA.E = base64.RawURLEncoding.EncodeToString([]byte{0x04})
	encEC := ecJWK("ec-enc", &ecKey.PublicKey)
	encEC.Use = "enc"

	ecNoAlg := ecJWK("ec-noalg", &ecKey.PublicKey)
	ecNoAlg.Alg = ""
	rsaNoAlg := rsaJWK("rsa-noalg", &rsaKey.PublicKey)
	rsaNoAlg.Alg = ""

	jwksPayload, err := json.Marshal(jwksDocument{
		Keys: []jwkEntry{
			ecJWK("ec-ok", &ecKey.PublicKey),
			rsaJWK("rsa-ok", &rsaKey.PublicKey),
			ecNoAlg,
			rsaNoAlg,
			offCurveJWK,
			weakRSA,
			evenRSA,
			encEC,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/oversize" {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(bytes.NewReader(bytes.Repeat([]byte(" "), maxJWKSResponseBytes+64))),
					Request:    r,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(bytes.NewReader(jwksPayload)),
				Request:    r,
			}, nil
		}),
	}

	v, err := NewVerifier(Config{
		Issuer:          "https://oidc.cloudflare.com/accounts/acc123",
		Audience:        "https://voicett-api.internal",
		JWKSURL:         "https://jwks.example.test/keys",
		AllowedSubjects: []string{"worker:voicett-web"},
		HTTPClient:      client,
		Now:             func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}

	baseClaims := map[string]any{
		"iss": "https://oidc.cloudflare.com/accounts/acc123",
		"sub": "worker:voicett-web",
		"aud": "https://voicett-api.internal",
		"exp": now.Add(5 * time.Minute).Unix(),
	}

	// 1. Off-curve EC, weak RSA (<2048), even-exponent RSA, and use="enc" keys MUST all be skipped.
	for _, badKid := range []string{"ec-offcurve", "rsa-weak", "rsa-even", "ec-enc"} {
		tok := signES256Token(t, ecKey, map[string]any{"alg": "ES256", "kid": badKid}, baseClaims)
		if _, err := v.Verify(context.Background(), tok); err == nil {
			t.Errorf("expected rejected/unloaded JWK kid=%q to fail verification", badKid)
		}
	}

	// 2. Algorithm / key-type confusion: alg=none, HS256, RS256 against EC key & ES256 against RSA key MUST fail closed.
	makeUnsignedToken := func(header, claims map[string]any, sig string) string {
		hb, _ := json.Marshal(header)
		pb, _ := json.Marshal(claims)
		return base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(pb) + "." + sig
	}
	for _, tc := range []struct {
		name string
		tok  string
	}{
		{"alg=none unsigned token", makeUnsignedToken(map[string]any{"alg": "none", "kid": "ec-ok"}, baseClaims, "")},
		{"alg=HS256 symmetric downgrade", makeUnsignedToken(map[string]any{"alg": "HS256", "kid": "ec-ok"}, baseClaims, base64.RawURLEncoding.EncodeToString([]byte("forged-hmac")))},
		{"RS256 against ES256-pinned EC key", signRS256Token(t, rsaKey, map[string]any{"alg": "RS256", "kid": "ec-ok"}, baseClaims)},
		{"RS256 against alg-less EC key", signRS256Token(t, rsaKey, map[string]any{"alg": "RS256", "kid": "ec-noalg"}, baseClaims)},
		{"ES256 against alg-less RSA key", signES256Token(t, ecKey, map[string]any{"alg": "ES256", "kid": "rsa-noalg"}, baseClaims)},
	} {
		if _, err := v.Verify(context.Background(), tc.tok); !errors.Is(err, ErrKeyNotFound) && !errors.Is(err, ErrInvalidToken) {
			t.Fatalf("%s: expected ErrKeyNotFound or ErrInvalidToken, got %v", tc.name, err)
		}
	}

	// 3. Future nbf beyond clock skew MUST be rejected.
	nbfClaims := map[string]any{
		"iss": "https://oidc.cloudflare.com/accounts/acc123",
		"sub": "worker:voicett-web",
		"aud": "https://voicett-api.internal",
		"nbf": now.Add(2 * time.Minute).Unix(),
		"exp": now.Add(10 * time.Minute).Unix(),
	}
	nbfTok := signES256Token(t, ecKey, map[string]any{"alg": "ES256", "kid": "ec-ok"}, nbfClaims)
	if _, err := v.Verify(context.Background(), nbfTok); !errors.Is(err, ErrInvalidClaims) {
		t.Fatalf("future nbf expected ErrInvalidClaims, got %v", err)
	}

	// 4. Token exceeding maxTokenBytes MUST be rejected before crypto.
	hugeTok := string(bytes.Repeat([]byte("a"), maxTokenBytes+16))
	if _, err := v.Verify(context.Background(), hugeTok); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("oversize token expected ErrInvalidToken, got %v", err)
	}

	// 5. Oversize JWKS response (> maxJWKSResponseBytes) MUST fail closed.
	vBig, err := NewVerifier(Config{
		Issuer:          "https://oidc.cloudflare.com/accounts/acc123",
		Audience:        "https://voicett-api.internal",
		JWKSURL:         "https://jwks.example.test/oversize",
		AllowedSubjects: []string{"worker:voicett-web"},
		HTTPClient:      client,
		Now:             func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewVerifier oversize: %v", err)
	}
	if err := vBig.Warmup(context.Background()); err == nil {
		t.Fatal("oversize JWKS Warmup expected error, got nil")
	}
	validTok := signES256Token(t, ecKey, map[string]any{"alg": "ES256", "kid": "ec-ok"}, baseClaims)
	if _, err := vBig.Verify(context.Background(), validTok); !errors.Is(err, ErrJWKSFetch) {
		t.Fatalf("oversize JWKS Verify expected ErrJWKSFetch, got %v", err)
	}
}
