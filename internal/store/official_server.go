package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	// ErrOfficialServerInvalidInput indicates invalid official server settings parameters.
	ErrOfficialServerInvalidInput = errors.New("invalid official server settings")
)

// OfficialServerSettings stores the operator-configured official Discord server and channels
// for changelog review notifications and public release announcements.
type OfficialServerSettings struct {
	GuildID           string
	ReviewChannelID   string
	AnnounceChannelID string
	AutoCrosspost     bool
	UpdatedAt         time.Time
}

// OfficialServerSettingsInput carries validated settings to persist for the official Discord server.
type OfficialServerSettingsInput struct {
	GuildID           string
	ReviewChannelID   string
	AnnounceChannelID string
	AutoCrosspost     *bool
}

// Configured reports whether an official server ID has been saved.
func (s OfficialServerSettings) Configured() bool {
	return s.GuildID != ""
}

func validateOptionalSnowflake(raw, field string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	if !snowflakeDigitsPattern.MatchString(v) {
		return "", fmt.Errorf("%w: %s must be a valid Discord ID", ErrOfficialServerInvalidInput, field)
	}
	return v, nil
}

// GetOfficialServerSettings returns the singleton official Discord server configuration.
func (s *Store) GetOfficialServerSettings(ctx context.Context) (OfficialServerSettings, error) {
	var (
		out           OfficialServerSettings
		autoCrosspost int
		updatedSec    int64
	)
	err := s.MainReader().QueryRowContext(ctx, `
		SELECT guild_id, review_channel_id, announce_channel_id, auto_crosspost, updated_at
		FROM official_server_settings
		WHERE id = 1;
	`).Scan(&out.GuildID, &out.ReviewChannelID, &out.AnnounceChannelID, &autoCrosspost, &updatedSec)
	if errors.Is(err, sql.ErrNoRows) {
		return OfficialServerSettings{AutoCrosspost: true}, nil
	}
	if err != nil {
		return OfficialServerSettings{}, fmt.Errorf("get official server settings: %w", err)
	}
	out.AutoCrosspost = autoCrosspost != 0
	if updatedSec > 0 {
		out.UpdatedAt = time.Unix(updatedSec, 0).UTC()
	}
	return out, nil
}

// UpsertOfficialServerSettings validates and saves the official Discord server configuration.
func (s *Store) UpsertOfficialServerSettings(ctx context.Context, input OfficialServerSettingsInput, now time.Time) (OfficialServerSettings, error) {
	guildID, err := validateOptionalSnowflake(input.GuildID, "guild_id")
	if err != nil {
		return OfficialServerSettings{}, err
	}
	if guildID == "" {
		return OfficialServerSettings{}, fmt.Errorf("%w: guild_id is required", ErrOfficialServerInvalidInput)
	}
	reviewChID, err := validateOptionalSnowflake(input.ReviewChannelID, "review_channel_id")
	if err != nil {
		return OfficialServerSettings{}, err
	}
	announceChID, err := validateOptionalSnowflake(input.AnnounceChannelID, "announce_channel_id")
	if err != nil {
		return OfficialServerSettings{}, err
	}
	autoCrosspost := true
	if input.AutoCrosspost != nil {
		autoCrosspost = *input.AutoCrosspost
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	nowUnix := now.Unix()

	err = withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		_, execErr := tx.ExecContext(ctx, `
			INSERT INTO official_server_settings (
				id, guild_id, review_channel_id, announce_channel_id, auto_crosspost, updated_at
			) VALUES (1, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				guild_id = excluded.guild_id,
				review_channel_id = excluded.review_channel_id,
				announce_channel_id = excluded.announce_channel_id,
				auto_crosspost = excluded.auto_crosspost,
				updated_at = excluded.updated_at;
		`, guildID, reviewChID, announceChID, boolToInt(autoCrosspost), nowUnix)
		if execErr != nil {
			return fmt.Errorf("upsert official server settings: %w", execErr)
		}
		return nil
	})
	if err != nil {
		return OfficialServerSettings{}, err
	}
	return OfficialServerSettings{
		GuildID:           guildID,
		ReviewChannelID:   reviewChID,
		AnnounceChannelID: announceChID,
		AutoCrosspost:     autoCrosspost,
		UpdatedAt:         time.Unix(nowUnix, 0).UTC(),
	}, nil
}

// ClearOfficialServerSettings removes the saved official Discord server configuration.
func (s *Store) ClearOfficialServerSettings(ctx context.Context) error {
	return withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM official_server_settings WHERE id = 1;`); err != nil {
			return fmt.Errorf("clear official server settings: %w", err)
		}
		return nil
	})
}
