package bot

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

func (b *Bot) onReady(e *events.Ready) {
	b.logger.Info("tts logged in", slog.String("user", e.User.Tag()))
	client := e.Client()
	b.pipeline.SetVoiceManager(client.VoiceManager, e.User.ID)
	b.handleHandoffReadyFallback()

	if b.shouldSyncPresenceOnReady() {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), presenceSendTimeout)
			defer cancel()
			b.syncPendingPresence(ctx, client, true)
		}()
	}

	if b.appSynced.Load() {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if app, err := client.Rest.GetCurrentApplication(rest.WithCtx(ctx)); err == nil {
			b.authz.SyncApplication(app)
			b.appID.Store(uint64(app.ID))
			b.appSynced.Store(true)
		}
	}()
}

func (b *Bot) onGuildReady(e *events.GuildReady) {
	if e.Guild.ID == 0 || b.shuttingDown.Load() {
		return
	}
	b.guildMeta.UpsertCacheGuild(e.Guild)
	client := e.Client()
	guildID := e.Guild.ID
	collectMembers := func(vcID snowflake.ID) map[snowflake.ID]struct{} {
		members := make(map[snowflake.ID]struct{})
		for vs := range client.Caches.VoiceStates(guildID) {
			if vs.ChannelID == nil || *vs.ChannelID != vcID || vs.UserID == client.ID() {
				continue
			}
			if m, ok := client.Caches.Member(guildID, vs.UserID); ok && m.User.Bot {
				continue
			}
			members[vs.UserID] = struct{}{}
		}
		return members
	}

	if hs, ok := b.popHandoffFallbackSession(guildID); ok {
		// Begin buffering live MESSAGE_CREATE synchronously before launching REST recovery
		// so live messages arriving during the REST call merge in ascending snowflake ID order.
		if client.Rest != nil {
			b.dispatcher.BeginGuildRESTRecovery(guildID)
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			b.handleGuildReadyHandoffFallback(ctx, guildID, hs, disgoVoiceInspector{client: client}, collectMembers(hs.VoiceChannelID), client.Rest)
		}()
		return
	}

	if b.store == nil || !b.hasPendingActiveSession(guildID.String()) {
		return
	}

	go func() {
		if b.shuttingDown.Load() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = b.autoReconnectGuild(ctx, guildID, disgoVoiceInspector{client: client}, collectMembers)
	}()
}

func (b *Bot) onGuildJoin(e *events.GuildJoin) {
	if e.Guild.ID == 0 {
		return
	}
	_, existed := b.guildMeta.Get(e.Guild.ID)
	b.guildMeta.UpsertCacheGuild(e.Guild)
	if !existed {
		b.security.RecordGuildJoin(e.Guild.ID.String())
	}
}

func (b *Bot) onGuildUpdate(e *events.GuildUpdate) {
	if e.Guild.ID == 0 {
		return
	}
	b.guildMeta.UpdateGuild(e.Guild)
}

func (b *Bot) onGuildLeave(e *events.GuildLeave) {
	if e.GuildID == 0 {
		return
	}
	gid := e.GuildID.String()
	b.guildMeta.Delete(e.GuildID)
	b.dictCache.Invalidate(gid)
	b.lastSeen.DeleteGuild(e.GuildID)
	b.settingsCache.InvalidateGuild(gid)
	b.evictGuildChangelogSeen(gid)
	b.cancelGuildPrewarms(e.GuildID)
	b.pipeline.CleanupGuild(e.GuildID)
	b.security.RecordGuildLeave(gid)
}

// preloadPendingActiveSessions loads the set of guild IDs present in SQLite active_sessions
// once at startup so onGuildReady skips guilds without saved sessions in O(1) without spawning
// per-guild goroutines or issuing serial BEGIN IMMEDIATE transactions.
func (b *Bot) preloadPendingActiveSessions(ctx context.Context) {
	if b.store == nil || b.shuttingDown.Load() {
		return
	}
	b.activeSessMu.Lock()
	defer b.activeSessMu.Unlock()
	if b.pendingRestoreLoaded || b.shuttingDown.Load() {
		return
	}
	rows, err := b.store.ListActiveSessions(ctx)
	if err != nil {
		b.logger.Warn("failed to preload active tts sessions", slog.Any("err", err))
		return
	}
	m := make(map[string]struct{}, len(rows))
	for _, r := range rows {
		if r.GuildID != "" {
			m[r.GuildID] = struct{}{}
		}
	}
	b.pendingRestoreGuilds = m
	b.pendingRestoreLoaded = true
}

func (b *Bot) hasPendingActiveSession(guildID string) bool {
	if b.store == nil || guildID == "" || b.shuttingDown.Load() {
		return false
	}
	b.activeSessMu.Lock()
	if !b.pendingRestoreLoaded {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		rows, err := b.store.ListActiveSessions(ctx)
		cancel()
		if err != nil {
			b.activeSessMu.Unlock()
			b.logger.Warn("failed to lazy-load active tts sessions", slog.Any("err", err))
			return true
		}
		m := make(map[string]struct{}, len(rows))
		for _, r := range rows {
			if r.GuildID != "" {
				m[r.GuildID] = struct{}{}
			}
		}
		b.pendingRestoreGuilds = m
		b.pendingRestoreLoaded = true
	}
	_, ok := b.pendingRestoreGuilds[guildID]
	b.activeSessMu.Unlock()
	return ok
}

func (b *Bot) popActiveSessionIfRunning(ctx context.Context, guildID string) (*store.ActiveSession, error) {
	if b.store == nil || b.shuttingDown.Load() {
		return nil, nil
	}
	b.activeSessMu.Lock()
	defer b.activeSessMu.Unlock()
	if b.shuttingDown.Load() {
		return nil, nil
	}
	if b.pendingRestoreGuilds != nil {
		delete(b.pendingRestoreGuilds, guildID)
	}
	return b.store.PopActiveSession(ctx, guildID)
}

func (b *Bot) autoReconnectGuild(
	ctx context.Context,
	guildID snowflake.ID,
	inspector speech.VoiceChannelInspector,
	initialMembers func(vcID snowflake.ID) map[snowflake.ID]struct{},
) (bool, error) {
	if b.store == nil || b.shuttingDown.Load() {
		return false, nil
	}
	saved, err := b.popActiveSessionIfRunning(ctx, guildID.String())
	if err != nil {
		b.logger.Warn("failed to pop saved tts session", slog.String("guild_id", guildID.String()), slog.Any("err", err))
		return false, err
	}
	if saved == nil {
		return false, nil
	}
	if b.nowFn().UTC().Unix()-saved.SavedAt.Unix() > autoReconnectMaxAgeS {
		b.logger.Info("skipping stale saved tts session",
			slog.String("guild_id", guildID.String()),
			slog.Time("saved_at", saved.SavedAt),
		)
		return false, nil
	}

	vcID, err := snowflake.Parse(saved.VoiceChannelID)
	if err != nil || vcID == 0 {
		return false, fmt.Errorf("invalid saved voice_channel_id %q", saved.VoiceChannelID)
	}
	tcID, err := snowflake.Parse(saved.TextChannelID)
	if err != nil || tcID == 0 {
		return false, fmt.Errorf("invalid saved text_channel_id %q", saved.TextChannelID)
	}
	if inspector != nil && inspector.IsStageChannel(vcID) {
		return false, nil
	}

	var members map[snowflake.ID]struct{}
	if initialMembers != nil {
		members = initialMembers(vcID)
	}
	if len(members) == 0 {
		b.logger.Info("skipping auto-reconnect; no non-bot members in VC",
			slog.String("guild_id", guildID.String()),
			slog.String("voice_channel_id", vcID.String()),
		)
		return false, nil
	}

	joined, err := b.pipeline.JoinIfNotConnected(context.Background(), guildID, vcID, tcID, members, func(openErr error) {
		if openErr != nil {
			b.logger.Error("auto-reconnect voice open failed", slog.String("guild_id", guildID.String()), slog.Any("err", openErr))
		}
	})
	if err != nil {
		b.logger.Warn("auto-reconnect join failed", slog.String("guild_id", guildID.String()), slog.Any("err", err))
		return false, err
	}
	if !joined {
		return false, nil
	}
	if cfg, err := b.loadGuildSettings(ctx, guildID.String()); err == nil {
		b.pipeline.SetAutoReadVCChat(guildID, cfg.AutoReadTextInVoice)
	} else {
		b.pipeline.SetAutoReadVCChat(guildID, false)
	}
	b.logger.Info("auto-reconnected tts session after restart",
		slog.String("guild_id", guildID.String()),
		slog.String("voice_channel_id", vcID.String()),
		slog.String("text_channel_id", tcID.String()),
	)
	return true, nil
}

func (b *Bot) onGuildVoiceStateUpdate(e *events.GuildVoiceStateUpdate) {
	if e.VoiceState.GuildID == 0 {
		return
	}
	b.pipeline.HandleVoiceStateUpdate(e.VoiceState, e.Member.User.Bot)
}

func (b *Bot) onVoiceServerUpdate(e *events.VoiceServerUpdate) {
	if e.GuildID == 0 {
		return
	}
	b.pipeline.HandleVoiceServerUpdate(e.GuildID, e.Endpoint, e.Token)
}

func shouldIgnoreTTSMessage(raw string) bool {
	content := strings.TrimSpace(raw)
	if content == "" {
		return true
	}
	return strings.HasPrefix(content, "/") || strings.HasPrefix(content, ";") || strings.HasPrefix(content, "；")
}

func (b *Bot) onGuildMessageCreate(e *events.GuildMessageCreate) {
	b.handleIncomingGuildMessageWithID(
		e.GuildID,
		e.ChannelID,
		e.Message.ID,
		e.Message.Author.ID,
		e.Message.Author.Bot,
		e.Message.Author.System,
		e.Message.Content,
	)
}

func (b *Bot) handleIncomingGuildMessageWithID(guildID, channelID, messageID, authorID snowflake.ID, isBot, isSystem bool, rawContent string) bool {
	if guildID == 0 {
		return false
	}
	vcID, monitoredTC, connected := b.pipeline.MonitoredChannels(guildID)
	if !connected {
		return false
	}
	// Fast-path channel filter before string sanitization or SQLite access.
	if !speech.ShouldMonitorChannel(vcID, monitoredTC, channelID, true) {
		return false
	}
	if isBot || isSystem {
		if messageID != 0 {
			b.lastSeen.Record(guildID, channelID, messageID)
		}
		return false
	}
	content := strings.TrimSpace(rawContent)
	if shouldIgnoreTTSMessage(content) {
		if messageID != 0 {
			b.lastSeen.Record(guildID, channelID, messageID)
		}
		return false
	}
	if messageID != 0 && b.msgDedup.Has(messageID) {
		return false
	}

	// Bound DB lookups by CloseAndWait's deadline once CloseAndWait starts (never during WaitDrain).
	ctx, cancel := b.dispatcher.handlerDBContext(3 * time.Second)
	guildStr := guildID.String()
	req, guildCfg, _, err := b.resolveOrAssignUserSynthesisRequest(ctx, guildStr, authorID.String())
	if err != nil {
		if ctx.Err() != nil {
			// Aborted by timeout / CloseAndWait deadline: leave lastSeen & msgDedup untouched
			// so Gateway RESUME (from min(inFlightSeq)-1) or REST fallback replays this message.
			cancel()
			return false
		}
		b.logger.Warn("tts settings lookup failed; disabling TiV fallback for this message",
			slog.String("guild_id", guildStr),
			slog.Any("err", err),
		)
		guildCfg.AutoReadTextInVoice = false
	}
	if !speech.ShouldMonitorChannel(vcID, monitoredTC, channelID, guildCfg.AutoReadTextInVoice) {
		cancel()
		if messageID != 0 {
			b.lastSeen.Record(guildID, channelID, messageID)
		}
		return false
	}
	if guildCfg.ReadVCMembersOnly && !b.pipeline.IsMemberInVC(guildID, authorID) {
		cancel()
		if messageID != 0 {
			b.lastSeen.Record(guildID, channelID, messageID)
		}
		return false
	}
	dictRules := b.dictCache.Get(ctx, guildStr)
	dbCanceled := ctx.Err() != nil
	cancel()
	if dbCanceled {
		return false
	}

	if !b.msgDedup.Add(messageID) {
		if messageID != 0 {
			b.lastSeen.Record(guildID, channelID, messageID)
		}
		return false
	}
	if _, err := b.pipeline.EnqueueTextWithMessageID(
		guildID,
		channelID,
		messageID,
		content,
		req,
		dictRules,
		guildCfg.MaxChars,
		guildCfg.AutoReadTextInVoice,
	); err != nil {
		b.security.RecordTTSEnqueueError(guildStr, "enqueue_failed")
		b.logger.Warn("failed to enqueue tts text",
			slog.String("guild_id", guildStr),
			slog.Any("err", err),
		)
		return false
	}
	if messageID != 0 {
		b.lastSeen.Record(guildID, channelID, messageID)
	}
	return true
}

func (b *Bot) invalidateGuildSettings(guildID string) {
	b.settingsCache.InvalidateGuild(guildID)
}

func (b *Bot) invalidateUserPref(guildID, userID string) {
	b.settingsCache.InvalidateUser(guildID, userID)
}

func (b *Bot) cancelGuildPrewarms(guildID snowflake.ID) {
	b.prewarmCoord.cancelGuildPrewarms(guildID)
}

func (b *Bot) cancelAllPrewarms() {
	b.prewarmCoord.cancelAllPrewarms()
}

func (b *Bot) runChibiPrewarm(guildID snowflake.ID) bool {
	return b.prewarmCoord.runChibiPrewarm(guildID)
}

// handleJoinPrewarm warms ONLY the /join caller's voice model asynchronously when using chibi or voicevox.
// Cooldown is stamped ONLY after /v1/prewarm succeeds (inside VoicevoxClient.Prewarm).
// When the caller uses openjtalk or chibi, zero requests are sent so voicevox-go stays asleep.
func (b *Bot) handleJoinPrewarm(guildID, callerID snowflake.ID) {
	if b.cfg.DisableJoinPrewarm {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	req, _, _, err := b.resolveUserSynthesisRequest(ctx, guildID.String(), callerID.String())
	cancel()
	if err != nil {
		b.logger.Debug("skipping caller /join prewarm due to settings lookup error",
			slog.String("guild_id", guildID.String()),
			slog.Any("err", err),
		)
		return
	}

	if req.Provider == speech.ProviderChibi {
		go b.runChibiPrewarm(guildID)
		return
	}
	if req.Provider != speech.ProviderVoicevox {
		return
	}
	styleID := req.StyleID

	go b.runJoinPrewarm(guildID, styleID)
}

func (b *Bot) runJoinPrewarm(guildID snowflake.ID, styleID int) {
	b.prewarmCoord.runJoinPrewarm(guildID, styleID)
}

type disgoVoiceInspector struct {
	client *bot.Client
}

func (d disgoVoiceInspector) IsStageChannel(channelID snowflake.ID) bool {
	if d.client == nil || channelID == 0 {
		return false
	}
	ch, ok := d.client.Caches.Channel(channelID)
	return ok && ch.Type() == discord.ChannelTypeGuildStageVoice
}

func (d disgoVoiceInspector) NonBotMemberCount(guildID, channelID snowflake.ID) (int, bool) {
	if d.client == nil || guildID == 0 || channelID == 0 {
		return 0, false
	}
	count := 0
	for vs := range d.client.Caches.VoiceStates(guildID) {
		if vs.ChannelID == nil || *vs.ChannelID != channelID || vs.UserID == d.client.ID() {
			continue
		}
		if m, ok := d.client.Caches.Member(guildID, vs.UserID); ok && m.User.Bot {
			continue
		}
		count++
	}
	return count, true
}

func (d disgoVoiceInspector) IsMemberInChannel(guildID, channelID, userID snowflake.ID) (bool, bool) {
	if d.client == nil || guildID == 0 || channelID == 0 || userID == 0 {
		return false, false
	}
	vs, ok := d.client.Caches.VoiceState(guildID, userID)
	if !ok || vs.ChannelID == nil {
		return false, true
	}
	return *vs.ChannelID == channelID, true
}
