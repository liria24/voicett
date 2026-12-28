package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

const (
	FeedbackCategoryBug     = "bug"
	FeedbackCategoryFeature = "feature"
	FeedbackCategoryOther   = "other"

	FeedbackStatusOpen     = "open"
	FeedbackStatusResolved = "resolved"

	MaxFeedbackMessageRunes = 2000
)

// FeedbackEntry represents one user-submitted feedback item persisted in voicett.db.
type FeedbackEntry struct {
	ID         int64
	Category   string
	Message    string
	Status     string
	GuildID    string
	GuildName  string
	UserID     string
	UserName   string
	CreatedAt  time.Time
	ResolvedAt *time.Time
}

// FeedbackCounts reports open, resolved, and total feedback counts.
type FeedbackCounts struct {
	Open     int `json:"open"`
	Resolved int `json:"resolved"`
	Total    int `json:"total"`
}

// NormalizeFeedbackCategory clamps category to one of bug, feature, or other.
func NormalizeFeedbackCategory(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case FeedbackCategoryBug:
		return FeedbackCategoryBug
	case FeedbackCategoryFeature:
		return FeedbackCategoryFeature
	default:
		return FeedbackCategoryOther
	}
}

// NormalizeFeedbackStatus validates a mutable feedback status (open or resolved).
func NormalizeFeedbackStatus(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case FeedbackStatusOpen:
		return FeedbackStatusOpen, true
	case FeedbackStatusResolved:
		return FeedbackStatusResolved, true
	default:
		return "", false
	}
}

// InsertFeedback persists a new user feedback submission.
func (s *Store) InsertFeedback(ctx context.Context, entry FeedbackEntry) (FeedbackEntry, error) {
	entry.Category = NormalizeFeedbackCategory(entry.Category)
	entry.Status = FeedbackStatusOpen
	entry.Message = strings.TrimSpace(entry.Message)
	entry.GuildID = strings.TrimSpace(entry.GuildID)
	entry.GuildName = strings.TrimSpace(entry.GuildName)
	entry.UserID = strings.TrimSpace(entry.UserID)
	entry.UserName = strings.TrimSpace(entry.UserName)
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now().UTC()
	} else {
		entry.CreatedAt = entry.CreatedAt.UTC()
	}

	var id int64
	err := withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		res, execErr := tx.ExecContext(ctx, `
			INSERT INTO feedback (category, message, status, guild_id, guild_name, user_id, user_name, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?);
		`, entry.Category, entry.Message, entry.Status, entry.GuildID, entry.GuildName, entry.UserID, entry.UserName, entry.CreatedAt.Unix())
		if execErr != nil {
			return fmt.Errorf("insert feedback: %w", execErr)
		}
		lastID, idErr := res.LastInsertId()
		if idErr != nil {
			return fmt.Errorf("feedback last insert id: %w", idErr)
		}
		id = lastID
		return nil
	})
	if err != nil {
		return FeedbackEntry{}, err
	}
	entry.ID = id
	return entry, nil
}

// CountFeedback returns open, resolved, and total feedback counts.
func (s *Store) CountFeedback(ctx context.Context) (FeedbackCounts, error) {
	rows, err := s.MainReader().QueryContext(ctx, `SELECT status, COUNT(*) FROM feedback GROUP BY status;`)
	if err != nil {
		return FeedbackCounts{}, fmt.Errorf("count feedback: %w", err)
	}
	defer rows.Close()

	var counts FeedbackCounts
	for rows.Next() {
		var status string
		var cnt int
		if err := rows.Scan(&status, &cnt); err != nil {
			return FeedbackCounts{}, fmt.Errorf("scan feedback count: %w", err)
		}
		switch status {
		case FeedbackStatusOpen:
			counts.Open = cnt
		case FeedbackStatusResolved:
			counts.Resolved = cnt
		}
		counts.Total += cnt
	}
	return counts, rows.Err()
}

const feedbackSelectCols = `id, category, message, status, guild_id, guild_name, user_id, user_name, created_at, resolved_at`

func scanFeedbackRow(scanner interface{ Scan(dest ...any) error }) (FeedbackEntry, error) {
	var (
		ent        FeedbackEntry
		createdSec int64
		resolved   sql.NullInt64
	)
	if err := scanner.Scan(
		&ent.ID,
		&ent.Category,
		&ent.Message,
		&ent.Status,
		&ent.GuildID,
		&ent.GuildName,
		&ent.UserID,
		&ent.UserName,
		&createdSec,
		&resolved,
	); err != nil {
		return FeedbackEntry{}, err
	}
	ent.CreatedAt = time.Unix(createdSec, 0).UTC()
	if resolved.Valid {
		t := time.Unix(resolved.Int64, 0).UTC()
		ent.ResolvedAt = &t
	}
	return ent, nil
}

// ListFeedback returns feedback items newest-first optionally filtered by status ("all", "open", "resolved").
func (s *Store) ListFeedback(ctx context.Context, statusFilter string, limit int) ([]FeedbackEntry, FeedbackCounts, error) {
	limit = clampListLimit(limit, 100, 200)

	counts, err := s.CountFeedback(ctx)
	if err != nil {
		return nil, FeedbackCounts{}, err
	}

	filter := strings.ToLower(strings.TrimSpace(statusFilter))
	var rows *sql.Rows
	if filter == FeedbackStatusOpen || filter == FeedbackStatusResolved {
		rows, err = s.MainReader().QueryContext(ctx, `
			SELECT `+feedbackSelectCols+`
			FROM feedback
			WHERE status = ?
			ORDER BY created_at DESC, id DESC
			LIMIT ?;
		`, filter, limit)
	} else {
		rows, err = s.MainReader().QueryContext(ctx, `
			SELECT `+feedbackSelectCols+`
			FROM feedback
			ORDER BY created_at DESC, id DESC
			LIMIT ?;
		`, limit)
	}
	if err != nil {
		return nil, FeedbackCounts{}, fmt.Errorf("list feedback: %w", err)
	}
	items, err := collectRows(rows, func(r *sql.Rows) (FeedbackEntry, error) {
		ent, scanErr := scanFeedbackRow(r)
		if scanErr != nil {
			return FeedbackEntry{}, fmt.Errorf("scan feedback row: %w", scanErr)
		}
		return ent, nil
	})
	if err != nil {
		return nil, FeedbackCounts{}, err
	}
	if items == nil {
		items = make([]FeedbackEntry, 0)
	}
	return items, counts, nil
}

// UpdateFeedbackStatus updates one feedback entry's status to open or resolved.
// Returns nil entry when no matching ID exists.
func (s *Store) UpdateFeedbackStatus(ctx context.Context, id int64, status string, now time.Time) (*FeedbackEntry, error) {
	normStatus, ok := NormalizeFeedbackStatus(status)
	if !ok {
		return nil, fmt.Errorf("invalid feedback status %q", status)
	}
	now = utcNow(now)

	var resolvedArg any
	if normStatus == FeedbackStatusResolved {
		resolvedArg = now.Unix()
	}

	var (
		ent   FeedbackEntry
		found bool
	)
	err := withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `
			UPDATE feedback
			SET status = ?, resolved_at = ?
			WHERE id = ?
			RETURNING `+feedbackSelectCols+`;
		`, normStatus, resolvedArg, id)
		scanned, scanErr := scanFeedbackRow(row)
		if scanErr == sql.ErrNoRows {
			return nil
		}
		if scanErr != nil {
			return fmt.Errorf("update feedback status: %w", scanErr)
		}
		ent = scanned
		found = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	return &ent, nil
}
