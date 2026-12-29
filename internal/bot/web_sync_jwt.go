package bot

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

const (
	webSyncJWTIssuer   = "voicett-bot"
	webSyncJWTAudience = "voicett-web-sync"
	webSyncJWTSubject  = "changelog-post-publish"
	webSyncJWTTTL      = 60 * time.Second
)

type es256SyncSigner struct {
	key *ecdsa.PrivateKey
}

func newES256SyncSigner(rawPEM string) (*es256SyncSigner, error) {
	trimmed := strings.TrimSpace(rawPEM)
	if trimmed == "" {
		return nil, nil
	}
	// Support env-escaped PEM strings containing literal "\n".
	normalized := strings.ReplaceAll(trimmed, `\n`, "\n")
	block, _ := pem.Decode([]byte(normalized))
	if block == nil {
		return nil, errors.New("WEB_SYNC_SIGNING_PRIVATE_KEY is not valid PEM")
	}

	var ecKey *ecdsa.PrivateKey
	if parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		var ok bool
		ecKey, ok = parsed.(*ecdsa.PrivateKey)
		if !ok {
			return nil, errors.New("WEB_SYNC_SIGNING_PRIVATE_KEY must be an ECDSA P-256 key")
		}
	} else if parsedEC, ecErr := x509.ParseECPrivateKey(block.Bytes); ecErr == nil {
		ecKey = parsedEC
	} else {
		return nil, fmt.Errorf("parse WEB_SYNC_SIGNING_PRIVATE_KEY: %w", err)
	}
	if ecKey.Curve != elliptic.P256() {
		return nil, errors.New("WEB_SYNC_SIGNING_PRIVATE_KEY must use P-256 curve for ES256")
	}
	return &es256SyncSigner{key: ecKey}, nil
}

func (s *es256SyncSigner) Sign(now time.Time, subject string) (string, error) {
	return s.SignWithBodyHash(now, subject, "")
}

// SignWithBodyHash signs a 60s ES256 bot-to-Web JWT optionally bound to the SHA-256 hex digest
// of the exact raw request body via the `bh` claim (H-2).
func (s *es256SyncSigner) SignWithBodyHash(now time.Time, subject, bodySHA256Hex string) (string, error) {
	if s == nil || s.key == nil {
		return "", errors.New("sync signer not configured")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if strings.TrimSpace(subject) == "" {
		subject = webSyncJWTSubject
	}

	var jtiBytes [16]byte
	if _, err := rand.Read(jtiBytes[:]); err != nil {
		return "", fmt.Errorf("generate jti: %w", err)
	}

	headerBytes, err := json.Marshal(struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
	}{Alg: "ES256", Typ: "JWT"})
	if err != nil {
		return "", err
	}
	claimsBytes, err := json.Marshal(struct {
		Iss string `json:"iss"`
		Aud string `json:"aud"`
		Sub string `json:"sub"`
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
		Jti string `json:"jti"`
		BH  string `json:"bh,omitempty"`
	}{
		Iss: webSyncJWTIssuer,
		Aud: webSyncJWTAudience,
		Sub: subject,
		Iat: now.Unix(),
		Exp: now.Add(webSyncJWTTTL).Unix(),
		Jti: hex.EncodeToString(jtiBytes[:]),
		BH:  strings.TrimSpace(bodySHA256Hex),
	})
	if err != nil {
		return "", err
	}

	signingInput := base64.RawURLEncoding.EncodeToString(headerBytes) + "." +
		base64.RawURLEncoding.EncodeToString(claimsBytes)

	digest := sha256.Sum256([]byte(signingInput))
	r, sigS, err := ecdsa.Sign(rand.Reader, s.key, digest[:])
	if err != nil {
		return "", fmt.Errorf("sign es256 jwt: %w", err)
	}

	// RFC 7515 ES256 signature is fixed-width 32-byte R || 32-byte S (big-endian).
	var rawSig [64]byte
	r.FillBytes(rawSig[:32])
	sigS.FillBytes(rawSig[32:])

	return signingInput + "." + base64.RawURLEncoding.EncodeToString(rawSig[:]), nil
}

func (b *Bot) webPostPublishEndpointURL() string {
	return b.publicURLWithPath("/api/internal/changelog/post-publish")
}

type webPostPublishRequest struct {
	EntryID     int64  `json:"entry_id"`
	Version     string `json:"version"`
	TriggeredBy string `json:"triggered_by"`
}

type webPostPublishResult struct {
	OK               bool
	GitHubReleaseURL string
	Warning          string
}

func (b *Bot) notifyWebPostPublish(ctx context.Context, entryID int64, version, triggeredBy string) webPostPublishResult {
	endpoint := b.webPostPublishEndpointURL()
	if endpoint == "" {
		return webPostPublishResult{Warning: "PUBLIC_BASE_URL is not configured; skipped Web/GitHub post-publish sync"}
	}
	if b.webSyncSigner == nil {
		return webPostPublishResult{Warning: "WEB_SYNC_SIGNING_PRIVATE_KEY is not configured; use Resync external in admin console"}
	}
	token, err := b.webSyncSigner.Sign(b.nowFn().UTC(), webSyncJWTSubject)
	if err != nil {
		b.logger.Warn("failed to sign post-publish sync jwt", slog.Any("err", err))
		return webPostPublishResult{Warning: "failed to sign Web sync token"}
	}
	payload, err := json.Marshal(webPostPublishRequest{
		EntryID:     entryID,
		Version:     version,
		TriggeredBy: triggeredBy,
	})
	if err != nil {
		return webPostPublishResult{Warning: "failed to encode Web sync request"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return webPostPublishResult{Warning: "failed to build Web sync request"}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", "voicett-bot/post-publish-sync")

	client := b.webSyncHTTP
	if client == nil {
		client = &http.Client{Timeout: 12 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		b.logger.Warn("web post-publish sync request failed", slog.String("version", version), slog.Any("err", err))
		return webPostPublishResult{Warning: "Web/GitHub post-publish sync request failed; retry via Resync external"}
	}
	defer resp.Body.Close()
	rawBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b.logger.Warn("web post-publish sync rejected",
			slog.String("version", version),
			slog.Int("status", resp.StatusCode),
			slog.String("body", strings.TrimSpace(string(rawBody))),
		)
		return webPostPublishResult{
			Warning: fmt.Sprintf("Web/GitHub post-publish sync returned HTTP %d; retry via Resync external", resp.StatusCode),
		}
	}
	var parsed struct {
		GitHubReleaseURL string `json:"github_release_url"`
		Warning          string `json:"warning"`
	}
	_ = json.Unmarshal(rawBody, &parsed)
	return webPostPublishResult{
		OK:               true,
		GitHubReleaseURL: strings.TrimSpace(parsed.GitHubReleaseURL),
		Warning:          strings.TrimSpace(parsed.Warning),
	}
}
