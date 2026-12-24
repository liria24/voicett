package bot

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/speech"
)

type channelMessagesFetcher interface {
	GetMessages(channelID snowflake.ID, around snowflake.ID, before snowflake.ID, after snowflake.ID, limit int, opts ...rest.RequestOpt) ([]discord.Message, error)
}

func (b *Bot) handleGuildReadyHandoffFallback(
	ctx context.Context,
	guildID snowflake.ID,
	hs HandoffVoiceSession,
	inspector speech.VoiceChannelInspector,
	members map[snowflake.ID]struct{},
	fetcher channelMessagesFetcher,
) {
	releaseRESTBuffer := func() {
		if fetcher != nil {
			b.dispatcher.FinishGuildRESTRecovery(guildID, func(live []*events.GuildMessageCreate) {
				for _, ev := range live {
					if ev != nil {
						b.onGuildMessageCreate(ev)
					}
				}
			})
		}
	}
	if b.shuttingDown.Load() {
		releaseRESTBuffer()
		return
	}
	if b.store != nil {
		// Consume any SQLite backup row under activeSessMu so Shutdown.SaveActiveSessions cannot race.
		_, _ = b.popActiveSessionIfRunning(ctx, guildID.String())
	}
	if b.shuttingDown.Load() {
		releaseRESTBuffer()
		return
	}
	if (inspector != nil && inspector.IsStageChannel(hs.VoiceChannelID)) || len(members) == 0 {
		b.logger.Info("skipping fallback handoff reconnect; VC is empty or stage",
			slog.String("guild_id", guildID.String()),
			slog.String("voice_channel_id", hs.VoiceChannelID.String()),
		)
		b.pipeline.DiscardHandoffSession(guildID)
		releaseRESTBuffer()
		return
	}

	if cfg, err := b.loadGuildSettings(ctx, guildID.String()); err == nil {
		b.pipeline.SetAutoReadVCChat(guildID, cfg.AutoReadTextInVoice)
	}

	go func() {
		if b.shuttingDown.Load() {
			return
		}
		rCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := b.pipeline.ReconnectFallbackHandoffVoice(rCtx, guildID, members); err != nil {
			b.logger.Warn("fallback handoff voice reconnect failed",
				slog.String("guild_id", guildID.String()),
				slog.Any("err", err),
			)
		}
	}()

	if fetcher != nil {
		go func() {
			mCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			recovered := b.recoverMissedMessagesREST(mCtx, fetcher, guildID, hs)
			if recovered > 0 {
				b.logger.Info("recovered missed messages via REST after INVALID_SESSION",
					slog.String("guild_id", guildID.String()),
					slog.Int("recovered", recovered),
				)
			}
		}()
	}
}

// recoverMissedMessagesREST performs a single bounded GET /channels/{id}/messages?after={last_seen}&limit=50
// call per monitored channel when Gateway RESUME fell back to fresh IDENTIFY, buffers live MESSAGE_CREATE
// events for guildID until the fetch finishes, and merges REST + live messages in ascending snowflake ID order
// through b.msgDedup while skipping messages older than restRecoveryMaxAge (5 minutes).
func (b *Bot) recoverMissedMessagesREST(
	ctx context.Context,
	fetcher channelMessagesFetcher,
	guildID snowflake.ID,
	hs HandoffVoiceSession,
) int {
	if fetcher == nil {
		return 0
	}

	b.dispatcher.BeginGuildRESTRecovery(guildID)

	autoReadTiV := hs.AutoReadVCChat
	if b.store != nil {
		if cfg, err := b.loadGuildSettings(ctx, guildID.String()); err == nil {
			autoReadTiV = cfg.AutoReadTextInVoice
		}
	}

	channels := make([]snowflake.ID, 0, 2)
	if hs.TextChannelID != 0 {
		channels = append(channels, hs.TextChannelID)
	}
	if autoReadTiV && hs.VoiceChannelID != 0 && hs.VoiceChannelID != hs.TextChannelID {
		channels = append(channels, hs.VoiceChannelID)
	}

	now := b.nowFn().UTC()
	cutoff := now.Add(-restRecoveryMaxAge)

	savedAt := b.handoff.SavedAt()

	var fallbackAfterID snowflake.ID
	refTime := savedAt.Add(-5 * time.Second)
	if savedAt.IsZero() {
		refTime = hs.JoinedAt
	} else if !hs.JoinedAt.IsZero() && hs.JoinedAt.After(refTime) {
		refTime = hs.JoinedAt
	}
	if !refTime.IsZero() {
		if refTime.Before(cutoff) {
			refTime = cutoff
		}
		fallbackAfterID = snowflake.New(refTime)
	}

	type mergedMsg struct {
		channelID snowflake.ID
		msgID     snowflake.ID
		authorID  snowflake.ID
		isBot     bool
		isSystem  bool
		content   string
		fromREST  bool
	}
	var restItems []mergedMsg

	for _, chID := range channels {
		afterID := hs.LastSeenMessages[chID]
		if afterID == 0 {
			afterID = fallbackAfterID
		}
		if afterID == 0 {
			continue
		}
		msgs, err := fetcher.GetMessages(chID, 0, 0, afterID, restRecoveryLimit, rest.WithCtx(ctx))
		if err != nil {
			b.logger.Warn("REST differential message recovery failed",
				slog.String("guild_id", guildID.String()),
				slog.String("channel_id", chID.String()),
				slog.Any("err", err),
			)
			continue
		}
		if len(msgs) >= restRecoveryLimit {
			b.logger.Warn("REST differential recovery reached limit; older missed messages may have been skipped",
				slog.String("guild_id", guildID.String()),
				slog.String("channel_id", chID.String()),
				slog.Int("limit", restRecoveryLimit),
			)
		}
		for _, msg := range msgs {
			if msg.ID <= afterID {
				continue
			}
			if !msg.CreatedAt.IsZero() && msg.CreatedAt.Before(cutoff) {
				continue
			}
			restItems = append(restItems, mergedMsg{
				channelID: chID,
				msgID:     msg.ID,
				authorID:  msg.Author.ID,
				isBot:     msg.Author.Bot,
				isSystem:  msg.Author.System,
				content:   msg.Content,
				fromREST:  true,
			})
		}
	}

	recovered := 0
	b.dispatcher.FinishGuildRESTRecovery(guildID, func(bufferedLive []*events.GuildMessageCreate) {
		combined := make([]mergedMsg, 0, len(restItems)+len(bufferedLive))
		seenIDs := make(map[snowflake.ID]struct{}, len(restItems)+len(bufferedLive))
		for _, item := range restItems {
			if item.msgID != 0 {
				if _, dup := seenIDs[item.msgID]; dup {
					continue
				}
				seenIDs[item.msgID] = struct{}{}
			}
			combined = append(combined, item)
		}
		for _, ev := range bufferedLive {
			if ev == nil {
				continue
			}
			if ev.Message.ID != 0 {
				if _, dup := seenIDs[ev.Message.ID]; dup {
					continue
				}
				seenIDs[ev.Message.ID] = struct{}{}
			}
			combined = append(combined, mergedMsg{
				channelID: ev.ChannelID,
				msgID:     ev.Message.ID,
				authorID:  ev.Message.Author.ID,
				isBot:     ev.Message.Author.Bot,
				isSystem:  ev.Message.Author.System,
				content:   ev.Message.Content,
				fromREST:  false,
			})
		}
		// Sort ascending by Discord snowflake ID so REST-recovered and buffered live messages
		// play in strict chronological order without inversion.
		slices.SortFunc(combined, func(a, b mergedMsg) int {
			if a.msgID < b.msgID {
				return -1
			}
			if a.msgID > b.msgID {
				return 1
			}
			return 0
		})
		for _, item := range combined {
			if b.handleIncomingGuildMessageWithID(
				guildID,
				item.channelID,
				item.msgID,
				item.authorID,
				item.isBot,
				item.isSystem,
				item.content,
			) && item.fromREST {
				recovered++
			}
		}
	})
	return recovered
}
