package streamsource

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	streamTokenRefreshPath    = "/api/internal/stream-tokens/refresh"
	streamTokenRefreshSubject = "stream-token-refresh"
	tokenRefreshMargin        = 5 * time.Minute
	maxCachedStreamTokens     = 1024
	maxTokenResponseBytes     = 16 * 1024
	defaultTokenClientTimeout = 10 * time.Second
)

var (
	// ErrTokenClientUnconfigured indicates PublicBaseURL or signer is absent.
	ErrTokenClientUnconfigured = errors.New("streamsource: token client is not configured")
	// ErrTokenNotFound indicates no connected OAuth account exists for the requested broadcaster.
	ErrTokenNotFound = errors.New("streamsource: stream oauth account not found")
	// ErrTokenRevoked indicates the broadcaster's OAuth refresh token was revoked (HTTP 401).
	ErrTokenRevoked = errors.New("streamsource: stream oauth token revoked")
	// ErrTokenForbidden indicates cross-tenant owner mismatch or bot-auth rejection (HTTP 403).
	ErrTokenForbidden = errors.New("streamsource: stream token request forbidden")
)

// TokenClientConfig configures the Go -> Cloudflare Workers internal OAuth token refresh client (H4).
type TokenClientConfig struct {
	PublicBaseURL string
	Signer        BotRequestSigner
	HTTPClient    *http.Client
	Now           func() time.Time
}

// TokenClient fetches and short-term caches broadcaster OAuth access tokens via
// POST <PublicBaseURL>/api/internal/stream-tokens/refresh using body-bound ES256 JWTs (H4/H-2).
// Refresh tokens are never stored in Go memory or SQLite.
type TokenClient struct {
	endpoint   string
	signer     BotRequestSigner
	httpClient *http.Client
	nowFn      func() time.Time

	mu                sync.RWMutex
	cache             map[string]AccessToken
	invalidationEpoch map[string]uint64
	group             singleflight.Group
}

// NewTokenClient builds a TokenClient. Returns nil if PublicBaseURL or Signer is not configured.
func NewTokenClient(cfg TokenClientConfig) *TokenClient {
	base := strings.TrimRight(strings.TrimSpace(cfg.PublicBaseURL), "/")
	if base == "" || cfg.Signer == nil {
		return nil
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: defaultTokenClientTimeout}
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &TokenClient{
		endpoint:          base + streamTokenRefreshPath,
		signer:            cfg.Signer,
		httpClient:        client,
		nowFn:             nowFn,
		cache:             make(map[string]AccessToken),
		invalidationEpoch: make(map[string]uint64),
	}
}

type tokenRefreshRequest struct {
	Provider          string `json:"provider"`
	ProviderAccountID string `json:"provider_account_id,omitempty"`
	ExpectedUserID    string `json:"expected_user_id"`
	Force             bool   `json:"force"`
}

type tokenRefreshResponse struct {
	AccountID         string `json:"account_id"`
	Provider          string `json:"provider"`
	ProviderAccountID string `json:"provider_account_id"`
	AccessToken       string `json:"access_token"`
	ExpiresAt         int64  `json:"expires_at"`
	Scopes            string `json:"scopes"`
	TokenVersion      int    `json:"token_version"`
	Refreshed         bool   `json:"refreshed"`
}

func tokenCacheKey(provider, expectedUserID, providerAccountID string) string {
	return provider + ":" + expectedUserID + ":" + providerAccountID
}

// GetAccessToken returns a fresh access token scoped to (provider, expectedUserID, providerAccountID),
// cached until 5 minutes before expiry unless force=true. For Google/YouTube bindings, providerAccountID
// may be empty so Workers resolves the owning user's linked Google account via expected_user_id.
// Uses detached singleflight contexts so one caller's cancellation never breaks sibling callers (#5)
// and enforces owner binding (#1).
func (c *TokenClient) GetAccessToken(ctx context.Context, provider, providerAccountID, expectedUserID string, force bool) (AccessToken, error) {
	if c == nil || c.signer == nil || c.endpoint == "" {
		return AccessToken{}, ErrTokenClientUnconfigured
	}
	provider = strings.ToLower(strings.TrimSpace(provider))
	providerAccountID = strings.TrimSpace(providerAccountID)
	expectedUserID = strings.TrimSpace(expectedUserID)
	if (provider != "twitch" && provider != "google") || expectedUserID == "" {
		return AccessToken{}, errors.New("streamsource: invalid provider or expected_user_id")
	}
	if provider == "twitch" && providerAccountID == "" {
		return AccessToken{}, errors.New("streamsource: twitch requires provider_account_id")
	}

	cacheKey := tokenCacheKey(provider, expectedUserID, providerAccountID)
	now := c.nowFn().UTC()
	if !force {
		c.mu.RLock()
		cached, ok := c.cache[cacheKey]
		c.mu.RUnlock()
		if ok && cached.AccessToken != "" && cached.ExpiresAt.After(now.Add(tokenRefreshMargin)) {
			return cached, nil
		}
	}

	sfKey := cacheKey
	if force {
		sfKey += ":force"
	}
	ch := c.group.DoChan(sfKey, func() (any, error) {
		c.mu.RLock()
		epoch := c.invalidationEpoch[cacheKey]
		cached, ok := c.cache[cacheKey]
		c.mu.RUnlock()
		if !force && ok && cached.AccessToken != "" && cached.ExpiresAt.After(c.nowFn().UTC().Add(tokenRefreshMargin)) {
			return cached, nil
		}

		// Detached bounded context prevents one caller's cancellation from aborting shared flights (#5).
		fetchCtx, cancel := context.WithTimeout(context.Background(), defaultTokenClientTimeout)
		defer cancel()

		tok, fetchErr := c.fetchFromWorkers(fetchCtx, provider, providerAccountID, expectedUserID, force)
		if fetchErr != nil {
			if errors.Is(fetchErr, ErrTokenRevoked) || errors.Is(fetchErr, ErrTokenNotFound) {
				c.Invalidate(provider, providerAccountID, expectedUserID)
			}
			return AccessToken{}, fetchErr
		}
		c.storeCached(cacheKey, epoch, tok)
		return tok, nil
	})

	select {
	case <-ctx.Done():
		return AccessToken{}, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return AccessToken{}, res.Err
		}
		return res.Val.(AccessToken), nil
	}
}

// Invalidate drops any cached access token for (provider, expectedUserID, providerAccountID)
// and advances its invalidation epoch so older in-flight responses cannot resurrect revoked tokens (#5).
func (c *TokenClient) Invalidate(provider, providerAccountID, expectedUserID string) {
	if c == nil {
		return
	}
	key := tokenCacheKey(
		strings.ToLower(strings.TrimSpace(provider)),
		strings.TrimSpace(expectedUserID),
		strings.TrimSpace(providerAccountID),
	)
	c.mu.Lock()
	c.invalidationEpoch[key]++
	delete(c.cache, key)
	c.mu.Unlock()
}

func (c *TokenClient) storeCached(key string, startEpoch uint64, tok AccessToken) {
	now := c.nowFn().UTC()
	c.mu.Lock()
	defer c.mu.Unlock()
	// Refuse to write stale in-flight results if an invalidation happened mid-flight (#5).
	if c.invalidationEpoch[key] != startEpoch {
		return
	}
	if existing, ok := c.cache[key]; ok && existing.AccountID != "" && existing.AccountID == tok.AccountID && existing.TokenVersion > tok.TokenVersion {
		return
	}
	if len(c.cache) >= maxCachedStreamTokens {
		for k, entry := range c.cache {
			if !entry.ExpiresAt.After(now) {
				delete(c.cache, k)
			}
		}
		if len(c.cache) >= maxCachedStreamTokens {
			clear(c.cache)
		}
	}
	c.cache[key] = tok
}

func (c *TokenClient) fetchFromWorkers(ctx context.Context, provider, providerAccountID, expectedUserID string, force bool) (AccessToken, error) {
	bodyBytes, err := json.Marshal(tokenRefreshRequest{
		Provider:          provider,
		ProviderAccountID: providerAccountID,
		ExpectedUserID:    expectedUserID,
		Force:             force,
	})
	if err != nil {
		return AccessToken{}, fmt.Errorf("streamsource: marshal refresh request: %w", err)
	}
	sum := sha256.Sum256(bodyBytes)
	bodyHash := hex.EncodeToString(sum[:])

	jwtToken, err := c.signer.SignWithBodyHash(c.nowFn().UTC(), streamTokenRefreshSubject, bodyHash)
	if err != nil {
		return AccessToken{}, fmt.Errorf("streamsource: sign refresh jwt: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return AccessToken{}, fmt.Errorf("streamsource: build refresh request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+jwtToken)
	req.Header.Set("User-Agent", "voicett-bot/stream-token-refresh")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return AccessToken{}, fmt.Errorf("streamsource: refresh request failed: %w", err)
	}
	defer resp.Body.Close()

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponseBytes+1))
	if err != nil {
		return AccessToken{}, fmt.Errorf("streamsource: read refresh response: %w", err)
	}
	if len(rawResp) > maxTokenResponseBytes {
		return AccessToken{}, errors.New("streamsource: refresh response too large")
	}

	if resp.StatusCode == http.StatusNotFound {
		return AccessToken{}, ErrTokenNotFound
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return AccessToken{}, fmt.Errorf("%w: status 401", ErrTokenRevoked)
	}
	if resp.StatusCode == http.StatusForbidden {
		// Distinguish 403 (bot JWT skew/replay, WAF, or cross-tenant owner_mismatch) from OAuth revocation (#6).
		return AccessToken{}, fmt.Errorf("%w: status 403", ErrTokenForbidden)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Never embed raw response body into error messages in case upstream reflects sensitive fields.
		return AccessToken{}, fmt.Errorf("streamsource: token refresh returned HTTP %d", resp.StatusCode)
	}

	var parsed tokenRefreshResponse
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return AccessToken{}, fmt.Errorf("streamsource: decode refresh response: %w", err)
	}
	if strings.TrimSpace(parsed.AccessToken) == "" {
		return AccessToken{}, errors.New("streamsource: refresh response missing access_token")
	}

	resolvedProviderAccountID := strings.TrimSpace(parsed.ProviderAccountID)
	if resolvedProviderAccountID == "" {
		resolvedProviderAccountID = providerAccountID
	}

	return AccessToken{
		AccountID:         strings.TrimSpace(parsed.AccountID),
		Provider:          provider,
		ProviderAccountID: resolvedProviderAccountID,
		AccessToken:       strings.TrimSpace(parsed.AccessToken),
		ExpiresAt:         time.Unix(parsed.ExpiresAt, 0).UTC(),
		Scopes:            strings.TrimSpace(parsed.Scopes),
		TokenVersion:      parsed.TokenVersion,
		Refreshed:         parsed.Refreshed,
	}, nil
}
