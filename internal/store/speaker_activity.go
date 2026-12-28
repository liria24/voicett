package store

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
	"time"
)

// UserTTSActivity stores privacy-safe, per-guild speaker usage scores for predictive prewarming.
// Utterance contents are never stored.
type UserTTSActivity struct {
	GuildID        string
	UserID         string
	EWMAScore      float64
	UtteranceCount int64
	LastUsedAt     time.Time
}

// ListGuildUserTTSActivity returns the most recently active TTS users in guildID (up to limit).
func (s *Store) ListGuildUserTTSActivity(ctx context.Context, guildID string, limit int) ([]UserTTSActivity, error) {
	gid := strings.TrimSpace(guildID)
	if gid == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 64
	}
	if limit > 256 {
		limit = 256
	}
	rows, err := s.MainReader().QueryContext(ctx, `SELECT
		guild_id, user_id, ewma_score, utterance_count, last_used_at
		FROM user_tts_activity
		WHERE guild_id = ?
		ORDER BY last_used_at DESC, ewma_score DESC
		LIMIT ?;`, gid, limit)
	if err != nil {
		return nil, fmt.Errorf("list guild user tts activity: %w", err)
	}
	return collectRows(rows, func(rs *sql.Rows) (UserTTSActivity, error) {
		var (
			r          UserTTSActivity
			lastUsedAt int64
		)
		if err := rs.Scan(&r.GuildID, &r.UserID, &r.EWMAScore, &r.UtteranceCount, &lastUsedAt); err != nil {
			return UserTTSActivity{}, err
		}
		if lastUsedAt > 0 {
			r.LastUsedAt = time.Unix(lastUsedAt, 0).UTC()
		}
		return r, nil
	})
}

// UpsertUserTTSActivity persists batched dirty speaker activity scores inside a single transaction.
func (s *Store) UpsertUserTTSActivity(ctx context.Context, rows []UserTTSActivity) error {
	if len(rows) == 0 {
		return nil
	}
	return withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		const stmt = `INSERT INTO user_tts_activity (
			guild_id, user_id, ewma_score, utterance_count, last_used_at
		) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(guild_id, user_id) DO UPDATE SET
			ewma_score = CASE
				WHEN excluded.last_used_at >= user_tts_activity.last_used_at THEN excluded.ewma_score
				ELSE user_tts_activity.ewma_score
			END,
			utterance_count = MAX(user_tts_activity.utterance_count, excluded.utterance_count),
			last_used_at = MAX(user_tts_activity.last_used_at, excluded.last_used_at);`
		for _, r := range rows {
			gid := strings.TrimSpace(r.GuildID)
			uid := strings.TrimSpace(r.UserID)
			if gid == "" || uid == "" {
				continue
			}
			score := r.EWMAScore
			if math.IsNaN(score) || math.IsInf(score, 0) || score < 0 {
				score = 0
			}
			count := max(int64(0), r.UtteranceCount)
			ts := r.LastUsedAt.UTC().Unix()
			if ts < 0 {
				ts = 0
			}
			if _, err := tx.ExecContext(ctx, stmt, gid, uid, score, count, ts); err != nil {
				return fmt.Errorf("upsert user tts activity: %w", err)
			}
		}
		return nil
	})
}

// DeleteGuildUserTTSActivity removes all persisted speaker activity rows for guildID.
func (s *Store) DeleteGuildUserTTSActivity(ctx context.Context, guildID string) error {
	gid := strings.TrimSpace(guildID)
	if gid == "" {
		return nil
	}
	return withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM user_tts_activity WHERE guild_id = ?;`, gid)
		if err != nil {
			return fmt.Errorf("delete guild user tts activity: %w", err)
		}
		return nil
	})
}

// PruneUserTTSActivity removes stale speaker activity entries older than cutoff.
func (s *Store) PruneUserTTSActivity(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.MainWriter().ExecContext(ctx, `DELETE FROM user_tts_activity WHERE last_used_at < ?;`, cutoff.UTC().Unix())
	if err != nil {
		return 0, fmt.Errorf("prune user tts activity: %w", err)
	}
	return res.RowsAffected()
}
