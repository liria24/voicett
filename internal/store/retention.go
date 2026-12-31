package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	// GuildDepartureGracePeriod is how long guild data is preserved after bot removal
	// in case the server re-invites the bot, before automatic permanent purge.
	GuildDepartureGracePeriod = 30 * 24 * time.Hour

	// ResolvedFeedbackRetentionPeriod is how long resolved feedback entries are kept
	// before automatic permanent deletion.
	ResolvedFeedbackRetentionPeriod = 90 * 24 * time.Hour
)

// RecordGuildDeparture records the timestamp when the bot left a Discord guild so its
// persisted settings, dictionary, guild-scoped prefs, and usage stats can be purged after the grace period.
func (s *Store) RecordGuildDeparture(ctx context.Context, guildID string, leftAt time.Time) error {
	gid := strings.TrimSpace(guildID)
	if gid == "" {
		return nil
	}
	leftAt = utcNow(leftAt)
	return withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO guild_departures (guild_id, left_at)
			VALUES (?, ?)
			ON CONFLICT(guild_id) DO UPDATE SET left_at = excluded.left_at;
		`, gid, leftAt.Unix())
		if err != nil {
			return fmt.Errorf("record guild departure: %w", err)
		}
		return nil
	})
}

// ClearGuildDeparture cancels a pending post-departure purge when a guild re-invites the bot.
func (s *Store) ClearGuildDeparture(ctx context.Context, guildID string) error {
	gid := strings.TrimSpace(guildID)
	if gid == "" {
		return nil
	}
	return withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM guild_departures WHERE guild_id = ?;`, gid)
		if err != nil {
			return fmt.Errorf("clear guild departure: %w", err)
		}
		return nil
	})
}

// ListGuildDepartureIDs returns all guild IDs currently pending post-departure retention purge.
func (s *Store) ListGuildDepartureIDs(ctx context.Context) ([]string, error) {
	rows, err := s.MainReader().QueryContext(ctx, `SELECT guild_id FROM guild_departures;`)
	if err != nil {
		return nil, fmt.Errorf("list guild departures: %w", err)
	}
	ids, err := collectRows(rows, func(r *sql.Rows) (string, error) {
		var gid string
		if scanErr := r.Scan(&gid); scanErr != nil {
			return "", fmt.Errorf("scan guild departure id: %w", scanErr)
		}
		return gid, nil
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// EarliestGuildDepartureTime returns the oldest left_at in guild_departures, if any rows exist.
func (s *Store) EarliestGuildDepartureTime(ctx context.Context) (time.Time, bool, error) {
	var minSec sql.NullInt64
	err := s.MainReader().QueryRowContext(ctx, `SELECT MIN(left_at) FROM guild_departures;`).Scan(&minSec)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, fmt.Errorf("earliest guild departure time: %w", err)
	}
	if !minSec.Valid {
		return time.Time{}, false, nil
	}
	return time.Unix(minSec.Int64, 0).UTC(), true, nil
}

// PurgeDepartedGuilds permanently deletes all guild-scoped data for guilds whose left_at <= cutoff.
// Global user preferences (user_prefs.guild_id = ”) are preserved untouched.
func (s *Store) PurgeDepartedGuilds(ctx context.Context, cutoff time.Time) (int64, error) {
	cutoff = utcNow(cutoff)
	var purged int64
	err := withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		rows, qErr := tx.QueryContext(ctx, `
			SELECT guild_id FROM guild_departures WHERE left_at <= ?;
		`, cutoff.Unix())
		if qErr != nil {
			return fmt.Errorf("select expired guild departures: %w", qErr)
		}
		guildIDs, scanErr := collectRows(rows, func(r *sql.Rows) (string, error) {
			var gid string
			if err := r.Scan(&gid); err != nil {
				return "", err
			}
			return gid, nil
		})
		if scanErr != nil {
			return fmt.Errorf("scan expired guild departures: %w", scanErr)
		}
		if len(guildIDs) == 0 {
			return nil
		}

		for _, gid := range guildIDs {
			if gid == "" {
				continue
			}
			discordWS := DiscordWorkspacePrefix + gid
			stmts := []struct {
				sql string
				arg string
			}{
				{`DELETE FROM guild_settings WHERE guild_id = ?;`, gid},
				{`DELETE FROM dict_entries WHERE guild_id = ?;`, gid},
				{`DELETE FROM user_prefs WHERE guild_id = ?;`, gid},
				{`DELETE FROM guild_changelog_state WHERE guild_id = ?;`, gid},
				{`DELETE FROM guild_usage_daily WHERE guild_id = ?;`, gid},
				{`DELETE FROM active_sessions WHERE guild_id = ?;`, gid},
				{`DELETE FROM user_tts_activity WHERE guild_id = ?;`, gid},
				{`DELETE FROM actor_voice_prefs WHERE workspace_id = ?;`, discordWS},
				{`DELETE FROM workspaces WHERE workspace_id = ?;`, discordWS},
				{`DELETE FROM guild_departures WHERE guild_id = ?;`, gid},
			}
			for _, st := range stmts {
				if _, execErr := tx.ExecContext(ctx, st.sql, st.arg); execErr != nil {
					return fmt.Errorf("purge departed guild data: %w", execErr)
				}
			}
			purged++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return purged, nil
}
