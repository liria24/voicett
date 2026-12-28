package bot

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/store"
)

func TestBotDisableHandoffOnShutdownSkipsHandoffAndClearsActiveSessions(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, dataDir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close(ctx) }()

	// Pre-seed an active session row to verify non-handoff shutdown clears it cleanly.
	if err := st.SaveActiveSessions(ctx, []store.ActiveSession{{
		GuildID:        "100",
		VoiceChannelID: "200",
		TextChannelID:  "300",
		SavedAt:        time.Now().UTC(),
	}}); err != nil {
		t.Fatalf("seed active sessions: %v", err)
	}

	b := NewBot(Config{DataDir: dataDir}, st, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	b.DisableHandoffOnShutdown()
	if err := b.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dataDir, handoffFileName)); !os.IsNotExist(err) {
		t.Fatalf("expected no %s written on non-handoff shutdown, stat err=%v", handoffFileName, err)
	}
	rows, err := st.ListActiveSessions(ctx)
	if err != nil {
		t.Fatalf("ListActiveSessions: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("expected active_sessions cleared on non-handoff shutdown, got %+v", rows)
	}
}

func TestBotTouchActivityOnInteractionAndUnmonitoredMessageDrop(t *testing.T) {
	t0 := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	now := t0
	b := NewBot(Config{}, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	b.nowFn = func() time.Time { return now }
	b.touchActivity()

	// Unmonitored GuildMessageCreate is early-dropped and must NOT extend dev idle timeout.
	now = t0.Add(10 * time.Minute)
	b.dispatcher.OnEvent(&events.GuildMessageCreate{
		GenericGuildMessage: &events.GenericGuildMessage{
			GenericEvent: events.NewGenericEvent(nil, 1, 0),
			GuildID:      snowflake.ID(999),
			ChannelID:    snowflake.ID(888),
		},
	})
	if got := b.LastActivityAt(); !got.Equal(t0) {
		t.Fatalf("unmonitored message unexpectedly updated LastActivityAt: got=%v want=%v", got, t0)
	}

	// Autocomplete / slash interaction touches activity.
	now = t0.Add(15 * time.Minute)
	b.dispatcher.OnEvent(&events.AutocompleteInteractionCreate{
		GenericEvent: events.NewGenericEvent(nil, 2, 0),
	})
	if got := b.LastActivityAt(); !got.Equal(now) {
		t.Fatalf("interaction did not update LastActivityAt: got=%v want=%v", got, now)
	}
}
