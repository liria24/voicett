package bot

import (
	"context"
	"log/slog"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/appemoji"
	"github.com/liria24/voicett/internal/speech"
)

// handoffStageChannel implements discord.GuildChannel without fmt.Sprintf + json.Unmarshal
// reflection overhead when hydrating Stage channels into disgo's channel cache after RESUME.
type handoffStageChannel struct {
	discord.GuildStageVoiceChannel
	id      snowflake.ID
	guildID snowflake.ID
}

func (c handoffStageChannel) ID() snowflake.ID      { return c.id }
func (c handoffStageChannel) GuildID() snowflake.ID { return c.guildID }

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
	if h.PresencePending {
		b.presence.pending.Store(true)
	}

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

	stageRestored := 0
	for _, sc := range h.StageChannels {
		if stageRestored >= maxCachedStageChannels {
			break
		}
		if sc.GuildID == 0 || sc.ChannelID == 0 {
			continue
		}
		client.Caches.AddChannel(handoffStageChannel{
			id:      sc.ChannelID,
			guildID: sc.GuildID,
		})
		stageRestored++
	}

	validSessions := make([]HandoffVoiceSession, 0, len(h.Sessions))
	specs := make([]speech.HandoffSessionState, 0, len(h.Sessions))
	for _, hs := range h.Sessions {
		if hs.GuildID == 0 || hs.VoiceChannelID == 0 || hs.TextChannelID == 0 {
			continue
		}
		validSessions = append(validSessions, hs)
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
	b.handoff.BeginPending(h.SavedAt, validSessions)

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
	b.syncAppAndCommandsWithRetry(ctx, client, []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second})
}

func (b *Bot) syncAppAndCommandsWithRetry(ctx context.Context, client *bot.Client, backoffs []time.Duration) {
	if client == nil {
		return
	}
	for attempt := 0; attempt <= len(backoffs); attempt++ {
		if ctx.Err() != nil || b.shuttingDown.Load() {
			return
		}
		if err := b.syncAppAndCommands(ctx, client, false); err == nil {
			return
		}
		if attempt == len(backoffs) {
			return
		}
		delay := backoffs[attempt]
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (b *Bot) prewarmGuildDefaultForHandoff(ctx context.Context, guildID snowflake.ID) {
	if b.store == nil || guildID == 0 {
		return
	}
	lCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	cfg, err := b.loadGuildSettings(lCtx, guildID.String())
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
	b.setClientReadyIfRunning(true)
	b.pipeline.SetVoiceManager(client.VoiceManager, app.ID)

	emojiCtx, emojiCancel := context.WithTimeout(ctx, 10*time.Second)
	_ = b.emojis.Sync(emojiCtx, client.Rest, app.ID, appemoji.Specs())
	emojiCancel()

	if _, err := client.Rest.SetGlobalCommands(app.ID, buildSlashCommands(), rest.WithCtx(ctx)); err != nil {
		if strict {
			return err
		}
		b.logger.Warn("background SetGlobalCommands failed", slog.Any("err", err))
		return err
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
				if len(stageChs) >= maxCachedStageChannels {
					break
				}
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
		PresencePending:     b.presence.pending.Load(),
	}, true
}
