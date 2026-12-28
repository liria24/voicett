package bot

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
	ttsui "github.com/liria24/voicett/internal/ui"
)

func (b *Bot) handleVoiceEditOpen(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	m := i18n.Catalog(loc)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	guildStr := e.GuildID().String()
	userStr := e.User().ID.String()
	req, _, source, err := b.resolveUserSynthesisRequest(ctx, guildStr, userStr)
	if err != nil {
		b.logger.Error("failed to load voice pref for modal", slog.String("guild_id", guildStr), slog.String("user_id", userStr), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericLoad)
		return
	}
	_, scope, _ := resolveEditableUserScopeLocale(loc, source, guildStr)
	voiceOpts := b.buildVoiceSelectOptions(loc, req.Provider, req.VoiceID, req.StyleID)
	_ = e.Modal(ttsui.BuildVoiceEditModal(loc, req, scope, voiceOpts))
}

func (b *Bot) handleVoiceReroll(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	m := i18n.Catalog(loc)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	guildStr := e.GuildID().String()
	userStr := e.User().ID.String()
	updatedReq, guildCfg, newSource, notice, err := b.rerollUserRandomVoiceLocale(ctx, loc, guildStr, userStr)
	if err != nil {
		b.logger.Error("failed to reroll random voice", slog.String("guild_id", guildStr), slog.String("user_id", userStr), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericSave)
		return
	}
	b.handleVoiceChangePrewarm(*e.GuildID(), updatedReq)
	_ = e.UpdateMessage(discord.NewMessageUpdateV2(b.buildVoiceCardForRequest(loc, updatedReq, guildCfg, newSource, e.User().EffectiveAvatarURL(), notice)...))
}

func (b *Bot) handleVoiceToggleProvider(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	b.switchUserProviderFromComponent(ctx, loc, e, "", true)
}

func (b *Bot) handleVoiceSelectProvider(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	d, ok := e.Data.(discord.StringSelectMenuInteractionData)
	if !ok || len(d.Values) == 0 {
		return
	}
	value := d.Values[0]
	if !isValidProvider(value) {
		b.replyComponentEphemeral(e, i18n.Catalog(loc).ErrInvalidProvider)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	b.switchUserProviderFromComponent(ctx, loc, e, value, false)
}

func (b *Bot) switchUserProviderFromComponent(ctx context.Context, loc i18n.Locale, e *events.ComponentInteractionCreate, target string, toggleNext bool) {
	m := i18n.Catalog(loc)
	guildStr := e.GuildID().String()
	userStr := e.User().ID.String()
	req, _, source, err := b.resolveUserSynthesisRequest(ctx, guildStr, userStr)
	if err != nil {
		b.logger.Error("failed to load voice pref for provider switch", slog.String("guild_id", guildStr), slog.String("user_id", userStr), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericLoad)
		return
	}
	prefGuildID, _, scopeLabel := resolveEditableUserScopeLocale(loc, source, guildStr)
	if toggleNext {
		target = ttsui.NextProvider(req.Provider)
	}
	newPref := applyUserProviderSwitch(prefGuildID, userStr, req, target)
	if err := b.requireStore(); err != nil {
		b.logger.Error("failed to switch user provider", slog.String("guild_id", guildStr), slog.String("user_id", userStr), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericSave)
		return
	}
	if err := b.store.UpsertUserPref(ctx, newPref); err != nil {
		b.logger.Error("failed to switch user provider", slog.String("guild_id", guildStr), slog.String("user_id", userStr), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericSave)
		return
	}
	b.invalidateUserPref(newPref.GuildID, userStr)
	notice := fmt.Sprintf(m.VoiceNoticeProviderFmt, ttsui.FormatProviderName(newPref.Provider), scopeLabel)
	updatedReq, guildCfg, newSource, err := b.resolveUserSynthesisRequest(ctx, guildStr, userStr)
	if err != nil {
		b.replyComponentEphemeral(e, notice)
		return
	}
	b.handleVoiceChangePrewarm(*e.GuildID(), updatedReq)
	_ = e.UpdateMessage(discord.NewMessageUpdateV2(b.buildVoiceCardForRequest(loc, updatedReq, guildCfg, newSource, e.User().EffectiveAvatarURL(), notice)...))
}

func (b *Bot) handleVoiceReset(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	m := i18n.Catalog(loc)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	customID, _ := componentCustomID(e)
	scope := "all"
	if customID == ttsui.CustomIDVoiceResetGuild {
		scope = "guild"
	} else if customID == ttsui.CustomIDVoiceResetGlobal {
		scope = "global"
	}
	guildStr := e.GuildID().String()
	userStr := e.User().ID.String()
	notice, err := b.resetUserVoicePrefLocale(ctx, loc, guildStr, userStr, scope)
	if err != nil {
		b.logger.Error("failed to reset voice pref from component", slog.String("guild_id", guildStr), slog.String("user_id", userStr), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericDelete)
		return
	}
	req, guildCfg, source, err := b.resolveUserSynthesisRequest(ctx, guildStr, userStr)
	if err != nil {
		b.replyComponentEphemeral(e, notice)
		return
	}
	if source != "guild_auto_pending" {
		b.handleVoiceChangePrewarm(*e.GuildID(), req)
	}
	_ = e.UpdateMessage(discord.NewMessageUpdateV2(b.buildVoiceCardForRequest(loc, req, guildCfg, source, e.User().EffectiveAvatarURL(), notice)...))
}

func (b *Bot) handleVoiceSelectVoice(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	m := i18n.Catalog(loc)
	d, ok := e.Data.(discord.StringSelectMenuInteractionData)
	if !ok || len(d.Values) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	guildStr := e.GuildID().String()
	userStr := e.User().ID.String()
	req, _, source, err := b.resolveUserSynthesisRequest(ctx, guildStr, userStr)
	if err != nil {
		b.logger.Error("failed to load voice pref for select", slog.String("guild_id", guildStr), slog.String("user_id", userStr), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericLoad)
		return
	}
	targetProvider := req.Provider
	if d.CustomID() == ttsui.CustomIDVoiceSelectSpeaker {
		targetProvider = speech.ProviderVoicevox
	}
	voiceID, styleID, voiceLabel, err := b.parseVoiceSelection(loc, targetProvider, d.Values[0])
	if err != nil {
		b.replyComponentEphemeral(e, "⚠️ "+err.Error())
		return
	}
	prefGuildID, _, scopeLabel := resolveEditableUserScopeLocale(loc, source, guildStr)
	pitch, alpha := adaptUserPitchAndAlpha(req, targetProvider)
	if err := b.requireStore(); err != nil {
		b.logger.Error("failed to save voice pref from select", slog.String("guild_id", guildStr), slog.String("user_id", userStr), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericSave)
		return
	}
	if err := b.store.UpsertUserPref(ctx, store.UserPref{
		GuildID:    prefGuildID,
		UserID:     userStr,
		Provider:   targetProvider,
		VoiceID:    voiceID,
		StyleID:    styleID,
		SpeedScale: req.SpeedScale,
		PitchScale: pitch,
		AlphaScale: alpha,
	}); err != nil {
		b.logger.Error("failed to save voice pref from select", slog.String("guild_id", guildStr), slog.String("user_id", userStr), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericSave)
		return
	}
	b.invalidateUserPref(prefGuildID, userStr)
	notice := fmt.Sprintf(m.VoiceNoticeVoiceFmt, voiceLabel, scopeLabel)
	updatedReq, guildCfg, newSource, err := b.resolveUserSynthesisRequest(ctx, guildStr, userStr)
	if err != nil {
		b.replyComponentEphemeral(e, notice)
		return
	}
	b.handleVoiceChangePrewarm(*e.GuildID(), updatedReq)
	_ = e.UpdateMessage(discord.NewMessageUpdateV2(b.buildVoiceCardForRequest(loc, updatedReq, guildCfg, newSource, e.User().EffectiveAvatarURL(), notice)...))
}

func (b *Bot) handleVoiceEditModalSubmit(e *events.ModalSubmitInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	m := i18n.Catalog(loc)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	guildStr := e.GuildID().String()
	userStr := e.User().ID.String()

	req, _, _, err := b.resolveUserSynthesisRequest(ctx, guildStr, userStr)
	if err != nil {
		b.logger.Error("failed to load voice pref on modal submit", slog.String("guild_id", guildStr), slog.String("user_id", userStr), slog.Any("err", err))
		b.replyModalEphemeral(e, m.ErrGenericLoad)
		return
	}

	targetProvider := req.Provider
	if prov, ok := e.Data.OptRadioGroupValue("provider"); ok {
		if !isValidProvider(prov) {
			b.replyModalEphemeral(e, m.ErrInvalidProvider)
			return
		}
		targetProvider = prov
	}

	voiceID := req.VoiceID
	styleID := req.StyleID
	alphaOpt := req.AlphaScale
	nativePitch := req.PitchScale
	if targetProvider != req.Provider {
		switched := applyUserProviderSwitch("", userStr, req, targetProvider)
		voiceID = switched.VoiceID
		styleID = switched.StyleID
		nativePitch = switched.PitchScale
		if targetProvider != speech.ProviderOpenJTalk {
			alphaOpt = nil
		}
	}

	if vals, ok := e.Data.OptStringValues("voice"); ok && len(vals) > 0 && strings.TrimSpace(vals[0]) != "" {
		if targetProvider == req.Provider {
			vID, sID, _, parseErr := b.parseVoiceSelection(loc, targetProvider, strings.TrimSpace(vals[0]))
			if parseErr != nil {
				b.replyModalEphemeral(e, "⚠️ "+parseErr.Error())
				return
			}
			voiceID = vID
			styleID = sID
		}
	}

	speedRaw := strings.TrimSpace(e.Data.Text("speed"))
	speed, err := strconv.ParseFloat(speedRaw, 64)
	if err != nil || !isFiniteFloat(speed) || speed < speech.MinSpeedScale || speed > speech.MaxSpeedScale {
		b.replyModalEphemeral(e, fmt.Sprintf(m.VoiceErrSpeedRangeFmt, speech.MinSpeedScale, speech.MaxSpeedScale))
		return
	}

	pitchRaw := strings.TrimSpace(e.Data.Text("pitch"))
	normPitch, err := strconv.ParseFloat(pitchRaw, 64)
	if err != nil || !isFiniteFloat(normPitch) || normPitch < speech.MinNormalizedPitch || normPitch > speech.MaxNormalizedPitch {
		b.replyModalEphemeral(e, fmt.Sprintf(m.VoiceErrPitchRangeFmt, speech.MinNormalizedPitch, speech.MaxNormalizedPitch))
		return
	}
	nativePitch = speech.DenormalizePitchFromScale(targetProvider, normPitch)

	pitch, alphaPtr, err := validateVoiceSetParamsLocale(loc, targetProvider, &nativePitch, alphaOpt)
	if err != nil {
		b.replyModalEphemeral(e, "⚠️ "+err.Error())
		return
	}

	scope := "global"
	if sc, ok := e.Data.OptRadioGroupValue("scope"); ok && sc == "guild" {
		scope = "guild"
	}
	prefGuildID := ""
	scopeLabel := m.VoiceScopeGlobal
	if scope == "guild" {
		prefGuildID = guildStr
		scopeLabel = m.VoiceScopeGuild
	}

	if err := b.requireStore(); err != nil {
		b.logger.Error("failed to save voice pref from modal", slog.String("guild_id", guildStr), slog.String("user_id", userStr), slog.Any("err", err))
		b.replyModalEphemeral(e, m.ErrGenericSave)
		return
	}
	if err := b.store.UpsertUserPref(ctx, store.UserPref{
		GuildID:    prefGuildID,
		UserID:     userStr,
		Provider:   targetProvider,
		VoiceID:    voiceID,
		StyleID:    styleID,
		SpeedScale: speed,
		PitchScale: pitch,
		AlphaScale: alphaPtr,
		IsAuto:     false,
	}); err != nil {
		b.logger.Error("failed to save voice pref from modal", slog.String("guild_id", guildStr), slog.String("user_id", userStr), slog.Any("err", err))
		b.replyModalEphemeral(e, m.ErrGenericSave)
		return
	}
	b.invalidateUserPref(prefGuildID, userStr)
	clearOverrideFailed := false
	if scope == "global" {
		if _, delErr := b.store.DeleteUserPref(ctx, guildStr, userStr); delErr != nil {
			clearOverrideFailed = true
			b.logger.Warn("failed to clear guild voice override when switching to global", slog.String("guild_id", guildStr), slog.String("user_id", userStr), slog.Any("err", delErr))
		}
		b.invalidateUserPref(guildStr, userStr)
	}

	notice := fmt.Sprintf(m.VoiceNoticeSavedFmt, scopeLabel)
	if clearOverrideFailed {
		notice += m.VoiceNoticeClearWarn
	}
	updatedReq, guildCfg, newSource, err := b.resolveUserSynthesisRequest(ctx, guildStr, userStr)
	if err != nil {
		b.replyModalEphemeral(e, notice)
		return
	}
	b.handleVoiceChangePrewarm(*e.GuildID(), updatedReq)
	b.respondModalCardUpdate(e, b.buildVoiceCardForRequest(loc, updatedReq, guildCfg, newSource, e.User().EffectiveAvatarURL(), notice))
}
