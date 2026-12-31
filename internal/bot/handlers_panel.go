package bot

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/liria24/voicett/internal/discordx"
	"github.com/liria24/voicett/internal/guildguard"
	"github.com/liria24/voicett/internal/guildprofile"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
	ttsui "github.com/liria24/voicett/internal/ui"
)

func botAvatarURL(client *bot.Client) string {
	return discordx.SelfAvatarURL(client)
}

func (b *Bot) newComponentRouter() *discordx.ComponentRouter {
	r := discordx.NewComponentRouter()

	// Join control panel actions
	r.HandleComponent(ttsui.CustomIDJoinSkip, b.handleJoinSkip)
	r.HandleComponent(ttsui.CustomIDJoinSkipAll, b.handleJoinSkipAll)
	r.HandleComponent(ttsui.CustomIDJoinLeave, b.handleJoinLeave)
	r.HandleComponent(ttsui.CustomIDJoinOpenVoice, b.handleJoinOpenVoice)
	r.HandleComponent(ttsui.CustomIDJoinOpenDict, b.handleJoinOpenDict)
	r.HandleComponent(ttsui.CustomIDJoinOpenSettings, b.handleJoinOpenSettings)
	r.HandleComponent(ttsui.CustomIDJoinOpenChangelog, b.handleJoinOpenChangelog)
	r.HandleComponent(ttsui.CustomIDJoinNoticeChangelog, b.handleJoinOpenChangelog)
	r.HandleComponent(ttsui.CustomIDJoinOpenHelp, b.handleJoinOpenHelp)

	// Changelog viewer pagination & official Discord release flows
	r.HandleComponentPrefix(ttsui.CustomIDChangelogPagePrefix, b.handleChangelogPage)
	r.HandleComponentPrefix(ttsui.CustomIDChangelogTranslatePrefix, b.handleChangelogTranslate)
	r.HandleComponentPrefix(ttsui.CustomIDChangelogReviewPublishPrefix, b.handleChangelogReviewPublish)
	r.HandleComponentPrefix(ttsui.CustomIDChangelogConfirmPublishPrefix, b.handleChangelogConfirmPublish)
	r.HandleComponentPrefix(ttsui.CustomIDChangelogCancelPublishPrefix, b.handleChangelogCancelPublish)

	// Voice settings card
	r.HandleComponent(ttsui.CustomIDVoiceEdit, b.handleVoiceEditOpen)
	r.HandleComponent(ttsui.CustomIDVoiceReroll, b.handleVoiceReroll)
	r.HandleComponent(ttsui.CustomIDVoiceToggleProvider, b.handleVoiceToggleProvider)
	r.HandleComponent(ttsui.CustomIDVoiceResetGuild, b.handleVoiceReset)
	r.HandleComponent(ttsui.CustomIDVoiceResetGlobal, b.handleVoiceReset)
	r.HandleComponent(ttsui.CustomIDVoiceResetAll, b.handleVoiceReset)
	r.HandleComponent(ttsui.CustomIDVoiceSelectProvider, b.handleVoiceSelectProvider)
	r.HandleComponent(ttsui.CustomIDVoiceSelect, b.handleVoiceSelectVoice)
	r.HandleComponent(ttsui.CustomIDVoiceSelectSpeaker, b.handleVoiceSelectVoice)

	// Guild settings card & profile
	r.HandleComponent(ttsui.CustomIDSettingsEdit, b.handleSettingsEditOpen)
	r.HandleComponent(ttsui.CustomIDSettingsOpenProfile, b.handleSettingsOpenProfile)
	r.HandleComponent(ttsui.CustomIDSettingsToggleProvider, b.handleSettingsToggleProvider)
	r.HandleComponent(ttsui.CustomIDSettingsSelectProvider, b.handleSettingsSelectProvider)
	r.HandleComponent(ttsui.CustomIDSettingsSelectVoice, b.handleSettingsSelectVoice)
	r.HandleComponent(ttsui.CustomIDSettingsSelectSpeaker, b.handleSettingsSelectVoice)
	r.HandleComponent(guildprofile.CustomIDEdit(voicettProfilePrefix), b.handleProfileComponent)
	r.HandleComponent(guildprofile.CustomIDAutoBio(voicettProfilePrefix), b.handleProfileComponent)
	r.HandleComponent(guildprofile.CustomIDReset(voicettProfilePrefix), b.handleProfileComponent)

	// Dictionary list card
	r.HandleComponentPrefix(ttsui.CustomIDDictAddPrefix, b.handleDictAddOpen)
	r.HandleComponentPrefix(ttsui.CustomIDDictRemovePrefix, b.handleDictRemoveOpen)
	r.HandleComponentPrefix(ttsui.CustomIDDictPagePrefix, b.handleDictPage)
	r.HandleComponentPrefix(ttsui.CustomIDDictRefreshPrefix, b.handleDictRefresh)

	// Modal submissions
	r.HandleModal(ttsui.CustomIDModalVoiceEdit, b.handleVoiceEditModalSubmit)
	r.HandleModal(ttsui.CustomIDModalSettingsEdit, b.handleSettingsEditModalSubmit)
	r.HandleModal(guildprofile.CustomIDModal(voicettProfilePrefix), b.handleProfileModalSubmit)
	r.HandleModal(ttsui.CustomIDModalFeedback, b.handleFeedbackModalSubmit)
	r.HandleModalPrefix(ttsui.CustomIDModalDictAddPrefix, b.handleDictAddModalSubmit)
	r.HandleModalPrefix(ttsui.CustomIDModalDictRemovePrefix, b.handleDictRemoveModalSubmit)

	return r
}

func componentCustomID(e *events.ComponentInteractionCreate) (string, bool) {
	switch d := e.Data.(type) {
	case discord.ButtonInteractionData:
		return d.CustomID(), true
	case discord.MenuActionItemInteractionData:
		return d.CustomID(), true
	case discord.StringSelectMenuInteractionData:
		if len(d.Values) == 0 {
			return "", false
		}
		return d.CustomID(), true
	default:
		return "", false
	}
}

func (b *Bot) handleComponent(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	if err := guildguard.RequireGuild(e.GuildID()); err != nil {
		b.recordDMRejected(e.User().ID, "component")
		_ = e.CreateMessage(discord.NewMessageCreate().WithContent(i18n.Catalog(loc).ErrGuildOnly).WithEphemeral(true))
		return
	}
	customID, ok := componentCustomID(e)
	if !ok {
		return
	}
	if customID != ttsui.CustomIDJoinOpenHelp && b.checkDiscordInteractionBan(e.GuildID(), e.User().ID, store.BanScopeTTS, "component") {
		b.replyComponentEphemeral(e, i18n.Catalog(loc).ErrAccessRestricted)
		return
	}
	b.componentRouter.DispatchComponent(customID, e)
}

func (b *Bot) handleModalSubmit(e *events.ModalSubmitInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	if err := guildguard.RequireGuild(e.GuildID()); err != nil {
		b.recordDMRejected(e.User().ID, "modal")
		_ = e.CreateMessage(discord.NewMessageCreate().WithContent(i18n.Catalog(loc).ErrGuildOnly).WithEphemeral(true))
		return
	}
	scope := store.BanScopeTTS
	surface := "modal"
	if e.Data.CustomID == ttsui.CustomIDModalFeedback {
		scope = store.BanScopeFeedback
		surface = "modal_feedback"
	}
	if b.checkDiscordInteractionBan(e.GuildID(), e.User().ID, scope, surface) {
		b.replyModalEphemeral(e, i18n.Catalog(loc).ErrAccessRestricted)
		return
	}
	b.componentRouter.DispatchModal(e.Data.CustomID, e)
}

func (b *Bot) handleJoinSkip(e *events.ComponentInteractionCreate) {
	b.handleJoinSkipAction(e, false)
}

func (b *Bot) handleJoinSkipAll(e *events.ComponentInteractionCreate) {
	b.handleJoinSkipAction(e, true)
}

func (b *Bot) handleJoinSkipAction(e *events.ComponentInteractionCreate, skipAll bool) {
	loc := i18n.ResolveUserLocale(e.Locale())
	m := i18n.Catalog(loc)
	guildID := *e.GuildID()
	action := "panel_skip"
	if skipAll {
		action = "panel_skip_all"
	}
	if _, _, connected := b.pipeline.MonitoredChannels(guildID); connected && !b.canControlActiveVC(guildID, e.User().ID, e.Member()) {
		b.recordPermDenied(e.GuildID(), e.User().ID, action)
		b.replyComponentEphemeral(e, m.ErrVCControlRequired)
		return
	}
	var skipped bool
	if skipAll {
		skipped = b.pipeline.Skip(guildID)
	} else {
		skipped = b.pipeline.SkipCurrent(guildID)
	}
	if !skipped {
		b.replyComponentEphemeral(e, m.ErrNotConnected)
		return
	}
	if skipAll {
		b.replyComponentEphemeral(e, m.SkipAllSuccess)
		return
	}
	b.replyComponentEphemeral(e, m.SkipCurrentSuccess)
}

func (b *Bot) handleJoinLeave(e *events.ComponentInteractionCreate) {
	userLoc := i18n.ResolveUserLocale(e.Locale())
	mUser := i18n.Catalog(userLoc)
	guildID := *e.GuildID()
	guildStr := guildID.String()
	canManage := hasManageGuild(e.Member())
	_, _, connected := b.pipeline.MonitoredChannels(guildID)
	if connected {
		if !b.canControlActiveVC(guildID, e.User().ID, e.Member()) {
			b.recordPermDenied(e.GuildID(), e.User().ID, "panel_leave")
			b.replyComponentEphemeral(e, mUser.ErrVCControlRequired)
			return
		}
	} else if !canManage {
		b.replyComponentEphemeral(e, mUser.ErrNotConnected)
		return
	}
	// Acknowledge immediately before pipeline.Leave so Discord's 3s interaction deadline is never breached.
	deferred := e.DeferUpdateMessage() == nil
	leaveCtx, leaveCancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer leaveCancel()
	guildLoc := i18n.ResolveGuildLocale("", e.GuildLocale(), e.Locale())
	if cfg, cfgErr := b.loadGuildSettings(leaveCtx, guildStr); cfgErr == nil {
		guildLoc = i18n.ResolveGuildLocale(cfg.Locale, e.GuildLocale(), e.Locale())
	}
	_ = b.pipeline.Leave(leaveCtx, guildID)
	cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cleanupCancel()
	if b.store != nil {
		_ = b.store.DeleteActiveSession(cleanupCtx, guildStr)
	}
	upd := discord.NewMessageUpdateV2(ttsui.BuildDisconnectedPanelComponents(guildLoc, botAvatarURL(e.Client()))...)
	if deferred && e.Client() != nil && e.Client().Rest != nil {
		_, _ = e.Client().Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), upd, rest.WithCtx(cleanupCtx))
		return
	}
	_ = e.UpdateMessage(upd)
}

func (b *Bot) handleJoinOpenVoice(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	m := i18n.Catalog(loc)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	guildStr := e.GuildID().String()
	userStr := e.User().ID.String()
	req, guildCfg, source, err := b.resolveUserSynthesisRequest(ctx, guildStr, userStr)
	if err != nil {
		b.logger.Error("failed to load user voice pref from panel", slog.String("guild_id", guildStr), slog.String("user_id", userStr), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericLoad)
		return
	}
	_ = e.CreateMessage(discord.NewMessageCreateV2(b.buildVoiceCardForRequest(loc, req, guildCfg, source, e.User().EffectiveAvatarURL(), "")...).WithEphemeral(true))
}

func (b *Bot) handleJoinOpenDict(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	m := i18n.Catalog(loc)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	guildStr := e.GuildID().String()
	canManage := hasManageGuild(e.Member())
	guildCfg, err := b.loadGuildSettings(ctx, guildStr)
	if err != nil {
		b.logger.Error("failed to load guild settings for dict panel", slog.String("guild_id", guildStr), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericLoad)
		return
	}
	entries, err := b.listDictEntries(ctx, guildStr)
	if err != nil {
		b.logger.Error("failed to list dict entries from panel", slog.String("guild_id", guildStr), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericList)
		return
	}
	_ = e.CreateMessage(discord.NewMessageCreateV2(ttsui.BuildDictListComponents(loc, entries, 0, canManage, guildCfg.AllowMemberDict, "")...).WithEphemeral(true))
}

func (b *Bot) handleJoinOpenSettings(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	m := i18n.Catalog(loc)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	guildStr := e.GuildID().String()
	canManage := hasManageGuild(e.Member())
	cfg, err := b.loadGuildSettings(ctx, guildStr)
	if err != nil {
		b.logger.Error("failed to load guild settings from panel", slog.String("guild_id", guildStr), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericLoad)
		return
	}
	_ = e.CreateMessage(discord.NewMessageCreateV2(b.buildSettingsCardForConfig(loc, cfg, botAvatarURL(e.Client()), canManage, "")...).WithEphemeral(true))
}

func (b *Bot) handleJoinOpenChangelog(e *events.ComponentInteractionCreate) {
	b.renderChangelogCard(e, 0, false)
}

func (b *Bot) handleChangelogPage(e *events.ComponentInteractionCreate) {
	customID, _ := componentCustomID(e)
	page, err := strconv.Atoi(strings.TrimPrefix(customID, ttsui.CustomIDChangelogPagePrefix))
	if err != nil {
		page = 0
	}
	b.renderChangelogCard(e, page, true)
}

func (b *Bot) renderChangelogCard(e *events.ComponentInteractionCreate, page int, update bool) {
	loc := i18n.ResolveUserLocale(e.Locale())
	m := i18n.Catalog(loc)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	views, err := b.listLocalizedChangelogViews(ctx, loc)
	if err != nil {
		b.logger.Error("failed to list changelog", slog.String("guild_id", e.GuildID().String()), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericList)
		return
	}
	card := ttsui.BuildChangelogCard(loc, views, page, b.publicChangelogURL())
	if update {
		_ = e.UpdateMessage(discord.NewMessageUpdateV2(card...).WithAllowedMentions(&discord.AllowedMentions{}))
		return
	}
	_ = e.CreateMessage(discord.NewMessageCreateV2(card...).WithEphemeral(true).WithAllowedMentions(&discord.AllowedMentions{}))
}

func (b *Bot) handleJoinOpenHelp(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	_ = e.CreateMessage(ttsui.BuildHelpMessage(loc, botAvatarURL(e.Client()), b.helpLegalLinks()))
}

func (b *Bot) buildVoicevoxSpeakerSelectOptions(loc i18n.Locale, currentStyleID int) ([]discord.StringSelectMenuOption, string, int) {
	var curPtr *speech.Style
	if cur, ok := b.catalog.Lookup(currentStyleID); ok {
		curPtr = &cur
	}
	return ttsui.BuildVoicevoxSpeakerSelectOptions(loc, b.catalog.Speakers(), curPtr)
}

func (b *Bot) buildVoicevoxStyleSelectOptions(loc i18n.Locale, speakerName string, currentStyleID int) []discord.StringSelectMenuOption {
	var styles []speech.Style
	if speakerName != "" {
		styles = b.catalog.StylesForSpeaker(speakerName)
	}
	var curPtr *speech.Style
	if cur, ok := b.catalog.Lookup(currentStyleID); ok {
		curPtr = &cur
	}
	return ttsui.BuildVoicevoxStyleSelectOptions(loc, styles, curPtr, currentStyleID)
}

func (b *Bot) buildVoiceSelectOptions(loc i18n.Locale, provider, currentVoiceID string, currentStyleID int) []discord.StringSelectMenuOption {
	if provider == speech.ProviderVoicevox {
		_, speakerName, _ := b.buildVoicevoxSpeakerSelectOptions(loc, currentStyleID)
		return b.buildVoicevoxStyleSelectOptions(loc, speakerName, currentStyleID)
	}
	return ttsui.BuildVoiceSelectOptions(provider, currentVoiceID)
}

func (b *Bot) resolveCardVoiceOptions(loc i18n.Locale, provider, voiceID string, styleID int) (voiceOpts, speakerOpts []discord.StringSelectMenuOption, totalSpeakers int) {
	if provider == speech.ProviderVoicevox {
		var speakerName string
		speakerOpts, speakerName, totalSpeakers = b.buildVoicevoxSpeakerSelectOptions(loc, styleID)
		voiceOpts = b.buildVoicevoxStyleSelectOptions(loc, speakerName, styleID)
		return voiceOpts, speakerOpts, totalSpeakers
	}
	return b.buildVoiceSelectOptions(loc, provider, voiceID, styleID), nil, 0
}

func (b *Bot) buildVoiceCardForRequest(loc i18n.Locale, req speech.SynthesisRequest, guildCfg store.GuildSettings, source, userAvatar, notice string) []discord.LayoutComponent {
	label := b.formatVoiceLabel(loc, req.Provider, req.VoiceID, req.StyleID)
	voiceOpts, speakerOpts, totalSpeakers := b.resolveCardVoiceOptions(loc, req.Provider, req.VoiceID, req.StyleID)
	return ttsui.BuildVoiceCard(loc, req, guildCfg, source, label, userAvatar, notice, voiceOpts, speakerOpts, totalSpeakers, b.emojis)
}

func (b *Bot) buildSettingsCardForConfig(loc i18n.Locale, cfg store.GuildSettings, avatarURL string, canManage bool, notice string) []discord.LayoutComponent {
	label := b.formatVoiceLabel(loc, cfg.DefaultProvider, cfg.DefaultVoiceID, cfg.StyleID)
	voiceOpts, speakerOpts, totalSpeakers := b.resolveCardVoiceOptions(loc, cfg.DefaultProvider, cfg.DefaultVoiceID, cfg.StyleID)
	return ttsui.BuildSettingsCard(loc, cfg, label, avatarURL, canManage, notice, voiceOpts, speakerOpts, totalSpeakers, b.emojis)
}

func (b *Bot) respondModalCardUpdate(e *events.ModalSubmitInteractionCreate, components []discord.LayoutComponent) {
	if e.Message != nil {
		if err := e.UpdateMessage(discord.NewMessageUpdateV2(components...)); err == nil {
			return
		}
	}
	if err := e.CreateMessage(discord.NewMessageCreateV2(components...).WithEphemeral(true)); err != nil {
		b.logger.Debug("failed to respond to modal submit", slog.Any("err", err))
	}
}

func (b *Bot) replyComponentEphemeral(e *events.ComponentInteractionCreate, content string) {
	discordx.ReplyComponentEphemeral(e, b.logger, content)
}

func (b *Bot) replyModalEphemeral(e *events.ModalSubmitInteractionCreate, content string) {
	discordx.ReplyModalEphemeral(e, b.logger, content)
}
