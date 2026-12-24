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
	if pitchOpt != nil && !isFiniteFloat(*pitchOpt) {
		return 0, nil, fmt.Errorf("声の高さには有限の数値を指定してください。")
	}
	if alphaOpt != nil && !isFiniteFloat(*alphaOpt) {
		return 0, nil, fmt.Errorf("声質・声の太さには有限の数値を指定してください。")
	}
	pitch := 0.0
	switch provider {
	case speech.ProviderVoicevox:
		if alphaOpt != nil {
			return 0, nil, fmt.Errorf("声質・声の太さは Open JTalk 専用の設定です（VOICEVOX では指定できません）。")
		}
		if pitchOpt != nil {
			if *pitchOpt < speech.MinVoicevoxPitch || *pitchOpt > speech.MaxVoicevoxPitch {
				return 0, nil, fmt.Errorf("VOICEVOX の声の高さは `%.2f` 〜 `+%.2f` の範囲で指定してください（指定値: `%.2f`）。",
					speech.MinVoicevoxPitch, speech.MaxVoicevoxPitch, *pitchOpt)
			}
			pitch = *pitchOpt
		}
		return pitch, nil, nil
	case speech.ProviderChibi:
		if alphaOpt != nil {
			return 0, nil, fmt.Errorf("声質・声の太さは Open JTalk 専用の設定です（Chibi-TTS では指定できません）。")
		}
		if pitchOpt != nil {
			if *pitchOpt < speech.MinChibiPitch || *pitchOpt > speech.MaxChibiPitch {
				return 0, nil, fmt.Errorf("Chibi-TTS の声の高さは `%.1f` 〜 `+%.1f` の範囲で指定してください（指定値: `%.2f`）。",
					speech.MinChibiPitch, speech.MaxChibiPitch, *pitchOpt)
			}
			pitch = *pitchOpt
		}
		return pitch, nil, nil
	}

	if pitchOpt != nil {
		if *pitchOpt < speech.MinOpenJTalkPitch || *pitchOpt > speech.MaxOpenJTalkPitch {
			return 0, nil, fmt.Errorf("Open JTalk の声の高さは `%.1f` 〜 `+%.1f` の範囲で指定してください（指定値: `%.2f`）。",
				speech.MinOpenJTalkPitch, speech.MaxOpenJTalkPitch, *pitchOpt)
		}
		pitch = *pitchOpt
	}
	var alphaPtr *float64
	if alphaOpt != nil {
		if *alphaOpt < speech.MinOpenJTalkAlpha || *alphaOpt > speech.MaxOpenJTalkAlpha {
			return 0, nil, fmt.Errorf("Open JTalk の声質・声の太さは `%.2f` 〜 `%.2f` の範囲で指定してください（指定値: `%.3f`）。",
				speech.MinOpenJTalkAlpha, speech.MaxOpenJTalkAlpha, *alphaOpt)
		}
		v := *alphaOpt
		alphaPtr = &v
	}
	return pitch, alphaPtr, nil
}

func (b *Bot) handleVoiceCommand(e *events.ApplicationCommandInteractionCreate, data discord.SlashCommandInteractionData) {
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
			b.editDeferred(e, errMsgGenericLoad)
			return
		}
		b.editDeferredV2(e, b.buildVoiceCardForRequest(req, guildCfg, source, avatarURL, ""))
		return
	}

	req, guildCfg, source, notice, err := b.patchUserVoice(ctx, guildID, userID, voiceOpt, speedOpt)
	if err != nil {
		b.editDeferred(e, err.Error())
		return
	}
	b.editDeferredV2(e, b.buildVoiceCardForRequest(req, guildCfg, source, avatarURL, notice))
}

func (b *Bot) patchUserVoice(ctx context.Context, guildID, userID string, voiceOpt *string, speedOpt *float64) (speech.SynthesisRequest, store.GuildSettings, string, string, error) {
	req, origCfg, source, err := b.resolveUserSynthesisRequest(ctx, guildID, userID)
	if err != nil {
		b.logger.Error("failed to load user voice pref for patch", slog.String("guild_id", guildID), slog.String("user_id", userID), slog.Any("err", err))
		return speech.SynthesisRequest{}, store.GuildSettings{}, "", "", fmt.Errorf("%s", errMsgGenericLoad)
	}

	prefGuildID, _, scopeLabel := resolveEditableUserScope(source, guildID)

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
		provider, voiceID, styleID, label, parseErr := b.parseCrossEngineVoiceSelection(*voiceOpt)
		if parseErr != nil {
			return speech.SynthesisRequest{}, store.GuildSettings{}, "", "", fmt.Errorf("⚠️ %s", parseErr.Error())
		}
		next.PitchScale, next.AlphaScale = adaptUserPitchAndAlpha(req, provider)
		next.Provider = provider
		next.VoiceID = voiceID
		next.StyleID = styleID
		parts = append(parts, fmt.Sprintf("声: **%s**（`%s`）", label, ttsui.FormatProviderName(provider)))
	}
	if speedOpt != nil {
		if !isFiniteFloat(*speedOpt) || *speedOpt < speech.MinSpeedScale || *speedOpt > speech.MaxSpeedScale {
			return speech.SynthesisRequest{}, store.GuildSettings{}, "", "", fmt.Errorf("⚠️ 読み上げ速度は `%.2f` 〜 `%.2f` の範囲で指定してください。", speech.MinSpeedScale, speech.MaxSpeedScale)
		}
		next.SpeedScale = *speedOpt
		parts = append(parts, fmt.Sprintf("速度: `%.2fx`", next.SpeedScale))
	}

	if err := b.requireStore(); err != nil {
		b.logger.Error("failed to save user voice pref", slog.String("guild_id", guildID), slog.String("user_id", userID), slog.Any("err", err))
		return speech.SynthesisRequest{}, store.GuildSettings{}, "", "", fmt.Errorf("%s", errMsgGenericSave)
	}
	if err := b.store.UpsertUserPref(ctx, next); err != nil {
		b.logger.Error("failed to save user voice pref", slog.String("guild_id", guildID), slog.String("user_id", userID), slog.Any("err", err))
		return speech.SynthesisRequest{}, store.GuildSettings{}, "", "", fmt.Errorf("%s", errMsgGenericSave)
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
	notice := fmt.Sprintf("✅ ボイス設定を更新しました（%s）: %s", scopeLabel, strings.Join(parts, " / "))
	return updatedReq, guildCfg, newSource, notice, nil
}

func (b *Bot) resetUserVoicePref(ctx context.Context, guildID, userID, scope string) (string, error) {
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
			return "このサーバー限定の個別設定はありません。", nil
		}
		return "🔄 このサーバー限定のボイス設定をリセットしました。", nil
	case "global":
		deleted, err := b.store.DeleteUserPref(ctx, "", userID)
		if err != nil {
			return "", err
		}
		b.invalidateUserPref("", userID)
		if !deleted {
			return "全サーバー共通の個別設定はありません。", nil
		}
		return "🔄 全サーバー共通のボイス設定をリセットしました。", nil
	default:
		n, err := b.store.DeleteAllUserPrefs(ctx, guildID, userID)
		if err != nil {
			return "", err
		}
		b.invalidateUserPref("", userID)
		if n == 0 {
			return "個別設定は登録されていません（既にサーバー既定を使用しています）。", nil
		}
		return "🔄 個別ボイス設定をすべてリセットしました（サーバー既定へ戻ります）。", nil
	}
}

func (b *Bot) parseVoiceSelection(provider, raw string) (voiceID string, styleID int, label string, err error) {
	switch provider {
	case speech.ProviderVoicevox:
		if id, convErr := strconv.Atoi(raw); convErr == nil && id >= 0 {
			if st, ok := b.catalog.Lookup(id); ok {
				return "", st.ID, fmt.Sprintf("%s (ID: %d)", st.DisplayName(), st.ID), nil
			}
			if b.catalog.IsSynced() {
				return "", 0, "", fmt.Errorf("存在しない VOICEVOX スタイル ID です: %d（表示される候補から選択してください）", id)
			}
			return "", id, fmt.Sprintf("スタイル %d", id), nil
		}
		matches := b.catalog.Search(raw, 1)
		if len(matches) == 1 && strings.EqualFold(matches[0].DisplayName(), raw) {
			return "", matches[0].ID, fmt.Sprintf("%s (ID: %d)", matches[0].DisplayName(), matches[0].ID), nil
		}
		return "", 0, "", fmt.Errorf("VOICEVOX のスタイル ID（数値）または表示される候補から選択してください: %q", raw)
	case speech.ProviderChibi:
		v, ok := speech.LookupChibiVoice(raw)
		if !ok {
			return "", 0, "", fmt.Errorf("無効な Chibi-TTS の声です: %q（表示される候補から選択してください）", raw)
		}
		return v.ID, speech.DefaultStyleID, v.Name, nil
	default:
		v, ok := speech.LookupOpenJTalkVoice(raw)
		if !ok {
			return "", 0, "", fmt.Errorf("無効な Open JTalk の声です: %q（表示される候補から選択してください）", raw)
		}
		return v.ID, speech.DefaultStyleID, v.Name, nil
	}
}

func (b *Bot) formatVoiceLabel(provider, voiceID string, styleID int) string {
	switch provider {
	case speech.ProviderVoicevox:
		if st, ok := b.catalog.Lookup(styleID); ok {
			return fmt.Sprintf("%s (ID: %d)", st.DisplayName(), st.ID)
		}
		return fmt.Sprintf("スタイル %d", styleID)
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
