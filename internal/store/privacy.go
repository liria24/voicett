package store

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

const (
	SubjectTypeDiscordGuild  = "discord_guild"
	SubjectTypeDiscordUser   = "discord_user"
	SubjectTypeStreamAccount = "stream_account"
	SubjectTypeStreamSource  = "stream_source"
	SubjectTypeStreamViewer  = "stream_viewer"

	privacyMetaKeyHMACSecret = "hmac_secret"
	privacyHMACKeyMinBytes   = 32
	pseudonymHexLen          = 16
)

var (
	pseudonymousKeyRe = regexp.MustCompile(`^(dg|du|sa|sc|sv)_([0-9a-f]{16})$`)
	rawSubjectIDRe    = regexp.MustCompile(`^[A-Za-z0-9._:@-]{1,128}$`)
)

// SubjectTypePrefix returns the canonical pseudonymous prefix for a target type.
func SubjectTypePrefix(targetType string) (string, bool) {
	switch targetType {
	case SubjectTypeDiscordGuild:
		return "dg_", true
	case SubjectTypeDiscordUser:
		return "du_", true
	case SubjectTypeStreamAccount:
		return "sa_", true
	case SubjectTypeStreamSource:
		return "sc_", true
	case SubjectTypeStreamViewer:
		return "sv_", true
	default:
		return "", false
	}
}

// ParsePseudonymousKey validates a pseudonymous key and infers its target type.
func ParsePseudonymousKey(raw string) (targetType string, normalized string, ok bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	m := pseudonymousKeyRe.FindStringSubmatch(s)
	if len(m) != 3 {
		return "", "", false
	}
	switch m[1] {
	case "dg":
		return SubjectTypeDiscordGuild, s, true
	case "du":
		return SubjectTypeDiscordUser, s, true
	case "sa":
		return SubjectTypeStreamAccount, s, true
	case "sc":
		return SubjectTypeStreamSource, s, true
	case "sv":
		return SubjectTypeStreamViewer, s, true
	default:
		return "", "", false
	}
}

// IsPseudonymousKey reports whether raw is a validly formatted pseudonymous key for targetType.
func IsPseudonymousKey(targetType, raw string) bool {
	parsedType, _, ok := ParsePseudonymousKey(raw)
	return ok && parsedType == targetType
}

// NormalizeStreamSubject builds the canonical platform-prefixed subject string for stream_source / stream_viewer.
func NormalizeStreamSubject(platform, externalID string) (string, error) {
	p := strings.ToLower(strings.TrimSpace(platform))
	ext := strings.TrimSpace(externalID)
	if p == "" {
		if idx := strings.IndexByte(ext, ':'); idx > 0 {
			p = strings.ToLower(strings.TrimSpace(ext[:idx]))
			ext = strings.TrimSpace(ext[idx+1:])
		}
	} else if idx := strings.IndexByte(ext, ':'); idx > 0 {
		prefix := strings.ToLower(strings.TrimSpace(ext[:idx]))
		if prefix != p {
			return "", fmt.Errorf("external identifier platform prefix %q conflicts with platform %q", prefix, p)
		}
		ext = strings.TrimSpace(ext[idx+1:])
	}
	switch p {
	case "twitch", "youtube":
	default:
		return "", fmt.Errorf("platform must be twitch or youtube")
	}
	if strings.ContainsRune(ext, ':') || !rawSubjectIDRe.MatchString(ext) {
		return "", fmt.Errorf("invalid external identifier")
	}
	return p + ":" + ext, nil
}

// ValidateRawSubjectID checks whether a manually supplied raw identifier is safe to hash.
func ValidateRawSubjectID(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if !rawSubjectIDRe.MatchString(trimmed) {
		return "", fmt.Errorf("invalid raw subject id")
	}
	return trimmed, nil
}

// PrivacyHasher derives stable, one-way, domain-separated pseudonymous keys via HMAC-SHA256.
type PrivacyHasher struct {
	secret []byte
}

// NewPrivacyHasher constructs a PrivacyHasher from at least 32 raw secret bytes.
func NewPrivacyHasher(secret []byte) (*PrivacyHasher, error) {
	if len(secret) < privacyHMACKeyMinBytes {
		return nil, fmt.Errorf("privacy hmac key must be at least %d bytes", privacyHMACKeyMinBytes)
	}
	cp := make([]byte, len(secret))
	copy(cp, secret)
	return &PrivacyHasher{secret: cp}, nil
}

// NewPrivacyHasherFromHex constructs a PrivacyHasher from a hex-encoded secret string.
func NewPrivacyHasherFromHex(hexSecret string) (*PrivacyHasher, error) {
	trimmed := strings.TrimSpace(hexSecret)
	if trimmed == "" {
		return nil, errors.New("privacy hmac key is empty")
	}
	raw, err := hex.DecodeString(trimmed)
	if err != nil {
		return nil, fmt.Errorf("decode privacy hmac key hex: %w", err)
	}
	return NewPrivacyHasher(raw)
}

// Hash derives a stable pseudonymous key (`<prefix><16hex>`) for (targetType, rawID).
// Returns empty string when rawID is blank or targetType is unknown.
func (h *PrivacyHasher) Hash(targetType, rawID string) string {
	if h == nil || len(h.secret) == 0 {
		return ""
	}
	prefix, ok := SubjectTypePrefix(targetType)
	if !ok {
		return ""
	}
	trimmed := strings.TrimSpace(rawID)
	if trimmed == "" {
		return ""
	}
	mac := hmac.New(sha256.New, h.secret)
	mac.Write([]byte("voicett:v1:"))
	mac.Write([]byte(targetType))
	mac.Write([]byte{':'})
	mac.Write([]byte(trimmed))
	sum := mac.Sum(nil)
	return prefix + hex.EncodeToString(sum[:pseudonymHexLen/2])
}

// HashStreamSubject normalizes (platform, externalID) and hashes it under targetType
// (SubjectTypeStreamSource or SubjectTypeStreamViewer).
func (h *PrivacyHasher) HashStreamSubject(targetType, platform, externalID string) string {
	canonical, err := NormalizeStreamSubject(platform, externalID)
	if err != nil {
		return ""
	}
	return h.Hash(targetType, canonical)
}

// GetOrCreatePrivacyHMACKey loads the persistent 32-byte HMAC secret from privacy_meta,
// generating and saving a cryptographically random key on first boot.
func (s *Store) GetOrCreatePrivacyHMACKey(ctx context.Context, now time.Time) ([]byte, error) {
	if s == nil {
		return nil, errors.New("store is nil")
	}
	readKey := func(q interface {
		QueryRowContext(context.Context, string, ...any) *sql.Row
	}) ([]byte, bool, error) {
		var hexVal string
		err := q.QueryRowContext(ctx, `SELECT value FROM privacy_meta WHERE key = ?;`, privacyMetaKeyHMACSecret).Scan(&hexVal)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, fmt.Errorf("read privacy_meta: %w", err)
		}
		raw, decErr := hex.DecodeString(strings.TrimSpace(hexVal))
		if decErr != nil || len(raw) < privacyHMACKeyMinBytes {
			return nil, false, fmt.Errorf("corrupt privacy_meta hmac_secret")
		}
		return raw, true, nil
	}

	if existing, found, err := readKey(s.MainReader()); err != nil {
		return nil, err
	} else if found {
		return existing, nil
	}

	now = utcNow(now)
	var result []byte
	err := withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		if existing, found, rErr := readKey(tx); rErr != nil {
			return rErr
		} else if found {
			result = existing
			return nil
		}
		secret := make([]byte, privacyHMACKeyMinBytes)
		if _, rErr := rand.Read(secret); rErr != nil {
			return fmt.Errorf("generate privacy hmac secret: %w", rErr)
		}
		if _, execErr := tx.ExecContext(ctx, `
			INSERT INTO privacy_meta (key, value, updated_at)
			VALUES (?, ?, ?);
		`, privacyMetaKeyHMACSecret, hex.EncodeToString(secret), now.Unix()); execErr != nil {
			return fmt.Errorf("persist privacy hmac secret: %w", execErr)
		}
		result = secret
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
