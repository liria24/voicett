package oidc

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	defaultCacheTTL           = time.Hour
	defaultMinRefreshInterval = 30 * time.Second
	defaultClockSkew          = 30 * time.Second
	defaultHTTPTimeout        = 5 * time.Second
	maxJWKSResponseBytes      = 256 * 1024
	maxTokenBytes             = 16 * 1024
	p256CoordBytes            = 32
)

var (
	// ErrInvalidToken indicates malformed or cryptographically invalid JWTs.
	ErrInvalidToken = errors.New("oidc: invalid token")
	// ErrInvalidClaims indicates claim mismatch (iss, aud, sub, exp, nbf).
	ErrInvalidClaims = errors.New("oidc: invalid claims")
	// ErrKeyNotFound indicates the JWT kid was not present in the JWKS.
	ErrKeyNotFound = errors.New("oidc: signing key not found")
	// ErrJWKSFetch indicates an upstream network/HTTP failure fetching JWKS keys.
	ErrJWKSFetch = errors.New("oidc: fetch jwks")
)

// Config configures the lightweight OIDC JWT/JWKS verifier.
type Config struct {
	Issuer             string
	Audience           string
	JWKSURL            string
	AllowedSubjects    []string
	ClockSkew          time.Duration
	CacheTTL           time.Duration
	MinRefreshInterval time.Duration
	HTTPClient         *http.Client
	Now                func() time.Time
}

// VerifiedClaims holds standard verified OIDC claims extracted from a valid JWT.
type VerifiedClaims struct {
	Issuer   string
	Subject  string
	Audience []string
	IssuedAt time.Time
	Expires  time.Time
}

// Verifier verifies short-lived OIDC JWTs (ES256 / RS256) against a cached remote JWKS.
type Verifier struct {
	issuer             string
	audience           string
	jwksURL            string
	allowedSubjects    map[string]struct{}
	clockSkew          time.Duration
	cacheTTL           time.Duration
	minRefreshInterval time.Duration
	httpClient         *http.Client
	nowFn              func() time.Time

	mu                sync.RWMutex
	keys              map[string]cachedKey
	anonKeys          []cachedKey
	keysFetchedAt     time.Time
	lastRefreshAt     time.Time
	lastRefreshFailed bool
	jwksETag          string

	refreshGroup singleflight.Group
	bgRefreshing atomic.Bool
}

type keySet struct {
	byKid map[string]cachedKey
	anon  []cachedKey
}

type cachedKey struct {
	alg string
	pub crypto.PublicKey
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
	Typ string `json:"typ"`
}

type jwtClaims struct {
	Iss string          `json:"iss"`
	Sub string          `json:"sub"`
	Aud json.RawMessage `json:"aud"`
	Exp *int64          `json:"exp"`
	Nbf *int64          `json:"nbf"`
	Iat *int64          `json:"iat"`
}

type jwksDocument struct {
	Keys []jwkEntry `json:"keys"`
}

type jwkEntry struct {
	Kty string `json:"kty"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	Kid string `json:"kid"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
	N   string `json:"n"`
	E   string `json:"e"`
}

// NewVerifier validates cfg and constructs a cached JWKS OIDC verifier.
func NewVerifier(cfg Config) (*Verifier, error) {
	issuer := strings.TrimSpace(cfg.Issuer)
	if issuer == "" {
		return nil, errors.New("oidc: issuer is required")
	}
	if err := validateHTTPURL(issuer, "issuer"); err != nil {
		return nil, err
	}

	audience := strings.TrimSpace(cfg.Audience)
	if audience == "" {
		return nil, errors.New("oidc: audience is required")
	}

	jwksURL := strings.TrimSpace(cfg.JWKSURL)
	if jwksURL == "" {
		jwksURL = strings.TrimRight(issuer, "/") + "/.well-known/jwks.json"
	}
	if err := validateHTTPURL(jwksURL, "jwks_url"); err != nil {
		return nil, err
	}

	allowed := make(map[string]struct{}, len(cfg.AllowedSubjects))
	for _, raw := range cfg.AllowedSubjects {
		sub := strings.TrimSpace(raw)
		if sub != "" {
			allowed[sub] = struct{}{}
		}
	}
	if len(allowed) == 0 {
		return nil, errors.New("oidc: at least one allowed subject is required")
	}

	clockSkew := cfg.ClockSkew
	if clockSkew <= 0 {
		clockSkew = defaultClockSkew
	}
	cacheTTL := cfg.CacheTTL
	if cacheTTL <= 0 {
		cacheTTL = defaultCacheTTL
	}
	minRefresh := cfg.MinRefreshInterval
	if minRefresh <= 0 {
		minRefresh = defaultMinRefreshInterval
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout: defaultHTTPTimeout,
			Transport: &http.Transport{
				Proxy: http.ProxyFromEnvironment,
				DialContext: (&net.Dialer{
					Timeout:   3 * time.Second,
					KeepAlive: 30 * time.Second,
				}).DialContext,
				TLSHandshakeTimeout:   3 * time.Second,
				ResponseHeaderTimeout: defaultHTTPTimeout,
				IdleConnTimeout:       90 * time.Second,
				MaxIdleConns:          4,
				MaxIdleConnsPerHost:   2,
				ForceAttemptHTTP2:     true,
			},
		}
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	return &Verifier{
		issuer:             issuer,
		audience:           audience,
		jwksURL:            jwksURL,
		allowedSubjects:    allowed,
		clockSkew:          clockSkew,
		cacheTTL:           cacheTTL,
		minRefreshInterval: minRefresh,
		httpClient:         httpClient,
		nowFn:              nowFn,
		keys:               make(map[string]cachedKey),
	}, nil
}

func validateHTTPURL(raw, field string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("oidc: invalid %s %q", field, raw)
	}
	return nil
}

// Verify parses and cryptographically verifies a compact JWS OIDC token and validates standard claims.
func (v *Verifier) Verify(ctx context.Context, rawToken string) (VerifiedClaims, error) {
	token := strings.TrimSpace(rawToken)
	if token == "" || len(token) > maxTokenBytes {
		return VerifiedClaims{}, fmt.Errorf("%w: invalid token length", ErrInvalidToken)
	}

	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return VerifiedClaims{}, fmt.Errorf("%w: expected 3 JWS segments", ErrInvalidToken)
	}

	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return VerifiedClaims{}, fmt.Errorf("%w: decode header: %v", ErrInvalidToken, err)
	}
	var hdr jwtHeader
	if err := json.Unmarshal(headerBytes, &hdr); err != nil {
		return VerifiedClaims{}, fmt.Errorf("%w: unmarshal header: %v", ErrInvalidToken, err)
	}

	switch hdr.Alg {
	case "ES256", "RS256":
	default:
		return VerifiedClaims{}, fmt.Errorf("%w: unsupported alg %q", ErrInvalidToken, hdr.Alg)
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return VerifiedClaims{}, fmt.Errorf("%w: decode payload: %v", ErrInvalidToken, err)
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return VerifiedClaims{}, fmt.Errorf("%w: decode signature: %v", ErrInvalidToken, err)
	}

	var claims jwtClaims
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return VerifiedClaims{}, fmt.Errorf("%w: unmarshal claims: %v", ErrInvalidToken, err)
	}

	verified, err := v.validateClaims(claims)
	if err != nil {
		return VerifiedClaims{}, err
	}

	key, err := v.resolveKey(ctx, hdr.Kid, hdr.Alg)
	if err != nil {
		return VerifiedClaims{}, err
	}

	signingInput := parts[0] + "." + parts[1]
	if err := verifySignature(hdr.Alg, key.pub, []byte(signingInput), sigBytes); err != nil {
		return VerifiedClaims{}, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}

	return verified, nil
}

func (v *Verifier) validateClaims(c jwtClaims) (VerifiedClaims, error) {
	if c.Iss != v.issuer {
		return VerifiedClaims{}, fmt.Errorf("%w: issuer mismatch", ErrInvalidClaims)
	}

	if _, ok := v.allowedSubjects[c.Sub]; !ok {
		return VerifiedClaims{}, fmt.Errorf("%w: subject not allowed", ErrInvalidClaims)
	}

	auds, err := parseAudiences(c.Aud)
	if err != nil || !containsString(auds, v.audience) {
		return VerifiedClaims{}, fmt.Errorf("%w: audience mismatch", ErrInvalidClaims)
	}

	if c.Exp == nil || *c.Exp <= 0 {
		return VerifiedClaims{}, fmt.Errorf("%w: missing exp", ErrInvalidClaims)
	}

	now := v.nowFn().UTC()
	exp := time.Unix(*c.Exp, 0).UTC()
	if now.After(exp.Add(v.clockSkew)) {
		return VerifiedClaims{}, fmt.Errorf("%w: token expired", ErrInvalidClaims)
	}

	if c.Nbf != nil {
		nbf := time.Unix(*c.Nbf, 0).UTC()
		if now.Add(v.clockSkew).Before(nbf) {
			return VerifiedClaims{}, fmt.Errorf("%w: token not yet valid", ErrInvalidClaims)
		}
	}

	var iat time.Time
	if c.Iat != nil {
		iat = time.Unix(*c.Iat, 0).UTC()
		if now.Add(v.clockSkew).Before(iat) {
			return VerifiedClaims{}, fmt.Errorf("%w: token issued in the future", ErrInvalidClaims)
		}
	}

	return VerifiedClaims{
		Issuer:   c.Iss,
		Subject:  c.Sub,
		Audience: auds,
		IssuedAt: iat,
		Expires:  exp,
	}, nil
}

func parseAudiences(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 {
		return nil, errors.New("missing aud")
	}
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		if single == "" {
			return nil, errors.New("empty aud")
		}
		return []string{single}, nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		if len(list) == 0 {
			return nil, errors.New("empty aud list")
		}
		return list, nil
	}
	return nil, errors.New("invalid aud format")
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

// Warmup proactively fetches and caches the remote JWKS so the first incoming
// request does not pay DNS/TLS/JWKS fetch latency synchronously.
func (v *Verifier) Warmup(ctx context.Context) error {
	_, err := v.refreshJWKS(ctx)
	return err
}

func (v *Verifier) softTTL() time.Duration {
	if v.cacheTTL <= 0 {
		return 0
	}
	return (v.cacheTTL * 3) / 4
}

func (v *Verifier) triggerBackgroundRefresh() {
	if !v.bgRefreshing.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer v.bgRefreshing.Store(false)
		bgCtx, cancel := context.WithTimeout(context.Background(), defaultHTTPTimeout)
		defer cancel()
		_, _ = v.refreshJWKS(bgCtx)
	}()
}

func (v *Verifier) currentKeySetLocked() keySet {
	return keySet{
		byKid: v.keys,
		anon:  v.anonKeys,
	}
}

func (ks keySet) isEmpty() bool {
	return len(ks.byKid) == 0 && len(ks.anon) == 0
}

func (v *Verifier) resolveKey(ctx context.Context, kid, alg string) (cachedKey, error) {
	now := v.nowFn().UTC()

	v.mu.RLock()
	cacheFresh := !v.keysFetchedAt.IsZero() && now.Sub(v.keysFetchedAt) < v.cacheTTL
	softExpired := cacheFresh && now.Sub(v.keysFetchedAt) >= v.softTTL()
	refreshOnCooldown := !v.lastRefreshAt.IsZero() && now.Sub(v.lastRefreshAt) < v.minRefreshInterval
	cached := v.currentKeySetLocked()
	lastFailed := v.lastRefreshFailed
	if cacheFresh {
		if k, ok := lookupCompatibleKey(cached, kid, alg); ok {
			v.mu.RUnlock()
			if softExpired && !refreshOnCooldown {
				v.triggerBackgroundRefresh()
			}
			return k, nil
		}
		// Prevent JWKS refresh flooding when attackers send random unknown kids.
		if refreshOnCooldown {
			v.mu.RUnlock()
			return cachedKey{}, ErrKeyNotFound
		}
	} else if refreshOnCooldown {
		// Honor refresh cooldown even when cache is empty/expired so an upstream JWKS
		// outage does not cause every request to hammer JWKS serially.
		if k, ok := lookupCompatibleKey(cached, kid, alg); ok {
			v.mu.RUnlock()
			return k, nil
		}
		v.mu.RUnlock()
		if lastFailed || cached.isEmpty() {
			return cachedKey{}, fmt.Errorf("%w: refresh on cooldown after recent failure", ErrJWKSFetch)
		}
		return cachedKey{}, ErrKeyNotFound
	}
	v.mu.RUnlock()

	keys, err := v.refreshJWKS(ctx)
	if err != nil {
		// Fall back to existing cached keys if transient network error occurs on refresh.
		v.mu.RLock()
		k, ok := lookupCompatibleKey(v.currentKeySetLocked(), kid, alg)
		v.mu.RUnlock()
		if ok {
			return k, nil
		}
		return cachedKey{}, fmt.Errorf("%w: %w", ErrJWKSFetch, err)
	}

	if k, ok := lookupCompatibleKey(keys, kid, alg); ok {
		return k, nil
	}
	return cachedKey{}, ErrKeyNotFound
}

func (v *Verifier) refreshJWKS(ctx context.Context) (keySet, error) {
	ch := v.refreshGroup.DoChan("jwks", func() (any, error) {
		v.mu.RLock()
		prevETag := v.jwksETag
		v.mu.RUnlock()

		// Decouple outbound JWKS fetch from an individual caller's cancellation so one
		// timed-out request cannot abort refresh for concurrent callers.
		fetchCtx, cancel := context.WithTimeout(context.Background(), defaultHTTPTimeout)
		defer cancel()

		fetched, newETag, notModified, err := v.fetchJWKS(fetchCtx, prevETag)
		now := v.nowFn().UTC()
		if err != nil {
			v.mu.Lock()
			v.lastRefreshAt = now
			v.lastRefreshFailed = true
			v.mu.Unlock()
			return nil, err
		}

		v.mu.Lock()
		defer v.mu.Unlock()
		v.lastRefreshAt = now
		if notModified && !v.currentKeySetLocked().isEmpty() {
			v.keysFetchedAt = now
			v.lastRefreshFailed = false
			if newETag != "" {
				v.jwksETag = newETag
			}
			return v.currentKeySetLocked(), nil
		}
		v.keys = fetched.byKid
		v.anonKeys = fetched.anon
		v.keysFetchedAt = now
		v.lastRefreshFailed = false
		// Unconditionally replace jwksETag on 200 OK so omitting ETag clears any stale tag.
		v.jwksETag = newETag
		return fetched, nil
	})

	select {
	case <-ctx.Done():
		return keySet{}, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return keySet{}, res.Err
		}
		keys, _ := res.Val.(keySet)
		return keys, nil
	}
}

func lookupCompatibleKey(keys keySet, kid, alg string) (cachedKey, bool) {
	if kid != "" {
		k, ok := keys.byKid[kid]
		if !ok {
			return cachedKey{}, false
		}
		if k.alg != "" && k.alg != alg {
			return cachedKey{}, false
		}
		return k, isKeyTypeCompatible(k.pub, alg)
	}
	// If the JWT omitted kid, accept only when there is a single unambiguous compatible key.
	var match cachedKey
	matches := 0
	for _, k := range keys.byKid {
		if (k.alg == "" || k.alg == alg) && isKeyTypeCompatible(k.pub, alg) {
			match = k
			matches++
		}
	}
	for _, k := range keys.anon {
		if (k.alg == "" || k.alg == alg) && isKeyTypeCompatible(k.pub, alg) {
			match = k
			matches++
		}
	}
	if matches == 1 {
		return match, true
	}
	return cachedKey{}, false
}

func isKeyTypeCompatible(pub crypto.PublicKey, alg string) bool {
	switch alg {
	case "ES256":
		_, ok := pub.(*ecdsa.PublicKey)
		return ok
	case "RS256":
		_, ok := pub.(*rsa.PublicKey)
		return ok
	default:
		return false
	}
}

func (v *Verifier) fetchJWKS(ctx context.Context, ifNoneMatch string) (keySet, string, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.jwksURL, nil)
	if err != nil {
		return keySet{}, "", false, err
	}
	req.Header.Set("Accept", "application/json")
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}

	resp, err := v.httpClient.Do(req)
	if err != nil {
		return keySet{}, "", false, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()

	etag := strings.TrimSpace(resp.Header.Get("ETag"))
	if resp.StatusCode == http.StatusNotModified {
		return keySet{}, etag, true, nil
	}
	if resp.StatusCode != http.StatusOK {
		return keySet{}, "", false, fmt.Errorf("unexpected jwks status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxJWKSResponseBytes+1))
	if err != nil {
		return keySet{}, "", false, err
	}
	if len(body) > maxJWKSResponseBytes {
		return keySet{}, "", false, errors.New("jwks payload exceeds size limit")
	}

	var doc jwksDocument
	if err := json.Unmarshal(body, &doc); err != nil {
		return keySet{}, "", false, fmt.Errorf("decode jwks: %w", err)
	}

	parsed := keySet{
		byKid: make(map[string]cachedKey, len(doc.Keys)),
	}
	for _, entry := range doc.Keys {
		if entry.Use != "" && entry.Use != "sig" {
			continue
		}
		pub, err := parseJWKPublicKey(entry)
		if err != nil {
			continue
		}
		ck := cachedKey{
			alg: entry.Alg,
			pub: pub,
		}
		if entry.Kid == "" {
			parsed.anon = append(parsed.anon, ck)
			continue
		}
		if _, dup := parsed.byKid[entry.Kid]; dup {
			slog.Warn("oidc: ignoring duplicate jwk kid", slog.String("kid", entry.Kid))
			continue
		}
		parsed.byKid[entry.Kid] = ck
	}
	if parsed.isEmpty() {
		return keySet{}, "", false, errors.New("jwks contained no supported signing keys")
	}
	return parsed, etag, false, nil
}

func parseJWKPublicKey(entry jwkEntry) (crypto.PublicKey, error) {
	switch entry.Kty {
	case "EC":
		if entry.Crv != "P-256" {
			return nil, fmt.Errorf("unsupported curve %q", entry.Crv)
		}
		xBytes, err := base64.RawURLEncoding.DecodeString(entry.X)
		if err != nil || len(xBytes) == 0 || len(xBytes) > p256CoordBytes {
			return nil, errors.New("invalid EC x coordinate")
		}
		yBytes, err := base64.RawURLEncoding.DecodeString(entry.Y)
		if err != nil || len(yBytes) == 0 || len(yBytes) > p256CoordBytes {
			return nil, errors.New("invalid EC y coordinate")
		}
		x := new(big.Int).SetBytes(xBytes)
		y := new(big.Int).SetBytes(yBytes)
		curve := elliptic.P256()
		if !curve.IsOnCurve(x, y) {
			return nil, errors.New("EC point not on P-256")
		}
		return &ecdsa.PublicKey{Curve: curve, X: x, Y: y}, nil

	case "RSA":
		nBytes, err := base64.RawURLEncoding.DecodeString(entry.N)
		if err != nil || len(nBytes) < 256 {
			return nil, errors.New("invalid RSA modulus")
		}
		eBytes, err := base64.RawURLEncoding.DecodeString(entry.E)
		if err != nil || len(eBytes) == 0 || len(eBytes) > 8 {
			return nil, errors.New("invalid RSA exponent")
		}
		eBig := new(big.Int).SetBytes(eBytes)
		if !eBig.IsInt64() {
			return nil, errors.New("RSA exponent overflow")
		}
		e := int(eBig.Int64())
		if e < 3 || e%2 == 0 {
			return nil, errors.New("invalid RSA exponent value")
		}
		return &rsa.PublicKey{
			N: new(big.Int).SetBytes(nBytes),
			E: e,
		}, nil

	default:
		return nil, fmt.Errorf("unsupported kty %q", entry.Kty)
	}
}

func verifySignature(alg string, pub crypto.PublicKey, signingInput, sig []byte) error {
	digest := sha256.Sum256(signingInput)
	switch alg {
	case "ES256":
		ecPub, ok := pub.(*ecdsa.PublicKey)
		if !ok {
			return errors.New("key is not ECDSA")
		}
		if len(sig) != p256CoordBytes*2 {
			return errors.New("invalid ES256 signature length")
		}
		r := new(big.Int).SetBytes(sig[:p256CoordBytes])
		s := new(big.Int).SetBytes(sig[p256CoordBytes:])
		if !ecdsa.Verify(ecPub, digest[:], r, s) {
			return errors.New("ES256 signature verification failed")
		}
		return nil

	case "RS256":
		rsaPub, ok := pub.(*rsa.PublicKey)
		if !ok {
			return errors.New("key is not RSA")
		}
		if err := rsa.VerifyPKCS1v15(rsaPub, crypto.SHA256, digest[:], sig); err != nil {
			return errors.New("RS256 signature verification failed")
		}
		return nil

	default:
		return fmt.Errorf("unsupported algorithm %q", alg)
	}
}
