package oidc

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultAdminOIDCAudience is reserved exclusively for /v1/admin/* operator OIDC tokens.
	DefaultAdminOIDCAudience = "https://voicett-api.internal"
	// DefaultStudioOIDCAudience is the dedicated OIDC + delegation audience for /v1/studio/* endpoints (C4).
	DefaultStudioOIDCAudience = "https://voicett-studio.internal"
	// StudioDelegationIssuer identifies X-Voicett-Actor-Token JWTs minted by voicett-web Studio.
	StudioDelegationIssuer = "voicett-web-studio"
	// DefaultStudioDelegationKID is used when a single raw SPKI PEM public key is configured.
	DefaultStudioDelegationKID = "studio-v1"

	// MaxStudioDelegationTTL caps delegation JWT lifetime to 60 seconds (C4).
	MaxStudioDelegationTTL = 60 * time.Second
	// StudioDelegationClockSkew bounds allowed iat/exp clock drift between Cloudflare Workers and Railway.
	StudioDelegationClockSkew = 15 * time.Second

	minDelegationJTILen = 16
	maxDelegationJTILen = 128
	maxDelegationBytes  = 8192
	maxSeenDelegationID = 32768
)

var (
	// ErrReplayedToken indicates a valid delegation JWT whose jti was already consumed.
	ErrReplayedToken = fmt.Errorf("%w: replayed jti", ErrInvalidToken)
)

// StudioActorClaims holds verified claims from X-Voicett-Actor-Token minted by Cloudflare Workers (C4).
type StudioActorClaims struct {
	Kid         string
	Subject     string
	WorkspaceID string
	Scope       string
	JTI         string
	IssuedAt    time.Time
	Expires     time.Time
}

// HasScope reports whether the verified delegation token authorizes requiredScope.
// Scope syntax is space-delimited ("studio:read studio:write studio:token:rotate").
func (c StudioActorClaims) HasScope(requiredScope string) bool {
	req := strings.TrimSpace(requiredScope)
	if req == "" {
		return false
	}
	for tok := range strings.FieldsSeq(c.Scope) {
		if tok == req || tok == "studio:*" {
			return true
		}
		if req == "studio:read" && tok == "studio:write" {
			return true
		}
	}
	return false
}

// DelegationConfig configures cryptographic verification of short-lived ES256 Studio Delegation JWTs.
type DelegationConfig struct {
	Audience   string
	PublicKeys map[string]string // kid -> SPKI PEM (P-256)
	Now        func() time.Time
}

// DelegationVerifier verifies 60s ES256 Studio Delegation JWTs (X-Voicett-Actor-Token) with multi-kid
// key rotation and bounded in-memory jti replay protection (C4).
type DelegationVerifier struct {
	audience string
	keys     map[string]*ecdsa.PublicKey
	nowFn    func() time.Time

	jtiMu       sync.Mutex
	seenJTI     map[string]time.Time
	nextPruneAt time.Time
}

type delegationJWTClaims struct {
	Iss         string          `json:"iss"`
	Aud         json.RawMessage `json:"aud"`
	Sub         string          `json:"sub"`
	WorkspaceID string          `json:"workspace_id"`
	Scope       string          `json:"scope"`
	JTI         string          `json:"jti"`
	Iat         *int64          `json:"iat"`
	Exp         *int64          `json:"exp"`
}

// NormalizeAudience canonicalizes an OIDC/delegation audience for collision checks.
func NormalizeAudience(aud string) string {
	return strings.TrimRight(strings.TrimSpace(aud), "/")
}

// ParseDelegationPublicKeys parses STUDIO_DELEGATION_PUBLIC_KEYS from either:
//   - a JSON object mapping kid -> SPKI PEM string (for zero-downtime key rotation), or
//   - a single raw SPKI PEM public key (mapped to defaultKID, defaulting to "studio-v1").
func ParseDelegationPublicKeys(raw, defaultKID string) (map[string]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	if strings.HasPrefix(trimmed, "{") {
		var m map[string]string
		if err := json.Unmarshal([]byte(trimmed), &m); err != nil {
			return nil, fmt.Errorf("oidc: parse delegation public keys JSON: %w", err)
		}
		if len(m) == 0 {
			return nil, errors.New("oidc: delegation public keys JSON map is empty")
		}
		out := make(map[string]string, len(m))
		for k, v := range m {
			kid := strings.TrimSpace(k)
			pemStr := strings.TrimSpace(v)
			if kid == "" || pemStr == "" {
				return nil, errors.New("oidc: delegation public key entry has empty kid or PEM")
			}
			out[kid] = pemStr
		}
		return out, nil
	}
	kid := strings.TrimSpace(defaultKID)
	if kid == "" {
		kid = DefaultStudioDelegationKID
	}
	return map[string]string{kid: trimmed}, nil
}

func parseP256SPKIPublicKey(rawPEM string) (*ecdsa.PublicKey, error) {
	normalized := strings.ReplaceAll(strings.TrimSpace(rawPEM), `\n`, "\n")
	block, _ := pem.Decode([]byte(normalized))
	if block == nil {
		return nil, errors.New("not valid PEM")
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse SPKI public key: %w", err)
	}
	ecPub, ok := pub.(*ecdsa.PublicKey)
	if !ok || ecPub.Curve != elliptic.P256() {
		return nil, errors.New("public key must be ECDSA P-256")
	}
	return ecPub, nil
}

// NewDelegationVerifier validates cfg and constructs a multi-kid ES256 Studio Delegation JWT verifier.
func NewDelegationVerifier(cfg DelegationConfig) (*DelegationVerifier, error) {
	aud := strings.TrimSpace(cfg.Audience)
	if aud == "" {
		aud = DefaultStudioOIDCAudience
	}
	if NormalizeAudience(aud) == NormalizeAudience(DefaultAdminOIDCAudience) {
		return nil, errors.New("oidc: studio delegation audience must not collide with admin audience")
	}
	if len(cfg.PublicKeys) == 0 {
		return nil, errors.New("oidc: at least one studio delegation public key is required")
	}
	parsedKeys := make(map[string]*ecdsa.PublicKey, len(cfg.PublicKeys))
	for rawKid, rawPEM := range cfg.PublicKeys {
		kid := strings.TrimSpace(rawKid)
		if kid == "" {
			return nil, errors.New("oidc: delegation key id must not be empty")
		}
		pub, err := parseP256SPKIPublicKey(rawPEM)
		if err != nil {
			return nil, fmt.Errorf("oidc: delegation key %q: %w", kid, err)
		}
		parsedKeys[kid] = pub
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &DelegationVerifier{
		audience: aud,
		keys:     parsedKeys,
		nowFn:    nowFn,
		seenJTI:  make(map[string]time.Time),
	}, nil
}

// Audience returns the expected delegation audience.
func (v *DelegationVerifier) Audience() string {
	if v == nil {
		return ""
	}
	return v.audience
}

// Verify cryptographically verifies an ES256 Studio Delegation JWT and enforces single-use jti replay protection.
func (v *DelegationVerifier) Verify(rawToken string) (StudioActorClaims, error) {
	if v == nil {
		return StudioActorClaims{}, fmt.Errorf("%w: verifier not configured", ErrInvalidToken)
	}
	token := strings.TrimSpace(rawToken)
	if token == "" || len(token) > maxDelegationBytes {
		return StudioActorClaims{}, fmt.Errorf("%w: invalid delegation token length", ErrInvalidToken)
	}

	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return StudioActorClaims{}, fmt.Errorf("%w: expected 3 JWS segments", ErrInvalidToken)
	}

	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return StudioActorClaims{}, fmt.Errorf("%w: decode header", ErrInvalidToken)
	}
	var hdr jwtHeader
	if err := json.Unmarshal(headerBytes, &hdr); err != nil {
		return StudioActorClaims{}, fmt.Errorf("%w: unmarshal header", ErrInvalidToken)
	}
	if hdr.Alg != "ES256" {
		return StudioActorClaims{}, fmt.Errorf("%w: unsupported alg %q", ErrInvalidToken, hdr.Alg)
	}
	if hdr.Typ != "JWT" {
		return StudioActorClaims{}, fmt.Errorf("%w: unsupported typ %q", ErrInvalidToken, hdr.Typ)
	}
	kid := strings.TrimSpace(hdr.Kid)
	if kid == "" {
		return StudioActorClaims{}, fmt.Errorf("%w: missing kid", ErrInvalidToken)
	}
	pub, ok := v.keys[kid]
	if !ok {
		return StudioActorClaims{}, fmt.Errorf("%w: unknown kid %q", ErrKeyNotFound, kid)
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return StudioActorClaims{}, fmt.Errorf("%w: decode payload", ErrInvalidToken)
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sigBytes) != 2*p256CoordBytes {
		return StudioActorClaims{}, fmt.Errorf("%w: invalid ES256 signature encoding", ErrInvalidToken)
	}

	var c delegationJWTClaims
	if err := json.Unmarshal(payloadBytes, &c); err != nil {
		return StudioActorClaims{}, fmt.Errorf("%w: unmarshal claims", ErrInvalidToken)
	}
	if c.Iss != StudioDelegationIssuer {
		return StudioActorClaims{}, fmt.Errorf("%w: issuer mismatch", ErrInvalidClaims)
	}
	auds, err := parseAudiences(c.Aud)
	if err != nil || !slices.Contains(auds, v.audience) {
		return StudioActorClaims{}, fmt.Errorf("%w: audience mismatch", ErrInvalidClaims)
	}
	if c.Iat == nil || c.Exp == nil {
		return StudioActorClaims{}, fmt.Errorf("%w: missing iat or exp", ErrInvalidClaims)
	}
	iat := time.Unix(*c.Iat, 0).UTC()
	exp := time.Unix(*c.Exp, 0).UTC()
	if !exp.After(iat) || exp.Sub(iat) > MaxStudioDelegationTTL {
		return StudioActorClaims{}, fmt.Errorf("%w: invalid delegation ttl", ErrInvalidClaims)
	}

	now := v.nowFn().UTC()
	if !exp.After(now.Add(-StudioDelegationClockSkew)) {
		return StudioActorClaims{}, fmt.Errorf("%w: delegation token expired", ErrInvalidClaims)
	}
	if iat.After(now.Add(StudioDelegationClockSkew)) {
		return StudioActorClaims{}, fmt.Errorf("%w: delegation token issued in future", ErrInvalidClaims)
	}

	sub := strings.TrimSpace(c.Sub)
	scope := strings.TrimSpace(c.Scope)
	jti := strings.TrimSpace(c.JTI)
	if sub == "" || scope == "" || len(jti) < minDelegationJTILen || len(jti) > maxDelegationJTILen {
		return StudioActorClaims{}, fmt.Errorf("%w: missing required actor claims", ErrInvalidClaims)
	}

	// Verify ECDSA P-256 signature BEFORE mutating the jti replay cache so forged tokens cannot pollute state.
	signingInput := parts[0] + "." + parts[1]
	digest := sha256.Sum256([]byte(signingInput))
	r := new(big.Int).SetBytes(sigBytes[:p256CoordBytes])
	s := new(big.Int).SetBytes(sigBytes[p256CoordBytes:])
	if !ecdsa.Verify(pub, digest[:], r, s) {
		return StudioActorClaims{}, fmt.Errorf("%w: signature verification failed", ErrInvalidToken)
	}

	if err := v.recordJTI(jti, now, exp.Add(StudioDelegationClockSkew)); err != nil {
		return StudioActorClaims{}, err
	}

	return StudioActorClaims{
		Kid:         kid,
		Subject:     sub,
		WorkspaceID: strings.TrimSpace(c.WorkspaceID),
		Scope:       scope,
		JTI:         jti,
		IssuedAt:    iat,
		Expires:     exp,
	}, nil
}

func (v *DelegationVerifier) recordJTI(jti string, now, retainUntil time.Time) error {
	v.jtiMu.Lock()
	defer v.jtiMu.Unlock()

	if existingExp, seen := v.seenJTI[jti]; seen && existingExp.After(now) {
		return ErrReplayedToken
	}
	if (len(v.seenJTI) >= 256 && !now.Before(v.nextPruneAt)) || len(v.seenJTI) >= maxSeenDelegationID {
		for k, expAt := range v.seenJTI {
			if !expAt.After(now) {
				delete(v.seenJTI, k)
			}
		}
		v.nextPruneAt = now.Add(10 * time.Second)
	}
	if len(v.seenJTI) >= maxSeenDelegationID {
		// Fail closed if cache remains saturated after pruning expired entries.
		return fmt.Errorf("%w: replay cache saturated", ErrInvalidToken)
	}
	v.seenJTI[jti] = retainUntil
	return nil
}
