package streamsource

import (
	"context"
	"time"
)

// SourceStatus reports privacy-safe runtime connectivity metadata for an active chat source.
// It must never contain viewer chat text, display names, or OAuth tokens.
type SourceStatus struct {
	Platform      string    `json:"platform"`
	ExternalID    string    `json:"external_id"`
	Connected     bool      `json:"connected"`
	LastEventAt   time.Time `json:"last_event_at,omitzero"`
	LastErrorCode string    `json:"last_error_code,omitempty"`
}

// ChatSource represents a background livestream chat ingestion adapter (Twitch EventSub, YouTube LiveChat).
type ChatSource interface {
	Start(ctx context.Context)
	Stop()
	Status() SourceStatus
}

// AccessToken holds a short-lived broadcaster OAuth access token obtained from Cloudflare Workers D1 CAS.
type AccessToken struct {
	AccountID         string
	Provider          string
	ProviderAccountID string
	AccessToken       string
	ExpiresAt         time.Time
	Scopes            string
	TokenVersion      int
	Refreshed         bool
}

// TokenProvider fetches fresh broadcaster OAuth access tokens on demand without persisting refresh tokens in Go (H4).
// expectedUserID binds every request to the owning workspace user_id so Workers rejects cross-tenant token fetches (#1).
type TokenProvider interface {
	GetAccessToken(ctx context.Context, provider, providerAccountID, expectedUserID string, force bool) (AccessToken, error)
}

// BotRequestSigner signs short-lived ES256 internal bot JWTs bound to the SHA-256 hex digest of the raw request body (H-2).
type BotRequestSigner interface {
	SignWithBodyHash(now time.Time, subject, bodySHA256Hex string) (string, error)
}
