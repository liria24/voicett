package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/discordx"
	"github.com/liria24/voicett/internal/guildguard"
	"github.com/liria24/voicett/internal/guildprofile"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
	ttsui "github.com/liria24/voicett/internal/ui"
)

func (b *Bot) canControlActiveVC(guildID, userID snowflake.ID, member *discord.ResolvedMember) bool {
	return hasManageGuild(member) || b.pipeline.IsMemberInVC(guildID, userID)
}

func (b *Bot) handleCommand(e *events.ApplicationCommandInteractionCreate) {
	if err := guildguard.RequireGuild(e.GuildID()); err != nil {
		b.recordDMRejected(e.User().ID, "slash")
		_ = e.CreateMessage(discord.NewMessageCreate().WithContent(errMsgGuildOnly).WithEphemeral(true))
		return
	}
	data, ok := e.Data.(discord.SlashCommandInteractionData)
	if !ok {
		return
	}

	switch data.CommandName() {
	case "join":
		b.handleJoinCommand(e, data)
	case "leave", "skip":
		b.handleSimpleCommand(e, data, data.CommandName())
	case "voice":
		b.handleVoiceCommand(e, data)
	case "dict":
		b.handleDictCommand(e, data)
	case "settings":
		b.handleSettingsCommand(e, data)
	case "profile":
		b.handleProfileCommand(e)
	case "feedback":
		b.handleFeedbackCommand(e)
	case "help":
		_ = e.CreateMessage(ttsui.BuildHelpMessage(botAvatarURL(e.Client())))
	}
}

func (b *Bot) profileHandler() *guildprofile.Handler {
	return guildprofile.NewHandler(guildprofile.HandlerConfig{
		Prefix:          voicettProfilePrefix,
		BotDisplayName:  "voicett",
		AccentColor:     ttsui.AccentColor,
		AutoBio:         b.buildAutoBio,
		Logger:          b.logger,
		ManageDeniedMsg: errMsgManageRequired,
	})
}

func (b *Bot) handleProfileCommand(e *events.ApplicationCommandInteractionCreate) {
	canManage := hasManageGuild(e.Member())
	if !canManage {
		b.recordPermDenied(e.GuildID(), e.User().ID, "profile")
	}
	b.profileHandler().HandleSlashCommand(e, canManage)
}

func (b *Bot) buildAutoBio() string {
	return guildprofile.ClampBio("Discord ボイスチャンネル読み上げ Bot（VOICEVOX / Chibi-TTS / Open JTalk）\n/join で接続・/voice で声設定・/dict で読み替え辞書・/help で一覧")
}

func (b *Bot) handleJoinCommand(e *events.ApplicationCommandInteractionCreate, data discord.SlashCommandInteractionData) {
	guildID := *e.GuildID()

	// Validate and start Join before responding so errors remain ephemeral while success posts a public control panel.
	vs, ok := e.Client().Caches.VoiceState(guildID, e.User().ID)
	if !ok || vs.ChannelID == nil || *vs.ChannelID == 0 {
		b.replyEphemeral(e, "⚠️ 先にボイスチャンネルへ参加してから `/join` を実行してください。")
		return
	}
	vcID := *vs.ChannelID
	if ch, found := e.Client().Caches.Channel(vcID); found && ch.Type() == discord.ChannelTypeGuildStageVoice {
		b.replyEphemeral(e, "⚠️ ステージチャンネルは読み上げに対応していません。通常のボイスチャンネルをご利用ください。")
		return
	}

	textChID := e.Channel().ID()
	if optCh, ok := data.OptChannel("text_channel"); ok {
		if optCh.Type == discord.ChannelTypeGuildStageVoice {
			b.replyEphemeral(e, "⚠️ ステージチャンネルは選択できません。")
			return
		}
		textChID = optCh.ID
	}

	initialMembers := make(map[snowflake.ID]struct{})
	for memberVS := range e.Client().Caches.VoiceStates(guildID) {
		if memberVS.ChannelID == nil || *memberVS.ChannelID != vcID || memberVS.UserID == e.Client().ID() {
			continue
		}
		if m, mOK := e.Client().Caches.Member(guildID, memberVS.UserID); mOK && m.User.Bot {
			continue
		}
		initialMembers[memberVS.UserID] = struct{}{}
	}
	initialMembers[e.User().ID] = struct{}{}

	panelResult := make(chan bool, 1)
	if err := b.pipeline.Join(context.Background(), guildID, vcID, textChID, initialMembers, func(openErr error) {
		if openErr == nil {
			return
		}
		b.logger.Error("async voice open failed", slog.String("guild_id", guildID.String()), slog.Any("err", openErr))
		if ok := <-panelResult; !ok {
			return
		}
		uCtx, uCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer uCancel()
		errCard := []discord.LayoutComponent{
			discord.NewContainer(
				discord.NewTextDisplay("### ❌ ボイスチャンネルへの接続に失敗しました"),
				discord.NewTextDisplay(fmt.Sprintf("対象チャンネル: <#%d>\n接続権限や人数制限をご確認のうえ、もう一度 `/join` を実行してください。", vcID)),
			).WithAccentColor(0xEF4444),
		}
		if _, uErr := e.Client().Rest.UpdateInteractionResponse(
			e.ApplicationID(),
			e.Token(),
			discord.NewMessageUpdateV2(errCard...),
			rest.WithCtx(uCtx),
		); uErr != nil {
			b.logger.Warn("failed to update /join panel after open failure", slog.String("guild_id", guildID.String()), slog.Any("err", uErr))
		}
	}); err != nil {
		b.logger.Error("failed to start voice join", slog.String("guild_id", guildID.String()), slog.Any("err", err))
		b.replyEphemeral(e, "❌ ボイス接続の開始に失敗しました。時間をおいて再度お試しください。")
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	cfg, cfgErr := b.loadGuildSettings(ctx, guildID.String())
	cancel()
	if cfgErr != nil {
		b.logger.Warn("failed to load guild settings on /join", slog.String("guild_id", guildID.String()), slog.Any("err", cfgErr))
		cfg = b.defaultGuildSettings(guildID.String())
	}
	b.pipeline.SetAutoReadVCChat(guildID, cfg.AutoReadTextInVoice)

	panel := ttsui.BuildJoinPanelComponents(vcID, textChID, toGuildSettingsView(cfg), botAvatarURL(e.Client()))
	err := e.CreateMessage(discord.NewMessageCreateV2(panel...))
	if err != nil {
		b.logger.Warn("failed to send /join control panel", slog.String("guild_id", guildID.String()), slog.Any("err", err))
	}
	panelResult <- (err == nil)
	close(panelResult)

	// Trigger caller-only prewarm asynchronously after the initial 3s interaction response is sent.
	go b.handleJoinPrewarm(guildID, e.User().ID)
}

func (b *Bot) handleSimpleCommand(e *events.ApplicationCommandInteractionCreate, data discord.SlashCommandInteractionData, action string) {
	if err := e.DeferCreateMessage(true); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	guildID := *e.GuildID()

	switch action {
	case "leave":
		if _, _, connected := b.pipeline.MonitoredChannels(guildID); connected && !b.canControlActiveVC(guildID, e.User().ID, e.Member()) {
			b.recordPermDenied(e.GuildID(), e.User().ID, "leave")
			b.editDeferred(e, errMsgVCControlRequired)
			return
		}
		if !b.pipeline.Leave(ctx, guildID) {
			if b.store != nil {
				_ = b.store.DeleteActiveSession(ctx, guildID.String())
			}
			b.editDeferred(e, errMsgNotConnected)
			return
		}
		if b.store != nil {
			_ = b.store.DeleteActiveSession(ctx, guildID.String())
		}
		b.editDeferred(e, "👋 ボイスチャンネルから切断しました。")

	case "skip":
		if _, _, connected := b.pipeline.MonitoredChannels(guildID); connected && !b.canControlActiveVC(guildID, e.User().ID, e.Member()) {
			b.recordPermDenied(e.GuildID(), e.User().ID, "skip")
			b.editDeferred(e, errMsgVCControlRequired)
			return
		}
		skipAll, _ := data.OptBool("all")
		if skipAll {
			if !b.pipeline.Skip(guildID) {
				b.editDeferred(e, errMsgNotConnected)
				return
			}
			b.editDeferred(e, "⏭️ 現在の読み上げと待機キューをすべてスキップしました。")
			return
		}
		if !b.pipeline.SkipCurrent(guildID) {
			b.editDeferred(e, errMsgNotConnected)
			return
		}
		b.editDeferred(e, "⏭️ 現在再生中の読み上げをスキップしました。")
	}
}

func (b *Bot) handleSettingsCommand(e *events.ApplicationCommandInteractionCreate, data discord.SlashCommandInteractionData) {
	if err := e.DeferCreateMessage(true); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	guildID := e.GuildID().String()
	canManage := hasManageGuild(e.Member())

	provOpt, hasProv := data.OptString("provider")
	voiceOpt, hasVoice := data.OptString("voice")
	speedOpt, hasSpeed := data.OptFloat("speed")
	volOpt, hasVol := data.OptInt("volume")
	autoAssignOpt, hasAutoAssign := data.OptBool("auto_assign")
	autoReadOpt, hasAutoRead := data.OptBool("auto_read_text_in_voice")
	vcOnlyOpt, hasVCOnly := data.OptBool("vc_members_only")
	allowMemberDictOpt, hasAllowMemberDict := data.OptBool("allow_member_dict")
	hasAnyUpdate := hasProv || hasVoice || hasSpeed || hasVol || hasAutoAssign || hasAutoRead || hasVCOnly || hasAllowMemberDict

	if hasAnyUpdate && !canManage {
		b.recordPermDenied(e.GuildID(), e.User().ID, "settings")
		b.editDeferred(e, errMsgManageRequired)
		return
	}

	cfg, err := b.loadGuildSettings(ctx, guildID)
	if err != nil {
		b.logger.Error("failed to get guild settings", slog.String("guild_id", guildID), slog.Any("err", err))
		b.editDeferred(e, errMsgGenericLoad)
		return
	}

	if !hasAnyUpdate {
		b.editDeferredV2(e, b.buildSettingsCardForConfig(cfg, botAvatarURL(e.Client()), canManage, ""))
		return
	}

	if hasProv {
		if !isValidProvider(provOpt) {
			b.editDeferred(e, "⚠️ 無効な読み上げエンジンです（Open JTalk / Chibi-TTS / VOICEVOX から選択してください）。")
			return
		}
		applyGuildProviderSwitch(&cfg, provOpt)
	}
	if hasVoice && strings.TrimSpace(voiceOpt) != "" {
		voiceID, styleID, _, err := b.parseVoiceSelection(cfg.DefaultProvider, voiceOpt)
		if err != nil {
			b.editDeferred(e, "⚠️ "+err.Error())
			return
		}
		if cfg.DefaultProvider == speech.ProviderVoicevox {
			cfg.StyleID = styleID
		} else {
			cfg.DefaultVoiceID = voiceID
		}
	}
	if hasSpeed {
		if !isFiniteFloat(speedOpt) || speedOpt < speech.MinSpeedScale || speedOpt > speech.MaxSpeedScale {
			b.editDeferred(e, fmt.Sprintf("⚠️ 読み上げ速度は `%.2f` 〜 `%.2f` の範囲で指定してください。", speech.MinSpeedScale, speech.MaxSpeedScale))
			return
		}
		cfg.SpeedScale = speech.ClampSpeedScale(speedOpt)
	}
	if hasVol {
		if volOpt < speech.MinVolumePercent || volOpt > speech.MaxVolumePercent {
			b.editDeferred(e, fmt.Sprintf("⚠️ 音量は `%d` 〜 `%d`%% の範囲で指定してください。", speech.MinVolumePercent, speech.MaxVolumePercent))
			return
		}
		cfg.VolumePercent = volOpt
	}
	if hasAutoAssign {
		cfg.AutoAssignVoice = autoAssignOpt
	}
	if hasAutoRead {
		cfg.AutoReadTextInVoice = autoReadOpt
	}
	if hasVCOnly {
		cfg.ReadVCMembersOnly = vcOnlyOpt
	}
	if hasAllowMemberDict {
		cfg.AllowMemberDict = allowMemberDictOpt
	}

	if err := b.requireStore(); err != nil {
		b.logger.Error("failed to save guild settings", slog.String("guild_id", guildID), slog.Any("err", err))
		b.editDeferred(e, errMsgGenericSave)
		return
	}
	if err := b.store.UpsertGuildSettings(ctx, cfg); err != nil {
		b.logger.Error("failed to save guild settings", slog.String("guild_id", guildID), slog.Any("err", err))
		b.editDeferred(e, errMsgGenericSave)
		return
	}
	b.invalidateGuildSettings(guildID)
	if hasAutoRead && e.GuildID() != nil {
		b.pipeline.SetAutoReadVCChat(*e.GuildID(), cfg.AutoReadTextInVoice)
	}

	b.editDeferredV2(e, b.buildSettingsCardForConfig(cfg, botAvatarURL(e.Client()), canManage, "✅ サーバー既定設定を更新しました。"))
}

func (b *Bot) handleDictCommand(e *events.ApplicationCommandInteractionCreate, data discord.SlashCommandInteractionData) {
	if err := e.DeferCreateMessage(true); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	sub := ""
	if data.SubCommandName != nil {
		sub = *data.SubCommandName
	}
	guildID := e.GuildID().String()
	userID := e.User().ID.String()
	canManage := hasManageGuild(e.Member())

	guildCfg, err := b.loadGuildSettings(ctx, guildID)
	if err != nil {
		b.logger.Error("failed to load guild settings for /dict", slog.String("guild_id", guildID), slog.Any("err", err))
		b.editDeferred(e, errMsgGenericLoad)
		return
	}
	canEditDict := canManage || guildCfg.AllowMemberDict

	switch sub {
	case "add":
		if !canEditDict {
			b.recordPermDenied(e.GuildID(), e.User().ID, "dict_add")
			b.editDeferred(e, errMsgDictPerm)
			return
		}
		word := strings.TrimSpace(data.String("word"))
		reading := data.String("reading")

		saved, err := b.saveDictEntry(ctx, guildID, userID, word, reading, false, -1)
		if err != nil {
			b.editDeferred(e, err.Error())
			return
		}
		b.editDeferred(e, fmt.Sprintf(
			"✅ 辞書に登録しました（ID: `#%d`）\n`%s` → `%s`",
			saved.EntryID, saved.Pattern, saved.Replacement,
		))

	case "remove":
		if !canEditDict {
			b.recordPermDenied(e.GuildID(), e.User().ID, "dict_remove")
			b.editDeferred(e, errMsgDictPerm)
			return
		}
		rawTarget := strings.TrimSpace(data.String("word"))
		entries, err := b.listDictEntries(ctx, guildID)
		if err != nil {
			b.logger.Error("failed to list dict entries for remove", slog.String("guild_id", guildID), slog.Any("err", err))
			b.editDeferred(e, errMsgGenericList)
			return
		}
		target, errMsg := b.resolveDictRemovalTarget(entries, rawTarget, canManage)
		if errMsg != "" {
			if errMsg == errMsgDictRegexPerm {
				b.recordPermDenied(e.GuildID(), e.User().ID, "dict_remove_regex")
			}
			b.editDeferred(e, errMsg)
			return
		}
		if target == nil {
			b.editDeferred(e, fmt.Sprintf("⚠️ 該当する辞書エントリが見つかりませんでした: `%s`", rawTarget))
			return
		}
		found, err := b.removeDictEntry(ctx, guildID, userID, target.EntryID)
		if err != nil {
			b.logger.Error("failed to delete dict entry", slog.String("guild_id", guildID), slog.Int64("entry_id", target.EntryID), slog.Any("err", err))
			b.editDeferred(e, errMsgGenericDelete)
			return
		}
		if !found {
			b.editDeferred(e, fmt.Sprintf("⚠️ 該当する辞書エントリが見つかりませんでした: `%s`", rawTarget))
			return
		}
		b.editDeferred(e, fmt.Sprintf("🗑️ 辞書エントリ `#%d`（`%s` → `%s`）を削除しました。", target.EntryID, target.Pattern, target.Replacement))

	case "list":
		entries, err := b.listDictEntries(ctx, guildID)
		if err != nil {
			b.logger.Error("failed to list dict entries", slog.String("guild_id", guildID), slog.Any("err", err))
			b.editDeferred(e, errMsgGenericList)
			return
		}
		b.editDeferredV2(e, ttsui.BuildDictListComponents(toDictEntryViews(entries), 0, canManage, guildCfg.AllowMemberDict, ""))

	default:
		b.editDeferred(e, "⚠️ 未対応のサブコマンドです。")
	}
}

func (b *Bot) resolveDictRemovalTarget(entries []store.DictEntry, raw string, canManage bool) (*store.DictEntry, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, "⚠️ 削除する単語または ID を指定してください。"
	}
	idCandidate := strings.TrimPrefix(trimmed, "#")
	if id, err := strconv.ParseInt(idCandidate, 10, 64); err == nil && id >= 1 {
		for i := range entries {
			if entries[i].EntryID == id {
				if entries[i].IsRegex && !canManage {
					return nil, errMsgDictRegexPerm
				}
				cp := entries[i]
				return &cp, ""
			}
		}
	}

	var plainMatch *store.DictEntry
	var regexMatch *store.DictEntry
	for i := range entries {
		if entries[i].Pattern == trimmed {
			if !entries[i].IsRegex && plainMatch == nil {
				cp := entries[i]
				plainMatch = &cp
			} else if entries[i].IsRegex && regexMatch == nil {
				cp := entries[i]
				regexMatch = &cp
			}
		}
	}
	if plainMatch != nil {
		return plainMatch, ""
	}
	if regexMatch != nil {
		if !canManage {
			return nil, errMsgDictRegexPerm
		}
		return regexMatch, ""
	}
	return nil, ""
}

func (b *Bot) saveDictEntry(ctx context.Context, guildID, userID, pattern, replacement string, isRegex bool, priority int) (store.DictEntry, error) {
	preservePriority := priority < 0
	if preservePriority {
		priority = 100
	}
	draft := store.DictEntry{
		GuildID:     guildID,
		Pattern:     pattern,
		IsRegex:     isRegex,
		Replacement: replacement,
		Priority:    priority,
		CreatedBy:   userID,
	}
	if _, err := speech.ValidateAndCompileDictEntry(draft); err != nil {
		if errors.Is(err, speech.ErrInvalidRegex) {
			b.security.RecordDictInvalidRegex(guildID, userID)
			b.logger.Debug("rejected invalid dict regex", slog.String("guild_id", guildID), slog.String("user_id", userID), slog.Any("err", err))
			if strings.Contains(err.Error(), "空文字に一致") {
				return store.DictEntry{}, errors.New("⚠️ 空文字に一致する正規表現は登録できません。")
			}
			return store.DictEntry{}, errors.New("⚠️ 正規表現の書き方が正しくありません。記号の対応などを確認してください。")
		}
		return store.DictEntry{}, fmt.Errorf("⚠️ %s", err.Error())
	}

	if err := b.requireStore(); err != nil {
		b.logger.Error("failed to upsert dict entry", slog.String("guild_id", guildID), slog.Any("err", err))
		return store.DictEntry{}, fmt.Errorf("%s", errMsgGenericSave)
	}
	existing, err := b.store.ListDictEntries(ctx, guildID)
	if err != nil {
		b.logger.Error("failed to list dict entries for add", slog.String("guild_id", guildID), slog.Any("err", err))
		return store.DictEntry{}, fmt.Errorf("%s", errMsgGenericLoad)
	}
	trimmedPattern := strings.TrimSpace(pattern)
	alreadyExists := false
	for _, ent := range existing {
		if ent.Pattern == trimmedPattern && ent.IsRegex == isRegex {
			alreadyExists = true
			if preservePriority {
				draft.Priority = ent.Priority
			}
			break
		}
	}
	if !alreadyExists && len(existing) >= speech.MaxDictEntriesPerGuild {
		return store.DictEntry{}, fmt.Errorf("⚠️ 1サーバーあたりの辞書上限（%d 件）に達しています。", speech.MaxDictEntriesPerGuild)
	}
	draft.Pattern = trimmedPattern

	saved, err := b.store.UpsertDictEntry(ctx, draft)
	if err != nil {
		b.logger.Error("failed to upsert dict entry", slog.String("guild_id", guildID), slog.Any("err", err))
		return store.DictEntry{}, fmt.Errorf("%s", errMsgGenericSave)
	}
	b.dictCache.Invalidate(guildID)
	b.security.RecordDictMutation(guildID, userID, "add")
	return saved, nil
}

func (b *Bot) removeDictEntry(ctx context.Context, guildID, userID string, id int64) (bool, error) {
	if err := b.requireStore(); err != nil {
		return false, err
	}
	deleted, err := b.store.DeleteDictEntry(ctx, guildID, id)
	if err != nil {
		return false, err
	}
	if !deleted {
		return false, nil
	}
	b.dictCache.Invalidate(guildID)
	b.security.RecordDictMutation(guildID, userID, "remove")
	return true, nil
}

func clampChoiceName(s string) string {
	return ttsui.ClampChoiceName(s)
}

func hasManageGuild(member *discord.ResolvedMember) bool {
	return discordx.HasManageGuild(member)
}

func (b *Bot) replyEphemeral(e *events.ApplicationCommandInteractionCreate, content string) {
	discordx.ReplyEphemeral(e, b.logger, content)
}

func (b *Bot) editDeferred(e *events.ApplicationCommandInteractionCreate, content string) {
	discordx.EditDeferred(e, b.logger, slog.LevelDebug, content)
}

func (b *Bot) editDeferredV2(e *events.ApplicationCommandInteractionCreate, components []discord.LayoutComponent) {
	discordx.EditDeferredV2(e, b.logger, components)
}
