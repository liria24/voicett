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
	PresenceStatusOnline    = "online"
	PresenceStatusIdle      = "idle"
	PresenceStatusDND       = "dnd"
	PresenceStatusInvisible = "invisible"

	PresenceActivityNone      = "none"
	PresenceActivityCustom    = "custom"
	PresenceActivityPlaying   = "playing"
	PresenceActivityListening = "listening"
	PresenceActivityWatching  = "watching"
	PresenceActivityCompeting = "competing"

	DefaultBotPresenceStatus       = PresenceStatusOnline
	DefaultBotPresenceActivityType = PresenceActivityCustom
	DefaultBotPresenceActivityText = "Let me in with /join"

	MaxBotPresenceTextRunes = 128
)

// ErrPresenceInvalidInput indicates invalid bot presence status, activity type, or message length.
var ErrPresenceInvalidInput = errors.New("invalid bot presence input")

// BotPresence represents the persisted Discord bot presence configuration in voicett.db.
type BotPresence struct {
	Status       string
	ActivityType string
	ActivityText string
	UpdatedAt    time.Time
}

// BotPresenceInput carries user-supplied fields for updating bot presence.
type BotPresenceInput struct {
	Status       string
	ActivityType string
	ActivityText string
}

// DefaultBotPresence returns the factory default bot presence configuration.
func DefaultBotPresence() BotPresence {
	return BotPresence{
		Status:       DefaultBotPresenceStatus,
		ActivityType: DefaultBotPresenceActivityType,
		ActivityText: DefaultBotPresenceActivityText,
	}
}

// IsDefault reports whether p matches the default status, activity type, and activity text.
func (p BotPresence) IsDefault() bool {
	def := DefaultBotPresence()
	return p.Status == def.Status &&
		p.ActivityType == def.ActivityType &&
		p.ActivityText == def.ActivityText
}

// NormalizeBotPresenceStatus validates and normalizes a Discord online status string.
func NormalizeBotPresenceStatus(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case PresenceStatusOnline:
		return PresenceStatusOnline, true
	case PresenceStatusIdle:
		return PresenceStatusIdle, true
	case PresenceStatusDND:
		return PresenceStatusDND, true
	case PresenceStatusInvisible:
		return PresenceStatusInvisible, true
	default:
		return "", false
	}
}

// NormalizeBotPresenceActivityType validates and normalizes a Discord activity type string.
func NormalizeBotPresenceActivityType(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case PresenceActivityNone:
		return PresenceActivityNone, true
	case PresenceActivityCustom:
		return PresenceActivityCustom, true
	case PresenceActivityPlaying:
		return PresenceActivityPlaying, true
	case PresenceActivityListening:
		return PresenceActivityListening, true
	case PresenceActivityWatching:
		return PresenceActivityWatching, true
	case PresenceActivityCompeting:
		return PresenceActivityCompeting, true
	default:
		return "", false
	}
}

// NormalizeBotPresenceInput validates and normalizes bot presence fields.
// Empty activity_text automatically normalizes activity_type to "none", and activity_type "none"
// clears activity_text to "".
func NormalizeBotPresenceInput(input BotPresenceInput) (BotPresence, error) {
	status, ok := NormalizeBotPresenceStatus(input.Status)
	if !ok {
		return BotPresence{}, fmt.Errorf("%w: status must be online, idle, dnd, or invisible", ErrPresenceInvalidInput)
	}

	text := sanitizeSingleLineText(input.ActivityText)
	if utf8.RuneCountInString(text) > MaxBotPresenceTextRunes {
		return BotPresence{}, fmt.Errorf("%w: activity_text must be at most %d characters", ErrPresenceInvalidInput, MaxBotPresenceTextRunes)
	}

	rawType := strings.TrimSpace(input.ActivityType)
	var activityType string
	if rawType == "" {
		if text == "" {
			activityType = PresenceActivityNone
		} else {
			activityType = PresenceActivityCustom
		}
	} else {
		normType, valid := NormalizeBotPresenceActivityType(rawType)
		if !valid {
			return BotPresence{}, fmt.Errorf("%w: activity_type must be none, custom, playing, listening, watching, or competing", ErrPresenceInvalidInput)
		}
		activityType = normType
	}

	if activityType == PresenceActivityNone {
		text = ""
	} else if text == "" {
		activityType = PresenceActivityNone
	}

	return BotPresence{
		Status:       status,
		ActivityType: activityType,
		ActivityText: text,
	}, nil
}

// GetBotPresence loads the singleton bot presence configuration, returning DefaultBotPresence when unset.
func (s *Store) GetBotPresence(ctx context.Context) (BotPresence, error) {
	var (
		status       string
		activityType string
		activityText string
		updatedSec   int64
	)
	err := s.main.reader.QueryRowContext(ctx,
		`SELECT status, activity_type, activity_text, updated_at
		 FROM bot_presence
		 WHERE id = 1;`,
	).Scan(&status, &activityType, &activityText, &updatedSec)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultBotPresence(), nil
	}
	if err != nil {
		return BotPresence{}, fmt.Errorf("get bot presence: %w", err)
	}

	norm, normErr := NormalizeBotPresenceInput(BotPresenceInput{
		Status:       status,
		ActivityType: activityType,
		ActivityText: activityText,
	})
	if normErr != nil {
		return DefaultBotPresence(), nil
	}
	if updatedSec > 0 {
		norm.UpdatedAt = time.Unix(updatedSec, 0).UTC()
	}
	return norm, nil
}

// UpsertBotPresence validates and persists the singleton bot presence configuration.
func (s *Store) UpsertBotPresence(ctx context.Context, input BotPresenceInput, now time.Time) (BotPresence, error) {
	norm, err := NormalizeBotPresenceInput(input)
	if err != nil {
		return BotPresence{}, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	norm.UpdatedAt = time.Unix(now.Unix(), 0).UTC()

	if err := withImmediateTx(ctx, s.main.writer, func(tx *sql.Tx) error {
		_, execErr := tx.ExecContext(ctx,
			`INSERT INTO bot_presence (id, status, activity_type, activity_text, updated_at)
			 VALUES (1, ?, ?, ?, ?)
			 ON CONFLICT(id) DO UPDATE SET
			   status = excluded.status,
			   activity_type = excluded.activity_type,
			   activity_text = excluded.activity_text,
			   updated_at = excluded.updated_at;`,
			norm.Status, norm.ActivityType, norm.ActivityText, norm.UpdatedAt.Unix(),
		)
		return execErr
	}); err != nil {
		return BotPresence{}, fmt.Errorf("upsert bot presence: %w", err)
	}
	return norm, nil
}

// ResetBotPresence deletes any custom bot presence row so factory defaults apply.
func (s *Store) ResetBotPresence(ctx context.Context) error {
	if err := withImmediateTx(ctx, s.main.writer, func(tx *sql.Tx) error {
		_, execErr := tx.ExecContext(ctx, `DELETE FROM bot_presence WHERE id = 1;`)
		return execErr
	}); err != nil {
		return fmt.Errorf("reset bot presence: %w", err)
	}
	return nil
}
