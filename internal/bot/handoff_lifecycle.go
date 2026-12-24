package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/appemoji"
	"github.com/liria24/voicett/internal/speech"
)

const handoffFallbackCleanupDelay = 30 * time.Second

type channelMessagesFetcher interface {
	GetMessages(channelID snowflake.ID, around snowflake.ID, before snowflake.ID, after snowflake.ID, limit int, opts ...rest.RequestOpt) ([]discord.Message, error)
}

func (b *Bot) prepareHandoffRestore(client *bot.Client, h *HandoffState) {
	if client == nil || h == nil {
		return
	}

	botUserID := h.BotUserID
	if botUserID == 0 {
		botUserID = client.ApplicationID
	}
	if h.BotUser != nil && h.BotUser.ID != 0 {
		client.Caches.SetSelfUser(*h.BotUser)
		botUserID = h.BotUser.ID
	} else if botUserID != 0 {
		client.Caches.SetSelfUser(discord.OAuth2User{ID: botUserID})
	}

	b.guildMeta.Seed(h.GuildMetas)
	b.msgDedup.Seed(h.ProcessedMessageIDs)

	for _, vs := range h.CachedVoiceStates {
		if vs.GuildID == 0 || vs.UserID == 0 || vs.ChannelID == 0 {
			continue
		}
		chID := vs.ChannelID
		client.Caches.AddVoiceState(discord.VoiceState{
			GuildID:   vs.GuildID,
			ChannelID: &chID,
			UserID:    vs.UserID,
		})
		if vs.IsBot {
			client.Caches.AddMember(discord.Member{
				GuildID: vs.GuildID,
				User:    discord.User{ID: vs.UserID, Bot: true},
			})
		}
	}

	for _, sc := range h.StageChannels {
		if sc.GuildID == 0 || sc.ChannelID == 0 {
			continue
		}
		var stageCh discord.GuildStageVoiceChannel
		payload := fmt.Sprintf(`{"id":"%s","guild_id":"%s","type":%d}`, sc.ChannelID, sc.GuildID, discord.ChannelTypeGuildStageVoice)
		if err := json.Unmarshal([]byte(payload), &stageCh); err == nil {
			client.Caches.AddChannel(stageCh)
		}
	}

	specs := make([]speech.HandoffSessionState, 0, len(h.Sessions))
	b.handoffMu.Lock()
	if b.handoffCleanTimer != nil {
		b.handoffCleanTimer.Stop()
		b.handoffCleanTimer = nil
	}
	b.handoffGen++
	b.handoffReattachLeft = 0
	b.handoffReattachDegraded = false
	b.handoffPending = true
	b.handoffFallback = false
	b.handoffSavedAt = h.SavedAt
	b.setBootMode(bootModeHandoffPending)
	clear(b.handoffSessions)
	for _, hs := range h.Sessions {
		if hs.GuildID == 0 || hs.VoiceChannelID == 0 || hs.TextChannelID == 0 {
			continue
		}
		b.handoffSessions[hs.GuildID] = hs
		b.lastSeen.Seed(hs.GuildID, hs.LastSeenMessages)

		// Ensure all persisted VC members + self voice state exist in disgo caches so
		// inspector.NonBotMemberCount / IsMemberInChannel stay accurate immediately after RESUME.
		vcID := hs.VoiceChannelID
		for _, uid := range hs.VCMemberIDs {
			if uid == 0 {
				continue
			}
			chID := vcID
			client.Caches.AddVoiceState(discord.VoiceState{
				GuildID:   hs.GuildID,
				ChannelID: &chID,
				UserID:    uid,
			})
		}
		if botUserID != 0 {
			chID := vcID
			client.Caches.AddVoiceState(discord.VoiceState{
				GuildID:   hs.GuildID,
				ChannelID: &chID,
				UserID:    botUserID,
				SessionID: hs.VoiceSessionID,
				SelfMute:  hs.SelfMute,
				SelfDeaf:  hs.SelfDeaf,
			})
		}

		specs = append(specs, speech.HandoffSessionState{
			GuildID:           hs.GuildID,
			VoiceChannelID:    hs.VoiceChannelID,
			TextChannelID:     hs.TextChannelID,
			AutoReadVCChat:    hs.AutoReadVCChat,
			SelfMute:          hs.SelfMute,
			SelfDeaf:          hs.SelfDeaf,
			VoiceSessionID:    hs.VoiceSessionID,
			VoiceEndpoint:     hs.VoiceEndpoint,
			VoiceToken:        hs.VoiceToken,
			VCMemberIDs:       hs.VCMemberIDs,
			PendingUtterances: hs.PendingUtterances,
			JoinedAt:          hs.JoinedAt,
		})
	}
	b.handoffMu.Unlock()

	if botUserID != 0 {
		b.pipeline.SetVoiceManager(client.VoiceManager, botUserID)
	}
	b.pipeline.SetInspector(disgoVoiceInspector{client: client})

	restored := b.pipeline.RestoreHandoffSessions(specs)
	b.logger.Info("prepared gateway session handoff restore",
		slog.Int("sessions", restored),
		slog.Int("processed_ids", len(h.ProcessedMessageIDs)),
		slog.Int("cached_voice_states", len(h.CachedVoiceStates)),
	)
}

// runHandoffLaneB runs local initialization (priority speaker prewarm, catalog sync,
// application metadata, emojis, and global command sync) in parallel while Lane A performs
// Gateway RESUME and Voice/DAVE handshakes.
func (b *Bot) runHandoffLaneB(ctx context.Context, client *bot.Client, h *HandoffState) {
	// Priority TTS warmup: sessions with PendingUtterances already started synthesizing chunk 0
	// inside RestoreHandoffSessions. When all restored VCs are idle and join prewarm is enabled,
	// warm only the first guild's default engine so SingleEngineMode never thrashes.
	if h != nil && len(h.Sessions) > 0 && !b.cfg.DisableJoinPrewarm {
		hasPending := false
		for _, hs := range h.Sessions {
			if len(hs.PendingUtterances) > 0 {
				hasPending = true
				break
			}
		}
		if !hasPending {
			firstGuild := h.Sessions[0].GuildID
			go b.prewarmGuildDefaultForHandoff(ctx, firstGuild)
		}
	}

	if b.vvSupervisor != nil {
		syncCtx, syncCancel := context.WithTimeout(ctx, 15*time.Second)
		if err := b.SyncEmbeddedCatalogOnStartup(syncCtx); err != nil && ctx.Err() == nil {
			b.logger.Warn("embedded voicevox background catalog sync failed", slog.Any("err", err))
		}
		syncCancel()
	}

	if client == nil || ctx.Err() != nil {
		return
	}
	b.syncAppAndCommands(ctx, client, false)
}

func (b *Bot) prewarmGuildDefaultForHandoff(ctx context.Context, guildID snowflake.ID) {
	if b.store == nil || guildID == 0 {
		return
	}
	lCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	cfg, err := b.settingsCache.GetGuildSettings(lCtx, b.store, guildID.String())
	cancel()
	if err != nil {
		return
	}
	switch cfg.DefaultProvider {
	case speech.ProviderVoicevox:
		b.runJoinPrewarm(guildID, cfg.StyleID)
	case speech.ProviderChibi:
		b.runChibiPrewarm(guildID)
	}
}

func (b *Bot) syncAppAndCommands(ctx context.Context, client *bot.Client, strict bool) error {
	app, err := client.Rest.GetCurrentApplication(rest.WithCtx(ctx))
	if err != nil {
		if strict {
			return err
		}
		b.logger.Warn("background GetCurrentApplication failed", slog.Any("err", err))
		return err
	}
	b.authz.SyncApplication(app)
	b.appID.Store(uint64(app.ID))
	b.appSynced.Store(true)
	if !b.shuttingDown.Load() {
		b.clientReady.Store(true)
	}
	b.pipeline.SetVoiceManager(client.VoiceManager, app.ID)

	emojiCtx, emojiCancel := context.WithTimeout(ctx, 10*time.Second)
	_ = b.emojis.Sync(emojiCtx, client.Rest, app.ID, appemoji.Specs())
	emojiCancel()

	if _, err := client.Rest.SetGlobalCommands(app.ID, buildSlashCommands(), rest.WithCtx(ctx)); err != nil {
		if strict {
			return err
		}
		b.logger.Warn("background SetGlobalCommands failed", slog.Any("err", err))
	}
	if b.cfg.OwnerGuildID != 0 {
		if _, err := client.Rest.SetGuildCommands(app.ID, b.cfg.OwnerGuildID, []discord.ApplicationCommandCreate{}, rest.WithCtx(ctx)); err != nil {
			b.logger.Warn("failed to clear legacy owner guild slash commands",
				slog.String("owner_guild_id", b.cfg.OwnerGuildID.String()),
				slog.Any("err", err),
			)
		}
	}
	return nil
}

func (b *Bot) onResumed(_ *events.Resumed) {
	b.handoffMu.Lock()
	if !b.handoffPending {
		b.handoffMu.Unlock()
		b.logger.Info("tts gateway resumed")
		return
	}
	b.handoffPending = false
	b.handoffFallback = false
	if b.handoffCleanTimer != nil {
		b.handoffCleanTimer.Stop()
		b.handoffCleanTimer = nil
	}
	guildIDs := make([]snowflake.ID, 0, len(b.handoffSessions))
	for gid := range b.handoffSessions {
		guildIDs = append(guildIDs, gid)
	}
	clear(b.handoffSessions)

	if b.shuttingDown.Load() {
		b.handoffMu.Unlock()
		return
	}
	b.handoffGen++
	gen := b.handoffGen
	if len(guildIDs) == 0 {
		b.handoffReattachLeft = 0
		b.handoffReattachDegraded = false
		b.setBootMode(bootModeHandoffResumed)
	} else {
		b.handoffReattachLeft = len(guildIDs)
		b.handoffReattachDegraded = false
	}
	b.handoffMu.Unlock()

	b.logger.Info("tts gateway resumed from deploy handoff", slog.Int("restored_sessions", len(guildIDs)))
	for _, gid := range guildIDs {
		guildID := gid
		go func() {
			rCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			seamless, err := b.pipeline.ReattachHandoffVoice(rCtx, guildID)
			if err != nil {
				b.logger.Warn("handoff voice reattach failed",
					slog.String("guild_id", guildID.String()),
					slog.Any("err", err),
				)
			}
			b.finishHandoffReattach(gen, seamless && err == nil)
		}()
	}
}

func (b *Bot) finishHandoffReattach(gen uint64, seamless bool) {
	b.handoffMu.Lock()
	defer b.handoffMu.Unlock()
	if b.handoffGen != gen || b.handoffReattachLeft <= 0 {
		return
	}
	if !seamless {
		b.handoffReattachDegraded = true
	}
	b.handoffReattachLeft--
	if b.handoffReattachLeft == 0 {
		if b.handoffReattachDegraded {
			b.setBootMode(bootModeHandoffFallback)
		} else {
			b.setBootMode(bootModeHandoffResumed)
		}
	}
}

func (b *Bot) handleHandoffReadyFallback() {
	b.handoffMu.Lock()
	if !b.handoffPending {
		b.handoffMu.Unlock()
		return
	}
	b.handoffGen++
	b.handoffReattachLeft = 0
	b.handoffReattachDegraded = false
	b.handoffPending = false
	b.handoffFallback = true
	b.setBootMode(bootModeHandoffFallback)
	pendingCount := len(b.handoffSessions)
	if b.handoffCleanTimer != nil {
		b.handoffCleanTimer.Stop()
	}
	if pendingCount > 0 {
		b.handoffCleanTimer = time.AfterFunc(handoffFallbackCleanupDelay, b.cleanupUnresolvedHandoffFallbacks)
	}
	b.handoffMu.Unlock()

	b.logger.Warn("gateway RESUME fell back to fresh IDENTIFY (INVALID_SESSION); using fallback VC reconnect + REST message recovery",
		slog.Int("pending_sessions", pendingCount),
	)
}

func (b *Bot) cleanupUnresolvedHandoffFallbacks() {
	if b.shuttingDown.Load() {
		return
	}
	b.handoffMu.Lock()
	if b.shuttingDown.Load() {
		b.handoffCleanTimer = nil
		b.handoffMu.Unlock()
		return
	}
	stale := make([]snowflake.ID, 0, len(b.handoffSessions))
	for gid := range b.handoffSessions {
		stale = append(stale, gid)
	}
	clear(b.handoffSessions)
	b.handoffFallback = false
	b.handoffCleanTimer = nil
	b.handoffMu.Unlock()

	for _, gid := range stale {
		b.logger.Info("cleaning up unresolved fallback handoff session (guild unavailable)",
			slog.String("guild_id", gid.String()),
		)
		b.pipeline.DiscardHandoffSession(gid)
	}
}

func (b *Bot) popHandoffFallbackSession(guildID snowflake.ID) (HandoffVoiceSession, bool) {
	b.handoffMu.Lock()
	defer b.handoffMu.Unlock()
	if !b.handoffFallback {
		return HandoffVoiceSession{}, false
	}
	hs, ok := b.handoffSessions[guildID]
	if !ok {
		return HandoffVoiceSession{}, false
	}
	delete(b.handoffSessions, guildID)
	if len(b.handoffSessions) == 0 {
		b.handoffFallback = false
		if b.handoffCleanTimer != nil {
			b.handoffCleanTimer.Stop()
			b.handoffCleanTimer = nil
		}
	}
	return hs, true
}

func (b *Bot) handleGuildReadyHandoffFallback(
	ctx context.Context,
	guildID snowflake.ID,
	hs HandoffVoiceSession,
	inspector speech.VoiceChannelInspector,
	members map[snowflake.ID]struct{},
	fetcher channelMessagesFetcher,
) {
	if b.store != nil {
		// Consume any SQLite backup row so autoReconnectGuild does not duplicate work.
		_, _ = b.store.PopActiveSession(ctx, guildID.String())
	}
	if (inspector != nil && inspector.IsStageChannel(hs.VoiceChannelID)) || len(members) == 0 {
		b.logger.Info("skipping fallback handoff reconnect; VC is empty or stage",
			slog.String("guild_id", guildID.String()),
			slog.String("voice_channel_id", hs.VoiceChannelID.String()),
		)
		b.pipeline.DiscardHandoffSession(guildID)
		return
	}

	if b.store != nil {
		if cfg, err := b.store.GetGuildSettings(ctx, guildID.String()); err == nil {
			b.pipeline.SetAutoReadVCChat(guildID, cfg.AutoReadTextInVoice)
		}
	}

	go func() {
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
// call per monitored channel when Gateway RESUME fell back to fresh IDENTIFY, deduplicating through
// b.msgDedup and skipping messages older than restRecoveryMaxAge (5 minutes). When no prior message
// was observed before shutdown, it synthesizes a timestamp snowflake anchored to handoffSavedAt/JoinedAt.
func (b *Bot) recoverMissedMessagesREST(
	ctx context.Context,
	fetcher channelMessagesFetcher,
	guildID snowflake.ID,
	hs HandoffVoiceSession,
) int {
	if fetcher == nil {
		return 0
	}

	autoReadTiV := hs.AutoReadVCChat
	if b.store != nil {
		if cfg, err := b.settingsCache.GetGuildSettings(ctx, b.store, guildID.String()); err == nil {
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

	b.handoffMu.Lock()
	savedAt := b.handoffSavedAt
	b.handoffMu.Unlock()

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

	recovered := 0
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
		if len(msgs) == 0 {
			continue
		}
		// Discord returns newest-to-oldest; sort ascending by snowflake ID for strict chronological playback.
		slices.SortFunc(msgs, func(a, b discord.Message) int {
			if a.ID < b.ID {
				return -1
			}
			if a.ID > b.ID {
				return 1
			}
			return 0
		})
		for _, msg := range msgs {
			if msg.ID <= afterID {
				continue
			}
			if !msg.CreatedAt.IsZero() && msg.CreatedAt.Before(cutoff) {
				continue
			}
			if b.handleIncomingGuildMessageWithID(
				guildID,
				chID,
				msg.ID,
				msg.Author.ID,
				msg.Author.Bot,
				msg.Author.System,
				msg.Content,
			) {
				recovered++
			}
		}
	}
	return recovered
}

func (b *Bot) buildHandoffState(client *bot.Client, lastAcceptedSeq int) (HandoffState, bool) {
	if client == nil || client.Gateway == nil {
		return HandoffState{}, false
	}
	sessIDPtr := client.Gateway.SessionID()
	seqPtr := client.Gateway.LastSequenceReceived()
	if sessIDPtr == nil || *sessIDPtr == "" || seqPtr == nil || *seqPtr <= 0 {
		return HandoffState{}, false
	}
	seq := *seqPtr
	// Never advance persisted sequence past the last event accepted by trackedEventDispatcher
	// before CloseAndWait froze ingestion; any later event will be replayed on RESUME and deduped.
	if lastAcceptedSeq > 0 && lastAcceptedSeq < seq {
		seq = lastAcceptedSeq
	}
	var resumeURL string
	if ptr := client.Gateway.ResumeURL(); ptr != nil {
		resumeURL = *ptr
	}

	botUserID := client.ID()
	var botUser *discord.OAuth2User
	if su, ok := client.Caches.SelfUser(); ok {
		suCopy := su
		botUser = &suCopy
		if botUserID == 0 {
			botUserID = su.ID
		}
	}
	if botUserID == 0 {
		botUserID = snowflake.ID(b.appID.Load())
	}
	if botUserID == 0 {
		botUserID = client.ApplicationID
	}

	pipeSnaps := b.pipeline.SnapshotForHandoff()
	sessions := make([]HandoffVoiceSession, 0, len(pipeSnaps))
	guildOrder := make([]snowflake.ID, 0, len(pipeSnaps))
	guildSeen := make(map[snowflake.ID]struct{}, len(pipeSnaps))
	for _, snap := range pipeSnaps {
		if _, dup := guildSeen[snap.GuildID]; !dup {
			guildSeen[snap.GuildID] = struct{}{}
			guildOrder = append(guildOrder, snap.GuildID)
		}
		memberSet := make(map[snowflake.ID]struct{}, len(snap.VCMemberIDs))
		for _, uid := range snap.VCMemberIDs {
			if uid != 0 && uid != botUserID {
				memberSet[uid] = struct{}{}
			}
		}
		if client.Caches != nil {
			for vs := range client.Caches.VoiceStates(snap.GuildID) {
				if vs.ChannelID == nil || *vs.ChannelID != snap.VoiceChannelID || vs.UserID == botUserID {
					continue
				}
				if m, ok := client.Caches.Member(snap.GuildID, vs.UserID); ok && m.User.Bot {
					continue
				}
				memberSet[vs.UserID] = struct{}{}
			}
		}
		members := make([]snowflake.ID, 0, len(memberSet))
		for uid := range memberSet {
			members = append(members, uid)
		}
		sessions = append(sessions, HandoffVoiceSession{
			GuildID:           snap.GuildID,
			VoiceChannelID:    snap.VoiceChannelID,
			TextChannelID:     snap.TextChannelID,
			AutoReadVCChat:    snap.AutoReadVCChat,
			SelfMute:          snap.SelfMute,
			SelfDeaf:          snap.SelfDeaf,
			VoiceSessionID:    snap.VoiceSessionID,
			VoiceEndpoint:     snap.VoiceEndpoint,
			VoiceToken:        snap.VoiceToken,
			VCMemberIDs:       members,
			LastSeenMessages:  b.lastSeen.GuildSnapshot(snap.GuildID),
			PendingUtterances: snap.PendingUtterances,
			JoinedAt:          snap.JoinedAt,
		})
	}

	guildMetas := b.guildMeta.All()
	for _, gm := range guildMetas {
		if gm.ID != 0 {
			if _, dup := guildSeen[gm.ID]; !dup {
				guildSeen[gm.ID] = struct{}{}
				guildOrder = append(guildOrder, gm.ID)
			}
		}
	}

	var cachedVS []HandoffVoiceState
	var stageChs []HandoffStageChannel
	if client.Caches != nil {
		// Prioritize active VC session guilds before idle guilds when enforcing maxCachedVoiceStates.
		for _, gid := range guildOrder {
			for vs := range client.Caches.VoiceStates(gid) {
				if len(cachedVS) >= maxCachedVoiceStates {
					break
				}
				if vs.ChannelID == nil || *vs.ChannelID == 0 || vs.UserID == 0 {
					continue
				}
				isBot := false
				if m, ok := client.Caches.Member(gid, vs.UserID); ok && m.User.Bot {
					isBot = true
				}
				cachedVS = append(cachedVS, HandoffVoiceState{
					GuildID:   gid,
					UserID:    vs.UserID,
					ChannelID: *vs.ChannelID,
					IsBot:     isBot,
				})
			}
			if len(cachedVS) >= maxCachedVoiceStates {
				break
			}
		}
		for ch := range client.Caches.Channels() {
			if ch.Type() == discord.ChannelTypeGuildStageVoice {
				stageChs = append(stageChs, HandoffStageChannel{
					GuildID:   ch.GuildID(),
					ChannelID: ch.ID(),
				})
			}
		}
	}

	return HandoffState{
		Version:   handoffStateVersion,
		SavedAt:   b.nowFn().UTC(),
		BotUserID: botUserID,
		BotUser:   botUser,
		Gateway: HandoffGatewayState{
			SessionID: *sessIDPtr,
			Sequence:  seq,
			ResumeURL: resumeURL,
		},
		Sessions:            sessions,
		CachedVoiceStates:   cachedVS,
		StageChannels:       stageChs,
		GuildMetas:          guildMetas,
		ProcessedMessageIDs: b.msgDedup.Snapshot(),
	}, true
}
