package bot

import (
	"context"
	"fmt"
	"log/slog"
	"math"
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

func isValidProvider(provider string) bool {
	switch provider {
	case speech.ProviderOpenJTalk, speech.ProviderChibi, speech.ProviderVoicevox:
		return true
	default:
		return false
	}
}

func isFiniteFloat(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func validateVoiceSetParams(provider string, pitchOpt *float64, alphaOpt *float64) (float64, *float64, error) {
	return validateVoiceSetParamsLocale(i18n.LocaleJA, provider, pitchOpt, alphaOpt)
}

func validateVoiceSetParamsLocale(loc i18n.Locale, provider string, pitchOpt *float64, alphaOpt *float64) (float64, *float64, error) {
	m := i18n.Catalog(loc)
	if pitchOpt != nil && !isFiniteFloat(*pitchOpt) {
		return 0, nil, fmt.Errorf("%s", m.VoiceErrPitchFinite)
	}
	if alphaOpt != nil && !isFiniteFloat(*alphaOpt) {
		return 0, nil, fmt.Errorf("%s", m.VoiceErrTimbreFinite)
	}
	pitch := 0.0
	switch provider {
	case speech.ProviderVoicevox:
		if alphaOpt != nil {
			return 0, nil, fmt.Errorf(m.VoiceErrTimbreOJTOnlyFmt, "VOICEVOX")
		}
		if pitchOpt != nil {
			if *pitchOpt < speech.MinVoicevoxPitch || *pitchOpt > speech.MaxVoicevoxPitch {
				if loc == i18n.LocaleEN {
					return 0, nil, fmt.Errorf("VOICEVOX pitch must be between `%.2f` and `+%.2f` (got `%.2f`).",
						speech.MinVoicevoxPitch, speech.MaxVoicevoxPitch, *pitchOpt)
				}
				return 0, nil, fmt.Errorf("VOICEVOX の声の高さは `%.2f` 〜 `+%.2f` の範囲で指定してください（指定値: `%.2f`）。",
					speech.MinVoicevoxPitch, speech.MaxVoicevoxPitch, *pitchOpt)
			}
			pitch = *pitchOpt
		}
		return pitch, nil, nil
	case speech.ProviderChibi:
		if alphaOpt != nil {
			return 0, nil, fmt.Errorf(m.VoiceErrTimbreOJTOnlyFmt, "Chibi-TTS")
		}
		if pitchOpt != nil {
			if *pitchOpt < speech.MinChibiPitch || *pitchOpt > speech.MaxChibiPitch {
				if loc == i18n.LocaleEN {
					return 0, nil, fmt.Errorf("Chibi-TTS pitch must be between `%.1f` and `+%.1f` (got `%.2f`).",
						speech.MinChibiPitch, speech.MaxChibiPitch, *pitchOpt)
				}
				return 0, nil, fmt.Errorf("Chibi-TTS の声の高さは `%.1f` 〜 `+%.1f` の範囲で指定してください（指定値: `%.2f`）。",
					speech.MinChibiPitch, speech.MaxChibiPitch, *pitchOpt)
			}
			pitch = *pitchOpt
		}
		return pitch, nil, nil
	}

	if pitchOpt != nil {
		if *pitchOpt < speech.MinOpenJTalkPitch || *pitchOpt > speech.MaxOpenJTalkPitch {
			if loc == i18n.LocaleEN {
				return 0, nil, fmt.Errorf("Open JTalk pitch must be between `%.1f` and `+%.1f` (got `%.2f`).",
					speech.MinOpenJTalkPitch, speech.MaxOpenJTalkPitch, *pitchOpt)
			}
			return 0, nil, fmt.Errorf("Open JTalk の声の高さは `%.1f` 〜 `+%.1f` の範囲で指定してください（指定値: `%.2f`）。",
				speech.MinOpenJTalkPitch, speech.MaxOpenJTalkPitch, *pitchOpt)
		}
		pitch = *pitchOpt
	}
	var alphaPtr *float64
	if alphaOpt != nil {
		if *alphaOpt < speech.MinOpenJTalkAlpha || *alphaOpt > speech.MaxOpenJTalkAlpha {
			if loc == i18n.LocaleEN {
				return 0, nil, fmt.Errorf("Open JTalk voice tone must be between `%.2f` and `%.2f` (got `%.3f`).",
					speech.MinOpenJTalkAlpha, speech.MaxOpenJTalkAlpha, *alphaOpt)
			}
			return 0, nil, fmt.Errorf("Open JTalk の声質・声の太さは `%.2f` 〜 `%.2f` の範囲で指定してください（指定値: `%.3f`）。",
				speech.MinOpenJTalkAlpha, speech.MaxOpenJTalkAlpha, *alphaOpt)
		}
		v := *alphaOpt
		alphaPtr = &v
	}
	return pitch, alphaPtr, nil
}

func (b *Bot) handleVoiceCommand(e *events.ApplicationCommandInteractionCreate, data discord.SlashCommandInteractionData, loc i18n.Locale) {
	m := i18n.Catalog(loc)
	if err := e.DeferCreateMessage(true); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	guildID := e.GuildID().String()
	userID := e.User().ID.String()
	avatarURL := e.User().EffectiveAvatarURL()

	var voiceOpt *string
	if v, ok := data.OptString("voice"); ok && strings.TrimSpace(v) != "" {
		tv := strings.TrimSpace(v)
		voiceOpt = &tv
	}
	var speedOpt *float64
	if s, ok := data.OptFloat("speed"); ok {
		sv := s
		speedOpt = &sv
	}

	if voiceOpt == nil && speedOpt == nil {
		req, guildCfg, source, err := b.resolveUserSynthesisRequest(ctx, guildID, userID)
		if err != nil {
			b.logger.Error("failed to load user voice pref", slog.String("guild_id", guildID), slog.String("user_id", userID), slog.Any("err", err))
			b.editDeferred(e, m.ErrGenericLoad)
			return
		}
		b.editDeferredV2(e, b.buildVoiceCardForRequest(loc, req, guildCfg, source, avatarURL, ""))
		return
	}

	req, guildCfg, source, notice, err := b.patchUserVoiceLocale(ctx, loc, guildID, userID, voiceOpt, speedOpt)
	if err != nil {
		b.editDeferred(e, err.Error())
		return
	}
	if voiceOpt != nil {
		b.handleVoiceChangePrewarm(*e.GuildID(), req)
	}
	b.editDeferredV2(e, b.buildVoiceCardForRequest(loc, req, guildCfg, source, avatarURL, notice))
}

func (b *Bot) patchUserVoice(ctx context.Context, guildID, userID string, voiceOpt *string, speedOpt *float64) (speech.SynthesisRequest, store.GuildSettings, string, string, error) {
	return b.patchUserVoiceLocale(ctx, i18n.LocaleJA, guildID, userID, voiceOpt, speedOpt)
}

func (b *Bot) patchUserVoiceLocale(ctx context.Context, loc i18n.Locale, guildID, userID string, voiceOpt *string, speedOpt *float64) (speech.SynthesisRequest, store.GuildSettings, string, string, error) {
	m := i18n.Catalog(loc)
	req, origCfg, source, err := b.resolveUserSynthesisRequest(ctx, guildID, userID)
	if err != nil {
		b.logger.Error("failed to load user voice pref for patch", slog.String("guild_id", guildID), slog.String("user_id", userID), slog.Any("err", err))
		return speech.SynthesisRequest{}, store.GuildSettings{}, "", "", fmt.Errorf("%s", m.ErrGenericLoad)
	}

	prefGuildID, _, scopeLabel := resolveEditableUserScopeLocale(loc, source, guildID)

	next := store.UserPref{
		GuildID:    prefGuildID,
		UserID:     userID,
		Provider:   req.Provider,
		VoiceID:    req.VoiceID,
		StyleID:    req.StyleID,
		SpeedScale: req.SpeedScale,
		PitchScale: req.PitchScale,
		AlphaScale: req.AlphaScale,
		IsAuto:     false,
	}

	var parts []string
	if voiceOpt != nil {
		provider, voiceID, styleID, label, parseErr := b.parseCrossEngineVoiceSelectionLocale(loc, *voiceOpt)
		if parseErr != nil {
			return speech.SynthesisRequest{}, store.GuildSettings{}, "", "", fmt.Errorf("⚠️ %s", parseErr.Error())
		}
		next.PitchScale, next.AlphaScale = adaptUserPitchAndAlpha(req, provider)
		next.Provider = provider
		next.VoiceID = voiceID
		next.StyleID = styleID
		parts = append(parts, fmt.Sprintf(m.VoicePartVoiceFmt, label, ttsui.FormatProviderName(provider)))
	}
	if speedOpt != nil {
		if !isFiniteFloat(*speedOpt) || *speedOpt < speech.MinSpeedScale || *speedOpt > speech.MaxSpeedScale {
			return speech.SynthesisRequest{}, store.GuildSettings{}, "", "", fmt.Errorf(m.VoiceErrSpeedRangeFmt, speech.MinSpeedScale, speech.MaxSpeedScale)
		}
		next.SpeedScale = *speedOpt
		parts = append(parts, fmt.Sprintf(m.VoicePartSpeedFmt, next.SpeedScale))
	}

	if err := b.requireStore(); err != nil {
		b.logger.Error("failed to save user voice pref", slog.String("guild_id", guildID), slog.String("user_id", userID), slog.Any("err", err))
		return speech.SynthesisRequest{}, store.GuildSettings{}, "", "", fmt.Errorf("%s", m.ErrGenericSave)
	}
	if err := b.store.UpsertUserPref(ctx, next); err != nil {
		b.logger.Error("failed to save user voice pref", slog.String("guild_id", guildID), slog.String("user_id", userID), slog.Any("err", err))
		return speech.SynthesisRequest{}, store.GuildSettings{}, "", "", fmt.Errorf("%s", m.ErrGenericSave)
	}
	b.invalidateUserPref(prefGuildID, userID)

	updatedReq, guildCfg, newSource, err := b.resolveUserSynthesisRequest(ctx, guildID, userID)
	if err != nil {
		b.logger.Warn("failed to reload user voice pref after patch", slog.String("guild_id", guildID), slog.String("user_id", userID), slog.Any("err", err))
		guildCfg = origCfg
		updatedReq = speech.NormalizeRequest(speech.SynthesisRequest{
			Provider:      next.Provider,
			VoiceID:       next.VoiceID,
			StyleID:       next.StyleID,
			SpeedScale:    next.SpeedScale,
			PitchScale:    next.PitchScale,
			AlphaScale:    next.AlphaScale,
			VolumePercent: origCfg.VolumePercent,
		})
		newSource = source
	}
	notice := fmt.Sprintf(m.VoiceNoticePatchedFmt, scopeLabel, strings.Join(parts, " / "))
	return updatedReq, guildCfg, newSource, notice, nil
}

func (b *Bot) resetUserVoicePref(ctx context.Context, guildID, userID, scope string) (string, error) {
	return b.resetUserVoicePrefLocale(ctx, i18n.LocaleJA, guildID, userID, scope)
}

func (b *Bot) resetUserVoicePrefLocale(ctx context.Context, loc i18n.Locale, guildID, userID, scope string) (string, error) {
	m := i18n.Catalog(loc)
	if err := b.requireStore(); err != nil {
		return "", err
	}
	switch scope {
	case "guild":
		deleted, err := b.store.DeleteUserPref(ctx, guildID, userID)
		if err != nil {
			return "", err
		}
		b.invalidateUserPref(guildID, userID)
		if !deleted {
			return m.VoiceResetGuildNone, nil
		}
		return m.VoiceResetGuildDone, nil
	case "global":
		deleted, err := b.store.DeleteUserPref(ctx, "", userID)
		if err != nil {
			return "", err
		}
		b.invalidateUserPref("", userID)
		if !deleted {
			return m.VoiceResetGlobalNone, nil
		}
		return m.VoiceResetGlobalDone, nil
	default:
		n, err := b.store.DeleteAllUserPrefs(ctx, guildID, userID)
		if err != nil {
			return "", err
		}
		b.invalidateUserPref("", userID)
		if n == 0 {
			return m.VoiceResetAllNone, nil
		}
		return m.VoiceResetAllDone, nil
	}
}

func (b *Bot) parseVoiceSelection(loc i18n.Locale, provider, raw string) (voiceID string, styleID int, label string, err error) {
	m := i18n.Catalog(loc)
	switch provider {
	case speech.ProviderVoicevox:
		if id, convErr := strconv.Atoi(raw); convErr == nil && id >= 0 {
			if st, ok := b.catalog.Lookup(id); ok {
				return "", st.ID, fmt.Sprintf("%s (ID: %d)", st.DisplayName(), st.ID), nil
			}
			if b.catalog.IsSynced() {
				return "", 0, "", fmt.Errorf(m.VoiceErrVVStyleNotFound, id)
			}
			return "", id, fmt.Sprintf(m.VoiceStyleFallbackFmt, id), nil
		}
		matches := b.catalog.Search(raw, 1)
		if len(matches) == 1 && strings.EqualFold(matches[0].DisplayName(), raw) {
			return "", matches[0].ID, fmt.Sprintf("%s (ID: %d)", matches[0].DisplayName(), matches[0].ID), nil
		}
		return "", 0, "", fmt.Errorf(m.VoiceErrVVStyleInvalid, raw)
	case speech.ProviderChibi:
		v, ok := speech.LookupChibiVoice(raw)
		if !ok {
			return "", 0, "", fmt.Errorf(m.VoiceErrChibiInvalid, raw)
		}
		return v.ID, speech.DefaultStyleID, v.Name, nil
	default:
		v, ok := speech.LookupOpenJTalkVoice(raw)
		if !ok {
			return "", 0, "", fmt.Errorf(m.VoiceErrOJTInvalid, raw)
		}
		return v.ID, speech.DefaultStyleID, v.Name, nil
	}
}

func (b *Bot) formatVoiceLabel(loc i18n.Locale, provider, voiceID string, styleID int) string {
	switch provider {
	case speech.ProviderVoicevox:
		if st, ok := b.catalog.Lookup(styleID); ok {
			return fmt.Sprintf("%s (ID: %d)", st.DisplayName(), st.ID)
		}
		return fmt.Sprintf(i18n.Catalog(loc).VoiceStyleFallbackFmt, styleID)
	case speech.ProviderChibi:
		if v, ok := speech.LookupChibiVoice(voiceID); ok {
			return v.Name
		}
		if v, ok := speech.LookupChibiVoice(speech.DefaultChibiVoiceID); ok {
			return v.Name
		}
		return voiceID
	default:
		if v, ok := speech.LookupOpenJTalkVoice(voiceID); ok {
			return v.Name
		}
		return voiceID
	}
}
