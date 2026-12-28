package bot

import (
	"context"
	"log/slog"

	disgobot "github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/godave"
)

// EventListener exposes the Bot's synchronous trackedEventDispatcher for offline
// benchmark harnesses without altering production Discord lifecycle behavior.
func (b *Bot) EventListener() disgobot.EventListener {
	if b == nil {
		return nil
	}
	return b.dispatcher
}

// BenchResolveSettingsAndDict exercises the production guild-settings LRU cache,
// user-preference LRU cache, and guild dictionary cache lookup path.
func (b *Bot) BenchResolveSettingsAndDict(ctx context.Context, guildID, userID string) (int, error) {
	if b == nil {
		return 0, nil
	}
	if _, _, _, err := b.resolveUserSynthesisRequest(ctx, guildID, userID); err != nil {
		return 0, err
	}
	rules := b.dictCache.Get(ctx, guildID)
	return len(rules), nil
}

// NewBenchDAVESession constructs the same DAVE E2EE session factory used by production
// voice connections (libdave via CGO when enabled, noop fallback otherwise).
func NewBenchDAVESession(logger *slog.Logger, selfUserID godave.UserID) godave.Session {
	if logger == nil {
		logger = slog.Default()
	}
	return newDaveSessionCreateFunc(logger)(logger, selfUserID, nil)
}
