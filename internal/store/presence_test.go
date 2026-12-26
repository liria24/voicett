package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestBotPresenceCRUDAndNormalization(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close(ctx)

	// 1. Default presence when unset.
	got, err := st.GetBotPresence(ctx)
	if err != nil {
		t.Fatalf("GetBotPresence initial: %v", err)
	}
	if !got.IsDefault() || got.Status != PresenceStatusOnline || got.ActivityType != PresenceActivityCustom || got.ActivityText != DefaultBotPresenceActivityText {
		t.Fatalf("unexpected default presence: %+v", got)
	}
	if !got.UpdatedAt.IsZero() {
		t.Fatalf("expected zero UpdatedAt for default unset row, got %v", got.UpdatedAt)
	}

	// 2. Upsert custom presence with sanitization & multibyte 128-rune boundary.
	now := time.Date(2026, 12, 26, 12, 34, 56, 0, time.UTC)
	text128 := strings.Repeat("あ", 127) + "🎵"
	saved, err := st.UpsertBotPresence(ctx, BotPresenceInput{
		Status:       "DND",
		ActivityType: "Listening",
		ActivityText: "  " + text128 + "\r\n",
	}, now)
	if err != nil {
		t.Fatalf("UpsertBotPresence 128 runes: %v", err)
	}
	if saved.Status != PresenceStatusDND || saved.ActivityType != PresenceActivityListening || saved.ActivityText != text128 {
		t.Fatalf("unexpected saved presence: %+v", saved)
	}
	if saved.IsDefault() {
		t.Fatal("expected IsDefault=false for custom presence")
	}
	if !saved.UpdatedAt.Equal(now) {
		t.Fatalf("UpdatedAt = %v, want %v", saved.UpdatedAt, now)
	}

	reloaded, err := st.GetBotPresence(ctx)
	if err != nil {
		t.Fatalf("GetBotPresence reloaded: %v", err)
	}
	if reloaded != saved {
		t.Fatalf("reloaded %+v != saved %+v", reloaded, saved)
	}

	// 3. Clearing text automatically normalizes activity_type to "none".
	cleared, err := st.UpsertBotPresence(ctx, BotPresenceInput{
		Status:       PresenceStatusIdle,
		ActivityType: PresenceActivityPlaying,
		ActivityText: " \n\t\x00 ",
	}, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("UpsertBotPresence empty text: %v", err)
	}
	if cleared.Status != PresenceStatusIdle || cleared.ActivityType != PresenceActivityNone || cleared.ActivityText != "" {
		t.Fatalf("expected cleared activity, got %+v", cleared)
	}

	// 4. ActivityType "none" clears any supplied text.
	noneAct, err := st.UpsertBotPresence(ctx, BotPresenceInput{
		Status:       PresenceStatusInvisible,
		ActivityType: PresenceActivityNone,
		ActivityText: "ignored text",
	}, now.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("UpsertBotPresence none: %v", err)
	}
	if noneAct.ActivityType != PresenceActivityNone || noneAct.ActivityText != "" || noneAct.Status != PresenceStatusInvisible {
		t.Fatalf("expected none activity with empty text, got %+v", noneAct)
	}

	// 5. Validation errors: >128 runes, invalid status, invalid activity type.
	if _, err := st.UpsertBotPresence(ctx, BotPresenceInput{
		Status:       PresenceStatusOnline,
		ActivityType: PresenceActivityCustom,
		ActivityText: strings.Repeat("a", 129),
	}, now); !errors.Is(err, ErrPresenceInvalidInput) {
		t.Fatalf("expected ErrPresenceInvalidInput for >128 runes, got %v", err)
	}
	if _, err := st.UpsertBotPresence(ctx, BotPresenceInput{
		Status:       "offline",
		ActivityType: PresenceActivityCustom,
		ActivityText: "hi",
	}, now); !errors.Is(err, ErrPresenceInvalidInput) {
		t.Fatalf("expected ErrPresenceInvalidInput for invalid status, got %v", err)
	}
	if _, err := st.UpsertBotPresence(ctx, BotPresenceInput{
		Status:       PresenceStatusOnline,
		ActivityType: "streaming",
		ActivityText: "hi",
	}, now); !errors.Is(err, ErrPresenceInvalidInput) {
		t.Fatalf("expected ErrPresenceInvalidInput for invalid activity_type, got %v", err)
	}

	// 6. Reset returns factory default and is idempotent.
	if err := st.ResetBotPresence(ctx); err != nil {
		t.Fatalf("ResetBotPresence: %v", err)
	}
	if err := st.ResetBotPresence(ctx); err != nil {
		t.Fatalf("ResetBotPresence second call: %v", err)
	}
	afterReset, err := st.GetBotPresence(ctx)
	if err != nil {
		t.Fatalf("GetBotPresence after reset: %v", err)
	}
	if !afterReset.IsDefault() || !afterReset.UpdatedAt.IsZero() {
		t.Fatalf("expected default presence after reset, got %+v", afterReset)
	}

	// 7. Corrupted DB row safely falls back to factory default.
	if _, err := st.MainWriter().ExecContext(ctx,
		`INSERT INTO bot_presence (id, status, activity_type, activity_text, updated_at) VALUES (1, 'corrupted', 'custom', 'bad', 100);`,
	); err != nil {
		t.Fatalf("seed corrupted row: %v", err)
	}
	fallback, err := st.GetBotPresence(ctx)
	if err != nil {
		t.Fatalf("GetBotPresence on corrupted row: %v", err)
	}
	if !fallback.IsDefault() {
		t.Fatalf("expected fallback to default on corrupted row, got %+v", fallback)
	}
}
