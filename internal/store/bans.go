package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	BanScopeAll      = "all"
	BanScopeFeedback = "feedback"
	BanScopeTTS      = "tts"

	MaxBanReasonRunes = 300
)

// ModerationBan represents one pseudonymized abuse-prevention ban entry stored in voicett.db.
// SubjectHash is always a keyed HMAC pseudonymous key (never a raw platform ID).
type ModerationBan struct {
	ID          int64
	TargetType  string
	SubjectHash string
	Scope       string
	Reason      string
	CreatedBy   string
	CreatedAt   time.Time
	ExpiresAt   *time.Time
}

// WorkspaceOwnerRef pairs a workspace ID with its owner account ID for ban teardown.
type WorkspaceOwnerRef struct {
	WorkspaceID    string
	OwnerAccountID string
}

// NormalizeBanTargetType validates a ban target type.
func NormalizeBanTargetType(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case SubjectTypeDiscordGuild:
		return SubjectTypeDiscordGuild, true
	case SubjectTypeDiscordUser:
		return SubjectTypeDiscordUser, true
	case SubjectTypeStreamAccount:
		return SubjectTypeStreamAccount, true
	case SubjectTypeStreamSource:
		return SubjectTypeStreamSource, true
	case SubjectTypeStreamViewer:
		return SubjectTypeStreamViewer, true
	default:
		return "", false
	}
}

// NormalizeBanScope validates and defaults a ban scope for the given target type.
func NormalizeBanScope(targetType, raw string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		s = BanScopeAll
	}
	switch targetType {
	case SubjectTypeDiscordGuild, SubjectTypeDiscordUser:
		switch s {
		case BanScopeAll, BanScopeFeedback, BanScopeTTS:
			return s, true
		}
	case SubjectTypeStreamAccount, SubjectTypeStreamSource:
		if s == BanScopeAll {
			return s, true
		}
	case SubjectTypeStreamViewer:
		if s == BanScopeAll || s == BanScopeTTS {
			return s, true
		}
	}
	return "", false
}

const moderationBanSelectCols = `id, target_type, subject_hash, scope, reason, created_by, created_at, expires_at`

func scanModerationBanRow(scanner interface{ Scan(dest ...any) error }) (ModerationBan, error) {
	var (
		ent        ModerationBan
		createdSec int64
		expiresSec sql.NullInt64
	)
	if err := scanner.Scan(
		&ent.ID,
		&ent.TargetType,
		&ent.SubjectHash,
		&ent.Scope,
		&ent.Reason,
		&ent.CreatedBy,
		&createdSec,
		&expiresSec,
	); err != nil {
		return ModerationBan{}, err
	}
	ent.CreatedAt = time.Unix(createdSec, 0).UTC()
	if expiresSec.Valid {
		t := time.Unix(expiresSec.Int64, 0).UTC()
		ent.ExpiresAt = &t
	}
	return ent, nil
}

// UpsertModerationBan creates or updates a ban keyed by (target_type, subject_hash, scope).
func (s *Store) UpsertModerationBan(ctx context.Context, ban ModerationBan) (ModerationBan, error) {
	targetType, ok := NormalizeBanTargetType(ban.TargetType)
	if !ok {
		return ModerationBan{}, fmt.Errorf("invalid ban target_type %q", ban.TargetType)
	}
	scope, ok := NormalizeBanScope(targetType, ban.Scope)
	if !ok {
		return ModerationBan{}, fmt.Errorf("invalid ban scope %q for target_type %q", ban.Scope, targetType)
	}
	subjectHash := strings.ToLower(strings.TrimSpace(ban.SubjectHash))
	if !IsPseudonymousKey(targetType, subjectHash) {
		return ModerationBan{}, fmt.Errorf("subject_hash must be a valid pseudonymous key for %s", targetType)
	}
	reason := strings.TrimSpace(ban.Reason)
	if utf8.RuneCountInString(reason) > MaxBanReasonRunes {
		reason = string([]rune(reason)[:MaxBanReasonRunes])
	}
	createdBy := strings.TrimSpace(ban.CreatedBy)
	if utf8.RuneCountInString(createdBy) > 64 {
		createdBy = string([]rune(createdBy)[:64])
	}
	createdAt := utcNow(ban.CreatedAt)

	var expiresArg any
	if ban.ExpiresAt != nil && !ban.ExpiresAt.IsZero() {
		expiresArg = ban.ExpiresAt.UTC().Unix()
	}

	var saved ModerationBan
	err := withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `
			INSERT INTO moderation_bans (target_type, subject_hash, scope, reason, created_by, created_at, expires_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(target_type, subject_hash, scope) DO UPDATE SET
				reason = excluded.reason,
				created_by = excluded.created_by,
				created_at = excluded.created_at,
				expires_at = excluded.expires_at
			RETURNING `+moderationBanSelectCols+`;
		`, targetType, subjectHash, scope, reason, createdBy, createdAt.Unix(), expiresArg)
		scanned, scanErr := scanModerationBanRow(row)
		if scanErr != nil {
			return fmt.Errorf("upsert moderation ban: %w", scanErr)
		}
		saved = scanned
		return nil
	})
	if err != nil {
		return ModerationBan{}, err
	}
	return saved, nil
}

// ListModerationBans returns moderation bans newest-first, optionally filtered by target_type
// and optionally excluding expired entries as of now.
func (s *Store) ListModerationBans(ctx context.Context, targetType string, includeExpired bool, now time.Time) ([]ModerationBan, error) {
	now = utcNow(now)
	var (
		clauses []string
		args    []any
	)
	if trimmed := strings.ToLower(strings.TrimSpace(targetType)); trimmed != "" && trimmed != "all" {
		norm, ok := NormalizeBanTargetType(trimmed)
		if !ok {
			return nil, fmt.Errorf("invalid ban target_type filter %q", targetType)
		}
		clauses = append(clauses, "target_type = ?")
		args = append(args, norm)
	}
	if !includeExpired {
		clauses = append(clauses, "(expires_at IS NULL OR expires_at > ?)")
		args = append(args, now.Unix())
	}

	query := `SELECT ` + moderationBanSelectCols + ` FROM moderation_bans`
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	query += ` ORDER BY created_at DESC, id DESC LIMIT 500;`

	rows, err := s.MainReader().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list moderation bans: %w", err)
	}
	items, err := collectRows(rows, func(r *sql.Rows) (ModerationBan, error) {
		ent, scanErr := scanModerationBanRow(r)
		if scanErr != nil {
			return ModerationBan{}, fmt.Errorf("scan moderation ban: %w", scanErr)
		}
		return ent, nil
	})
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = make([]ModerationBan, 0)
	}
	return items, nil
}

// ListActiveModerationBans returns ALL non-expired moderation bans without an admin-UI row cap
// so in-memory enforcement snapshots never silently drop active bans beyond 500 rows.
func (s *Store) ListActiveModerationBans(ctx context.Context, now time.Time) ([]ModerationBan, error) {
	now = utcNow(now)
	rows, err := s.MainReader().QueryContext(ctx, `
		SELECT `+moderationBanSelectCols+`
		FROM moderation_bans
		WHERE expires_at IS NULL OR expires_at > ?
		ORDER BY id ASC;
	`, now.Unix())
	if err != nil {
		return nil, fmt.Errorf("list active moderation bans: %w", err)
	}
	items, err := collectRows(rows, func(r *sql.Rows) (ModerationBan, error) {
		ent, scanErr := scanModerationBanRow(r)
		if scanErr != nil {
			return ModerationBan{}, fmt.Errorf("scan active moderation ban: %w", scanErr)
		}
		return ent, nil
	})
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = make([]ModerationBan, 0)
	}
	return items, nil
}

// DeleteModerationBan deletes one ban entry by ID. Returns true when a row was deleted.
func (s *Store) DeleteModerationBan(ctx context.Context, id int64) (bool, error) {
	if id <= 0 {
		return false, nil
	}
	var affected int64
	err := withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		res, execErr := tx.ExecContext(ctx, `DELETE FROM moderation_bans WHERE id = ?;`, id)
		if execErr != nil {
			return fmt.Errorf("delete moderation ban: %w", execErr)
		}
		n, nErr := res.RowsAffected()
		if nErr != nil {
			return nErr
		}
		affected = n
		return nil
	})
	if err != nil {
		return false, err
	}
	return affected > 0, nil
}

// PruneExpiredModerationBans deletes moderation_bans entries whose expires_at <= now.
func (s *Store) PruneExpiredModerationBans(ctx context.Context, now time.Time) (int64, error) {
	now = utcNow(now)
	var affected int64
	err := withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		res, execErr := tx.ExecContext(ctx, `
			DELETE FROM moderation_bans
			WHERE expires_at IS NOT NULL AND expires_at <= ?;
		`, now.Unix())
		if execErr != nil {
			return fmt.Errorf("prune expired moderation bans: %w", execErr)
		}
		n, nErr := res.RowsAffected()
		if nErr != nil {
			return nErr
		}
		affected = n
		return nil
	})
	if err != nil {
		return 0, err
	}
	return affected, nil
}

// EarliestExpiringBanTime returns the earliest expires_at among expiring bans, if any exist.
func (s *Store) EarliestExpiringBanTime(ctx context.Context) (time.Time, bool, error) {
	var minSec sql.NullInt64
	err := s.MainReader().QueryRowContext(ctx, `
		SELECT MIN(expires_at) FROM moderation_bans WHERE expires_at IS NOT NULL;
	`).Scan(&minSec)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, fmt.Errorf("earliest expiring ban time: %w", err)
	}
	if !minSec.Valid {
		return time.Time{}, false, nil
	}
	return time.Unix(minSec.Int64, 0).UTC(), true, nil
}

// ListAllWorkspaceOwners returns workspace IDs and owner account IDs so an admin stream_account ban
// can tear down live OBS sessions and chat sources without storing raw account IDs in moderation_bans.
func (s *Store) ListAllWorkspaceOwners(ctx context.Context) ([]WorkspaceOwnerRef, error) {
	rows, err := s.MainReader().QueryContext(ctx, `
		SELECT workspace_id, owner_account_id
		FROM workspaces
		WHERE owner_account_id != '';
	`)
	if err != nil {
		return nil, fmt.Errorf("list workspace owners: %w", err)
	}
	return collectRows(rows, func(r *sql.Rows) (WorkspaceOwnerRef, error) {
		var ref WorkspaceOwnerRef
		if scanErr := r.Scan(&ref.WorkspaceID, &ref.OwnerAccountID); scanErr != nil {
			return WorkspaceOwnerRef{}, scanErr
		}
		return ref, nil
	})
}
