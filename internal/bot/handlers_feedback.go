package bot

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/store"
	ttsui "github.com/liria24/voicett/internal/ui"
)

const (
	feedbackMinMessageRunes = 5
	feedbackCooldown        = 30 * time.Second
)

func (b *Bot) handleFeedbackCommand(e *events.ApplicationCommandInteractionCreate, loc i18n.Locale) {
	if err := e.Modal(ttsui.BuildFeedbackModal(loc)); err != nil {
		b.logger.Warn("failed to open feedback modal",
			slog.String("guild_id", e.GuildID().String()),
			slog.String("user_id", e.User().ID.String()),
			slog.Any("err", err),
		)
	}
}

func (b *Bot) handleFeedbackModalSubmit(e *events.ModalSubmitInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	m := i18n.Catalog(loc)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	category := store.FeedbackCategoryOther
	if v, ok := e.Data.OptRadioGroupValue("category"); ok {
		category = v
	}
	rawMessage := e.Data.Text("message")
	guildID := *e.GuildID()
	user := e.User()

	_, userMsg, err := b.submitFeedbackLocale(ctx, loc, guildID, user.ID, formatFeedbackAuthor(user), category, rawMessage)
	if err != nil {
		b.logger.Error("failed to persist user feedback",
			slog.String("guild_id", guildID.String()),
			slog.String("user_id", user.ID.String()),
			slog.Any("err", err),
		)
		b.replyModalEphemeral(e, m.FeedbackErrSendFailed)
		return
	}
	b.replyModalEphemeral(e, userMsg)
}

func (b *Bot) submitFeedback(
	ctx context.Context,
	guildID snowflake.ID,
	userID snowflake.ID,
	userName string,
	category string,
	rawMessage string,
) (store.FeedbackEntry, string, error) {
	return b.submitFeedbackLocale(ctx, i18n.LocaleJA, guildID, userID, userName, category, rawMessage)
}

func (b *Bot) submitFeedbackLocale(
	ctx context.Context,
	loc i18n.Locale,
	guildID snowflake.ID,
	userID snowflake.ID,
	userName string,
	category string,
	rawMessage string,
) (store.FeedbackEntry, string, error) {
	m := i18n.Catalog(loc)
	if err := b.requireStore(); err != nil {
		return store.FeedbackEntry{}, "", err
	}

	normalized := strings.ReplaceAll(rawMessage, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	msg := strings.TrimSpace(normalized)
	n := utf8.RuneCountInString(msg)
	if n < feedbackMinMessageRunes {
		return store.FeedbackEntry{}, fmt.Sprintf(m.FeedbackErrMinLenFmt, feedbackMinMessageRunes), nil
	}
	if n > store.MaxFeedbackMessageRunes {
		return store.FeedbackEntry{}, fmt.Sprintf(m.FeedbackErrMaxLenFmt, store.MaxFeedbackMessageRunes), nil
	}

	reservedAt, waitSec := b.tryReserveFeedbackCooldown(userID)
	if waitSec > 0 {
		b.security.RecordFeedbackCooldownHit(guildID.String(), userID.String())
		return store.FeedbackEntry{}, fmt.Sprintf(m.FeedbackErrCooldownFmt, waitSec), nil
	}

	guildName := ""
	if meta, ok := b.guildMeta.Get(guildID); ok {
		guildName = strings.TrimSpace(meta.Name)
	}

	saved, err := b.store.InsertFeedback(ctx, store.FeedbackEntry{
		Category:  store.NormalizeFeedbackCategory(category),
		Message:   msg,
		GuildID:   guildID.String(),
		GuildName: guildName,
		UserID:    userID.String(),
		UserName:  strings.TrimSpace(userName),
		CreatedAt: b.nowFn().UTC(),
	})
	if err != nil {
		b.rollbackFeedbackCooldown(userID, reservedAt)
		return store.FeedbackEntry{}, "", err
	}

	b.security.RecordFeedbackSubmitted(saved.ID)
	b.logger.Info("received user feedback",
		slog.Int64("feedback_id", saved.ID),
		slog.String("category", saved.Category),
		slog.String("guild_id", saved.GuildID),
	)
	return saved, m.FeedbackSuccess, nil
}

func (b *Bot) tryReserveFeedbackCooldown(userID snowflake.ID) (time.Time, int) {
	now := b.nowFn()
	b.feedbackMu.Lock()
	defer b.feedbackMu.Unlock()
	if b.feedbackCooldowns == nil {
		b.feedbackCooldowns = make(map[snowflake.ID]time.Time)
	}
	if last, ok := b.feedbackCooldowns[userID]; ok {
		rem := feedbackCooldown - now.Sub(last)
		if rem > 0 {
			secs := int(rem.Seconds())
			if rem%time.Second > 0 {
				secs++
			}
			if secs < 1 {
				secs = 1
			}
			return time.Time{}, secs
		}
		delete(b.feedbackCooldowns, userID)
	}
	if len(b.feedbackCooldowns) > 1024 {
		for uid, ts := range b.feedbackCooldowns {
			if now.Sub(ts) >= feedbackCooldown {
				delete(b.feedbackCooldowns, uid)
			}
		}
	}
	b.feedbackCooldowns[userID] = now
	return now, 0
}

func (b *Bot) rollbackFeedbackCooldown(userID snowflake.ID, reservedAt time.Time) {
	if reservedAt.IsZero() {
		return
	}
	b.feedbackMu.Lock()
	defer b.feedbackMu.Unlock()
	if cur, ok := b.feedbackCooldowns[userID]; ok && cur.Equal(reservedAt) {
		delete(b.feedbackCooldowns, userID)
	}
}

func formatFeedbackAuthor(u discord.User) string {
	username := strings.TrimSpace(u.Username)
	if u.GlobalName != nil {
		display := strings.TrimSpace(*u.GlobalName)
		if display != "" && display != username {
			if username != "" {
				return fmt.Sprintf("%s (@%s)", display, username)
			}
			return display
		}
	}
	if username != "" {
		return username
	}
	return u.ID.String()
}
