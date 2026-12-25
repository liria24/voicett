package bot

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/liria24/voicett/internal/guildprofile"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/speech"
	ttsui "github.com/liria24/voicett/internal/ui"
)

func (b *Bot) handleSettingsEditOpen(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	m := i18n.Catalog(loc)
	if !hasManageGuild(e.Member()) {
		b.recordPermDenied(e.GuildID(), e.User().ID, "settings_edit")
		b.replyComponentEphemeral(e, m.ErrManageRequired)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	guildStr := e.GuildID().String()
	cfg, err := b.loadGuildSettings(ctx, guildStr)
	if err != nil {
		b.logger.Error("failed to load guild settings for modal", slog.String("guild_id", guildStr), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericLoad)
		return
	}
	voiceOpts := b.buildVoiceSelectOptions(loc, cfg.DefaultProvider, cfg.DefaultVoiceID, cfg.StyleID)
	_ = e.Modal(ttsui.BuildSettingsEditModal(loc, toGuildSettingsView(cfg), voiceOpts))
}

func (b *Bot) handleSettingsOpenProfile(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	if !hasManageGuild(e.Member()) {
		b.recordPermDenied(e.GuildID(), e.User().ID, "settings_profile")
		b.replyComponentEphemeral(e, i18n.Catalog(loc).ErrManageRequired)
		return
	}
	_ = e.CreateMessage(discord.NewMessageCreateV2(
		guildprofile.BuildCardLocale(loc, voicettProfilePrefix, "voicett", botAvatarURL(e.Client()), b.buildAutoBio(loc), ttsui.AccentColor, "")...,
	).WithEphemeral(true))
}

func (b *Bot) handleProfileComponent(e *events.ComponentInteractionCreate) {
	customID, _ := componentCustomID(e)
	canManage := hasManageGuild(e.Member())
	if !canManage {
		b.recordPermDenied(e.GuildID(), e.User().ID, "profile_component")
	}
	b.profileHandler().HandleComponent(e, *e.GuildID(), customID, canManage)
}

func (b *Bot) handleProfileModalSubmit(e *events.ModalSubmitInteractionCreate) {
	canManage := hasManageGuild(e.Member())
	if !canManage {
		b.recordPermDenied(e.GuildID(), e.User().ID, "profile_modal")
	}
	b.profileHandler().HandleModalSubmit(e, *e.GuildID(), canManage)
}

func (b *Bot) handleSettingsToggleProvider(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	if !hasManageGuild(e.Member()) {
		b.recordPermDenied(e.GuildID(), e.User().ID, "settings_provider")
		b.replyComponentEphemeral(e, i18n.Catalog(loc).ErrManageRequired)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	b.switchGuildProviderFromComponent(ctx, loc, e, "", true)
}

func (b *Bot) handleSettingsSelectProvider(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	m := i18n.Catalog(loc)
	if !hasManageGuild(e.Member()) {
		b.recordPermDenied(e.GuildID(), e.User().ID, "settings_provider")
		b.replyComponentEphemeral(e, m.ErrManageRequired)
		return
	}
	d, ok := e.Data.(discord.StringSelectMenuInteractionData)
	if !ok || len(d.Values) == 0 {
		return
	}
	if !isValidProvider(d.Values[0]) {
		b.replyComponentEphemeral(e, m.ErrInvalidProvider)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	b.switchGuildProviderFromComponent(ctx, loc, e, d.Values[0], false)
}

func (b *Bot) switchGuildProviderFromComponent(ctx context.Context, loc i18n.Locale, e *events.ComponentInteractionCreate, target string, toggleNext bool) {
	m := i18n.Catalog(loc)
	guildStr := e.GuildID().String()
	cfg, err := b.loadGuildSettings(ctx, guildStr)
	if err != nil {
		b.logger.Error("failed to load guild settings for provider switch", slog.String("guild_id", guildStr), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericLoad)
		return
	}
	if toggleNext {
		target = ttsui.NextProvider(cfg.DefaultProvider)
	}
	applyGuildProviderSwitch(&cfg, target)
	if err := b.requireStore(); err != nil {
		b.logger.Error("failed to switch guild provider", slog.String("guild_id", guildStr), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericSave)
		return
	}
	if err := b.store.UpsertGuildSettings(ctx, cfg); err != nil {
		b.logger.Error("failed to switch guild provider", slog.String("guild_id", guildStr), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericSave)
		return
	}
	b.invalidateGuildSettings(guildStr)
	notice := fmt.Sprintf(m.SettingsNoticeProviderFmt, ttsui.FormatProviderName(cfg.DefaultProvider))
	_ = e.UpdateMessage(discord.NewMessageUpdateV2(b.buildSettingsCardForConfig(loc, cfg, botAvatarURL(e.Client()), true, notice)...))
}

func (b *Bot) handleSettingsSelectVoice(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	m := i18n.Catalog(loc)
	if !hasManageGuild(e.Member()) {
		b.recordPermDenied(e.GuildID(), e.User().ID, "settings_voice")
		b.replyComponentEphemeral(e, m.ErrManageRequired)
		return
	}
	d, ok := e.Data.(discord.StringSelectMenuInteractionData)
	if !ok || len(d.Values) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	guildStr := e.GuildID().String()
	cfg, err := b.loadGuildSettings(ctx, guildStr)
	if err != nil {
		b.logger.Error("failed to load guild settings for select", slog.String("guild_id", guildStr), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericLoad)
		return
	}
	targetProvider := cfg.DefaultProvider
	if d.CustomID() == ttsui.CustomIDSettingsSelectSpeaker {
		targetProvider = speech.ProviderVoicevox
		cfg.DefaultProvider = speech.ProviderVoicevox
	}
	voiceID, styleID, voiceLabel, err := b.parseVoiceSelection(loc, targetProvider, d.Values[0])
	if err != nil {
		b.replyComponentEphemeral(e, "⚠️ "+err.Error())
		return
	}
	if targetProvider == speech.ProviderVoicevox {
		cfg.StyleID = styleID
	} else {
		cfg.DefaultVoiceID = voiceID
	}
	if err := b.requireStore(); err != nil {
		b.logger.Error("failed to save guild settings from select", slog.String("guild_id", guildStr), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericSave)
		return
	}
	if err := b.store.UpsertGuildSettings(ctx, cfg); err != nil {
		b.logger.Error("failed to save guild settings from select", slog.String("guild_id", guildStr), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericSave)
		return
	}
	b.invalidateGuildSettings(guildStr)
	notice := fmt.Sprintf(m.SettingsNoticeVoiceFmt, voiceLabel)
	_ = e.UpdateMessage(discord.NewMessageUpdateV2(b.buildSettingsCardForConfig(loc, cfg, botAvatarURL(e.Client()), true, notice)...))
}

func (b *Bot) handleSettingsEditModalSubmit(e *events.ModalSubmitInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	m := i18n.Catalog(loc)
	if !hasManageGuild(e.Member()) {
		b.recordPermDenied(e.GuildID(), e.User().ID, "settings_modal")
		b.replyModalEphemeral(e, m.ErrManageRequired)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	guildID := *e.GuildID()
	guildStr := guildID.String()

	cfg, err := b.loadGuildSettings(ctx, guildStr)
	if err != nil {
		b.logger.Error("failed to load guild settings on modal submit", slog.String("guild_id", guildStr), slog.Any("err", err))
		b.replyModalEphemeral(e, m.ErrGenericLoad)
		return
	}
	origProvider := cfg.DefaultProvider
	if prov, ok := e.Data.OptRadioGroupValue("provider"); ok {
		if !isValidProvider(prov) {
			b.replyModalEphemeral(e, m.ErrInvalidProvider)
			return
		}
		applyGuildProviderSwitch(&cfg, prov)
	}
	if vals, ok := e.Data.OptStringValues("voice"); ok && len(vals) > 0 && strings.TrimSpace(vals[0]) != "" && cfg.DefaultProvider == origProvider {
		vID, sID, _, parseErr := b.parseVoiceSelection(loc, cfg.DefaultProvider, strings.TrimSpace(vals[0]))
		if parseErr != nil {
			b.replyModalEphemeral(e, "⚠️ "+parseErr.Error())
			return
		}
		if cfg.DefaultProvider == speech.ProviderVoicevox {
			cfg.StyleID = sID
		} else {
			cfg.DefaultVoiceID = vID
		}
	}
	speedRaw := strings.TrimSpace(e.Data.Text("speed"))
	speed, err := strconv.ParseFloat(speedRaw, 64)
	if err != nil || !isFiniteFloat(speed) || speed < speech.MinSpeedScale || speed > speech.MaxSpeedScale {
		b.replyModalEphemeral(e, fmt.Sprintf(m.SettingsErrSpeedRangeFmt, speech.MinSpeedScale, speech.MaxSpeedScale))
		return
	}
	volRaw := strings.TrimSpace(e.Data.Text("volume"))
	vol, err := strconv.Atoi(volRaw)
	if err != nil || vol < speech.MinVolumePercent || vol > speech.MaxVolumePercent {
		b.replyModalEphemeral(e, fmt.Sprintf(m.SettingsErrVolumeRangeFmt, speech.MinVolumePercent, speech.MaxVolumePercent))
		return
	}
	cfg.SpeedScale = speed
	cfg.VolumePercent = vol

	selectedOpts, _ := e.Data.OptCheckboxGroupValues("options")
	cfg.AutoAssignVoice = slices.Contains(selectedOpts, "auto_assign")
	cfg.AutoReadTextInVoice = slices.Contains(selectedOpts, "auto_read_tiv")
	cfg.ReadVCMembersOnly = slices.Contains(selectedOpts, "vc_members_only")
	cfg.AllowMemberDict = slices.Contains(selectedOpts, "allow_member_dict")

	if err := b.requireStore(); err != nil {
		b.logger.Error("failed to save guild settings from modal", slog.String("guild_id", guildStr), slog.Any("err", err))
		b.replyModalEphemeral(e, m.ErrGenericSave)
		return
	}
	if err := b.store.UpsertGuildSettings(ctx, cfg); err != nil {
		b.logger.Error("failed to save guild settings from modal", slog.String("guild_id", guildStr), slog.Any("err", err))
		b.replyModalEphemeral(e, m.ErrGenericSave)
		return
	}
	b.invalidateGuildSettings(guildStr)
	b.pipeline.SetAutoReadVCChat(guildID, cfg.AutoReadTextInVoice)
	b.respondModalCardUpdate(e, b.buildSettingsCardForConfig(loc, cfg, botAvatarURL(e.Client()), true, m.SettingsNoticeUpdated))
}
