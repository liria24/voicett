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

func collectVCMembers(client *bot.Client, guildID, vcID snowflake.ID) (map[snowflake.ID]struct{}, []vcMemberVoiceState) {
	members := make(map[snowflake.ID]struct{})
	states := make([]vcMemberVoiceState, 0, 8)
	for vs := range client.Caches.VoiceStates(guildID) {
		if vs.ChannelID == nil || *vs.ChannelID != vcID || vs.UserID == client.ID() {
			continue
		}
		if m, ok := client.Caches.Member(guildID, vs.UserID); ok && m.User.Bot {
			continue
		}
		members[vs.UserID] = struct{}{}
		states = append(states, vcMemberVoiceState{
			UserID:   vs.UserID,
			SelfMute: vs.SelfMute,
			Mute:     vs.GuildMute,
			SelfDeaf: vs.SelfDeaf,
			Deaf:     vs.GuildDeaf,
		})
	}
	return members, states
}

func (b *Bot) onGuildReady(e *events.GuildReady) {
	if e.Guild.ID == 0 || b.shuttingDown.Load() {
		return
	}
	b.guildMeta.UpsertCacheGuild(e.Guild)
	b.clearGuildDepartureIfPresent(e.Guild.ID, true)
	client := e.Client()
	guildID := e.Guild.ID
	collectMembers := func(vcID snowflake.ID) map[snowflake.ID]struct{} {
		members, _ := collectVCMembers(client, guildID, vcID)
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
	b.clearGuildDepartureIfPresent(e.Guild.ID, false)
	if !existed {
		b.security.RecordGuildJoin(b.pseudonymizeDiscordGuildID(e.Guild.ID))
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
	now := b.nowFn().UTC()
	b.guildMeta.Delete(e.GuildID)
	b.dictCache.Invalidate(gid)
	b.lastSeen.DeleteGuild(e.GuildID)
	b.settingsCache.InvalidateGuild(gid)
	b.evictGuildChangelogSeen(gid)
	b.cancelGuildPrewarms(e.GuildID)
	dCtx, dCancel := context.WithTimeout(context.Background(), 2*time.Second)
	b.predictor.DeleteGuild(dCtx, gid)
	b.recordGuildDeparture(dCtx, e.GuildID, now)
	dCancel()
	b.pipeline.CleanupGuild(e.GuildID)
	b.security.RecordGuildLeave(b.pseudonymizeDiscordGuildID(e.GuildID))
}

func (b *Bot) loadPendingActiveSessionsLocked(ctx context.Context) error {
	rows, err := b.store.ListActiveSessions(ctx)
	if err != nil {
		return err
	}
	m := make(map[string]struct{}, len(rows))
	for _, r := range rows {
		if r.GuildID != "" {
			m[r.GuildID] = struct{}{}
		}
	}
	b.pendingRestoreGuilds = m
	b.pendingRestoreLoaded = true
	return nil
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
	if err := b.loadPendingActiveSessionsLocked(ctx); err != nil {
		b.logger.Warn("failed to preload active tts sessions", slog.Any("err", err))
	}
}

func (b *Bot) hasPendingActiveSession(guildID string) bool {
	if b.store == nil || guildID == "" || b.shuttingDown.Load() {
		return false
	}
	b.activeSessMu.Lock()
	defer b.activeSessMu.Unlock()
	if !b.pendingRestoreLoaded {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := b.loadPendingActiveSessionsLocked(ctx)
		cancel()
		if err != nil {
			b.logger.Warn("failed to lazy-load active tts sessions", slog.Any("err", err))
			return true
		}
	}
	_, ok := b.pendingRestoreGuilds[guildID]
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
	if banned, key := b.isDiscordGuildBanned(guildID, store.BanScopeTTS); banned {
		b.security.RecordBanBlocked(store.SubjectTypeDiscordGuild, key, "auto_reconnect")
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

	if b.cfg.DisableJoinPrewarm || e.Member.User.Bot || b.shuttingDown.Load() {
		return
	}
	if e.VoiceState.UserID == 0 || e.VoiceState.UserID == b.pipeline.BotUserIDFast() {
		return
	}
	vcID, _, connected := b.pipeline.MonitoredChannels(e.VoiceState.GuildID)
	if !connected || e.VoiceState.ChannelID == nil || *e.VoiceState.ChannelID != vcID {
		return
	}
	isMuted := e.VoiceState.SelfMute || e.VoiceState.GuildMute
	isDeaf := e.VoiceState.SelfDeaf || e.VoiceState.GuildDeaf
	if !isMuted || isDeaf {
		return
	}
	joinedBotVC := e.OldVoiceState.ChannelID == nil || *e.OldVoiceState.ChannelID != vcID
	wasMuted := e.OldVoiceState.SelfMute || e.OldVoiceState.GuildMute
	if joinedBotVC || !wasMuted {
		gid, uid := e.VoiceState.GuildID, e.VoiceState.UserID
		go b.handleVCStatePrewarm(gid, uid)
	}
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
	if b.checkDiscordInteractionBan(&guildID, authorID, store.BanScopeTTS, "tts_message") {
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
		b.security.RecordTTSEnqueueError(b.pseudonymizeDiscordGuildID(guildID), "enqueue_failed")
		b.logger.Warn("failed to enqueue tts text",
			slog.String("guild_key", b.pseudonymizeDiscordGuildID(guildID)),
			slog.Any("err", err),
		)
		return false
	}
	if messageID != 0 {
		b.lastSeen.Record(guildID, channelID, messageID)
	}
	b.predictor.RecordUsage(guildStr, authorID.String())
	b.prewarmCoord.ObserveSynthesis(guildID, req)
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
	return b.prewarmCoord.runChibiPrewarm(guildID, speech.PrewarmSourceJoinPredict)
}

func (b *Bot) prewarmSingleRequest(guildID snowflake.ID, prewarmSource string, req speech.SynthesisRequest, prefSource string) {
	if b.shuttingDown.Load() || guildID == 0 {
		return
	}
	switch req.Provider {
	case speech.ProviderChibi:
		b.prewarmCoord.runChibiPrewarm(guildID, prewarmSource)
	case speech.ProviderVoicevox:
		if prefSource == "guild_auto_pending" {
			return
		}
		b.prewarmCoord.runVoicevoxPrewarm(guildID, prewarmSource, []int{req.StyleID})
	}
}

// handleJoinPrewarm warms the caller's voice model asynchronously when member states are unavailable.
func (b *Bot) handleJoinPrewarm(guildID, callerID snowflake.ID) {
	var members []vcMemberVoiceState
	if callerID != 0 {
		members = []vcMemberVoiceState{{UserID: callerID}}
	}
	b.handleJoinPrewarmWithMembers(guildID, callerID, members)
}

// handleJoinPrewarmWithMembers ranks VC members by mute state + EWMA usage history + explicit prefs
// and warms up to 2 distinct styles within the top candidate's engine (never waking competing engines).
func (b *Bot) handleJoinPrewarmWithMembers(guildID, callerID snowflake.ID, members []vcMemberVoiceState) {
	if b.cfg.DisableJoinPrewarm || guildID == 0 {
		return
	}
	if len(members) == 0 && callerID != 0 {
		members = []vcMemberVoiceState{{UserID: callerID}}
	}
	if len(members) == 0 {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	guildStr := guildID.String()
	b.predictor.EnsureGuildLoaded(ctx, guildStr)

	candidates := b.predictor.RankCandidates(guildStr, callerID, members, func(uid snowflake.ID) (speech.SynthesisRequest, string, bool) {
		req, _, source, err := b.resolveUserSynthesisRequest(ctx, guildStr, uid.String())
		if err != nil {
			b.logger.Debug("skipping member in /join predictive prewarm due to settings lookup error",
				slog.String("guild_id", guildStr),
				slog.Any("err", err),
			)
			return speech.SynthesisRequest{}, "", false
		}
		return req, source, true
	})
	if len(candidates) == 0 {
		return
	}

	// Pick top eligible heavy-engine candidate; skip VOICEVOX guild_auto_pending (unknown VVM until first speech).
	var (
		selectedProvider string
		voicevoxStyles   []int
	)
	for _, cand := range candidates {
		if cand.Score <= 0 && cand.UserID != callerID {
			continue
		}
		switch cand.Req.Provider {
		case speech.ProviderChibi:
			if selectedProvider == "" {
				selectedProvider = speech.ProviderChibi
			}
		case speech.ProviderVoicevox:
			if cand.Source == "guild_auto_pending" {
				continue
			}
			if selectedProvider == "" {
				selectedProvider = speech.ProviderVoicevox
			}
			if selectedProvider != speech.ProviderVoicevox {
				continue
			}
			dup := false
			for _, sid := range voicevoxStyles {
				if sid == cand.Req.StyleID {
					dup = true
					break
				}
			}
			if !dup {
				voicevoxStyles = append(voicevoxStyles, cand.Req.StyleID)
			}
			if len(voicevoxStyles) >= maxPrewarmStylesPerBatch {
				break
			}
		default:
			// Open JTalk stays asleep / needs no heavy prewarm; do not wake VOICEVOX/Chibi if #1 uses OJT unless another member has higher score.
			if selectedProvider == "" {
				return
			}
		}
		if selectedProvider == speech.ProviderChibi {
			break
		}
	}

	switch selectedProvider {
	case speech.ProviderChibi:
		go b.prewarmCoord.runChibiPrewarm(guildID, speech.PrewarmSourceJoinPredict)
	case speech.ProviderVoicevox:
		if len(voicevoxStyles) > 0 {
			go b.prewarmCoord.runVoicevoxPrewarm(guildID, speech.PrewarmSourceJoinPredict, voicevoxStyles)
		}
	}
}

func (b *Bot) handleVCStatePrewarm(guildID, userID snowflake.ID) {
	if b.cfg.DisableJoinPrewarm || b.shuttingDown.Load() || guildID == 0 || userID == 0 {
		return
	}
	if banned, _ := b.isDiscordGuildBanned(guildID, store.BanScopeTTS); banned {
		return
	}
	if banned, _ := b.isDiscordUserBanned(userID, store.BanScopeTTS); banned {
		return
	}
	if !b.prewarmCoord.AllowVCJoinPrewarm(guildID) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	req, _, source, err := b.resolveUserSynthesisRequest(ctx, guildID.String(), userID.String())
	cancel()
	if err != nil {
		return
	}
	b.prewarmSingleRequest(guildID, speech.PrewarmSourceVCJoin, req, source)
}

func (b *Bot) handleTypingPrewarm(guildID, channelID, userID snowflake.ID) {
	if b.cfg.DisableTypingPrewarm || b.shuttingDown.Load() || guildID == 0 || channelID == 0 || userID == 0 {
		return
	}
	if banned, _ := b.isDiscordGuildBanned(guildID, store.BanScopeTTS); banned {
		return
	}
	if banned, _ := b.isDiscordUserBanned(userID, store.BanScopeTTS); banned {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	req, guildCfg, source, err := b.resolveUserSynthesisRequest(ctx, guildID.String(), userID.String())
	cancel()
	if err != nil {
		return
	}
	vcID, monitoredTC, connected := b.pipeline.MonitoredChannels(guildID)
	if !connected || !speech.ShouldMonitorChannel(vcID, monitoredTC, channelID, guildCfg.AutoReadTextInVoice) {
		return
	}
	if guildCfg.ReadVCMembersOnly && !b.pipeline.IsMemberInVC(guildID, userID) {
		return
	}
	b.prewarmSingleRequest(guildID, speech.PrewarmSourceTyping, req, source)
}

func (b *Bot) handleVoiceChangePrewarm(guildID snowflake.ID, req speech.SynthesisRequest) {
	if b.cfg.DisableJoinPrewarm || b.shuttingDown.Load() || guildID == 0 {
		return
	}
	if !b.pipeline.HasGuildSessionFast(guildID) {
		return
	}
	go b.prewarmSingleRequest(guildID, speech.PrewarmSourceVoiceChange, req, "explicit")
}

func (b *Bot) handleQueueNextPrewarm(guildID snowflake.ID, next speech.UtteranceTask) {
	if b.shuttingDown.Load() || guildID == 0 {
		return
	}
	b.prewarmSingleRequest(guildID, speech.PrewarmSourceQueueNext, next.Request, "queued")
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
