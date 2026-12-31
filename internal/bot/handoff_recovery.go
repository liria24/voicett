package bot

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

type channelMessagesFetcher interface {
	GetMessages(channelID snowflake.ID, around snowflake.ID, before snowflake.ID, after snowflake.ID, limit int, opts ...rest.RequestOpt) ([]discord.Message, error)
}

type recoveryMergedMsg struct {
	channelID snowflake.ID
	msgID     snowflake.ID
	authorID  snowflake.ID
	isBot     bool
	isSystem  bool
	content   string
	fromREST  bool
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
	if banned, key := b.isDiscordGuildBanned(guildID, store.BanScopeTTS); banned {
		b.security.RecordBanBlocked(store.SubjectTypeDiscordGuild, key, "handoff_fallback")
		releaseRESTBuffer()
		return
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

func (b *Bot) resolveRecoveryChannels(ctx context.Context, guildID snowflake.ID, hs HandoffVoiceSession) []snowflake.ID {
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
	return channels
}

func computeRecoveryFallbackAfterID(savedAt, joinedAt, cutoff time.Time) snowflake.ID {
	refTime := savedAt.Add(-5 * time.Second)
	if savedAt.IsZero() {
		refTime = joinedAt
	} else if !joinedAt.IsZero() && joinedAt.After(refTime) {
		refTime = joinedAt
	}
	if refTime.IsZero() {
		return 0
	}
	if refTime.Before(cutoff) {
		refTime = cutoff
	}
	return snowflake.New(refTime)
}

func (b *Bot) fetchRecoveryMessages(
	ctx context.Context,
	fetcher channelMessagesFetcher,
	guildID snowflake.ID,
	channels []snowflake.ID,
	lastSeen map[snowflake.ID]snowflake.ID,
	fallbackAfterID snowflake.ID,
	cutoff time.Time,
) []recoveryMergedMsg {
	var restItems []recoveryMergedMsg
	for _, chID := range channels {
		afterID := lastSeen[chID]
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
			restItems = append(restItems, recoveryMergedMsg{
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
	return restItems
}

func mergeAndSortRecoveryMessages(restItems []recoveryMergedMsg, bufferedLive []*events.GuildMessageCreate) []recoveryMergedMsg {
	combined := make([]recoveryMergedMsg, 0, len(restItems)+len(bufferedLive))
	seenIDs := make(map[snowflake.ID]struct{}, len(restItems)+len(bufferedLive))
	addUnique := func(item recoveryMergedMsg) {
		if item.msgID != 0 {
			if _, dup := seenIDs[item.msgID]; dup {
				return
			}
			seenIDs[item.msgID] = struct{}{}
		}
		combined = append(combined, item)
	}
	for _, item := range restItems {
		addUnique(item)
	}
	for _, ev := range bufferedLive {
		if ev == nil {
			continue
		}
		addUnique(recoveryMergedMsg{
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
	slices.SortFunc(combined, func(a, b recoveryMergedMsg) int {
		return cmp.Compare(a.msgID, b.msgID)
	})
	return combined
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

	channels := b.resolveRecoveryChannels(ctx, guildID, hs)
	cutoff := b.nowFn().UTC().Add(-restRecoveryMaxAge)
	fallbackAfterID := computeRecoveryFallbackAfterID(b.handoff.SavedAt(), hs.JoinedAt, cutoff)
	restItems := b.fetchRecoveryMessages(ctx, fetcher, guildID, channels, hs.LastSeenMessages, fallbackAfterID, cutoff)

	recovered := 0
	b.dispatcher.FinishGuildRESTRecovery(guildID, func(bufferedLive []*events.GuildMessageCreate) {
		for _, item := range mergeAndSortRecoveryMessages(restItems, bufferedLive) {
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
