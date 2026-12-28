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
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
	ttsui "github.com/liria24/voicett/internal/ui"
)

func (b *Bot) canControlActiveVC(guildID, userID snowflake.ID, member *discord.ResolvedMember) bool {
	return hasManageGuild(member) || b.pipeline.IsMemberInVC(guildID, userID)
}

func (b *Bot) handleCommand(e *events.ApplicationCommandInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	if err := guildguard.RequireGuild(e.GuildID()); err != nil {
		b.recordDMRejected(e.User().ID, "slash")
		_ = e.CreateMessage(discord.NewMessageCreate().WithContent(i18n.Catalog(loc).ErrGuildOnly).WithEphemeral(true))
		return
	}
	data, ok := e.Data.(discord.SlashCommandInteractionData)
	if !ok {
		return
	}

	switch data.CommandName() {
	case "join":
		b.handleJoinCommand(e, data, loc)
	case "leave", "skip":
		b.handleSimpleCommand(e, data, data.CommandName(), loc)
	case "voice":
		b.handleVoiceCommand(e, data, loc)
	case "dict":
		b.handleDictCommand(e, data, loc)
	case "settings":
		b.handleSettingsCommand(e, data, loc)
	case "profile":
		b.handleProfileCommand(e)
	case "feedback":
		b.handleFeedbackCommand(e, loc)
	case "help":
		_ = e.CreateMessage(ttsui.BuildHelpMessage(loc, botAvatarURL(e.Client())))
	}
}

func (b *Bot) profileHandler() *guildprofile.Handler {
	return guildprofile.NewHandler(guildprofile.HandlerConfig{
		Prefix:          voicettProfilePrefix,
		BotDisplayName:  "voicett",
		AccentColor:     ttsui.AccentColor,
		AutoBio:         b.buildAutoBio,
		Logger:          b.logger,
		ManageDeniedMsg: func(loc i18n.Locale) string { return i18n.Catalog(loc).ErrManageRequired },
	})
}

func (b *Bot) handleProfileCommand(e *events.ApplicationCommandInteractionCreate) {
	canManage := hasManageGuild(e.Member())
	if !canManage {
		b.recordPermDenied(e.GuildID(), e.User().ID, "profile")
	}
	b.profileHandler().HandleSlashCommand(e, canManage)
}

func (b *Bot) buildAutoBio(loc i18n.Locale) string {
	return guildprofile.ClampBio(i18n.Catalog(loc).AutoBio)
}

type joinPanelOutcome struct {
	sent     bool
	loc      i18n.Locale
	rollback func()
}

func (b *Bot) handleJoinCommand(e *events.ApplicationCommandInteractionCreate, data discord.SlashCommandInteractionData, userLoc i18n.Locale) {
	mUser := i18n.Catalog(userLoc)
	guildID := *e.GuildID()

	// Validate and start Join before responding so errors remain ephemeral while success posts a public control panel.
	vs, ok := e.Client().Caches.VoiceState(guildID, e.User().ID)
	if !ok || vs.ChannelID == nil || *vs.ChannelID == 0 {
		b.replyEphemeral(e, mUser.JoinNeedVC)
		return
	}
	vcID := *vs.ChannelID
	if ch, found := e.Client().Caches.Channel(vcID); found && ch.Type() == discord.ChannelTypeGuildStageVoice {
		b.replyEphemeral(e, mUser.JoinNoStageVC)
		return
	}

	textChID := e.Channel().ID()
	if optCh, ok := data.OptChannel("text_channel"); ok {
		if optCh.Type == discord.ChannelTypeGuildStageVoice {
			b.replyEphemeral(e, mUser.JoinNoStageText)
			return
		}
		textChID = optCh.ID
	}

	initialMembers := make(map[snowflake.ID]struct{})
	memberStates := make([]vcMemberVoiceState, 0, 8)
	for memberVS := range e.Client().Caches.VoiceStates(guildID) {
		if memberVS.ChannelID == nil || *memberVS.ChannelID != vcID || memberVS.UserID == e.Client().ID() {
			continue
		}
		if m, mOK := e.Client().Caches.Member(guildID, memberVS.UserID); mOK && m.User.Bot {
			continue
		}
		initialMembers[memberVS.UserID] = struct{}{}
		memberStates = append(memberStates, vcMemberVoiceState{
			UserID:   memberVS.UserID,
			SelfMute: memberVS.SelfMute,
			Mute:     memberVS.GuildMute,
			SelfDeaf: memberVS.SelfDeaf,
			Deaf:     memberVS.GuildDeaf,
		})
	}
	if _, hasCaller := initialMembers[e.User().ID]; !hasCaller {
		memberStates = append(memberStates, vcMemberVoiceState{
			UserID:   e.User().ID,
			SelfMute: vs.SelfMute,
			Mute:     vs.GuildMute,
			SelfDeaf: vs.SelfDeaf,
			Deaf:     vs.GuildDeaf,
		})
	}
	initialMembers[e.User().ID] = struct{}{}

	panelOutcome := make(chan joinPanelOutcome, 1)
	if err := b.pipeline.Join(context.Background(), guildID, vcID, textChID, initialMembers, func(openErr error) {
		if openErr == nil {
			return
		}
		b.logger.Error("async voice open failed", slog.String("guild_id", guildID.String()), slog.Any("err", openErr))
		outcome := <-panelOutcome
		// Do not roll back the changelog read cursor when the session was superseded by a newer /join or /leave.
		if outcome.rollback != nil && !errors.Is(openErr, context.Canceled) {
			outcome.rollback()
		}
		if !outcome.sent {
			return
		}
		mErr := i18n.Catalog(outcome.loc)
		uCtx, uCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer uCancel()
		errCard := []discord.LayoutComponent{
			discord.NewContainer(
				discord.NewTextDisplay(mErr.JoinOpenFailTitle),
				discord.NewTextDisplay(fmt.Sprintf(mErr.JoinOpenFailBodyFmt, vcID)),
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
		b.replyEphemeral(e, mUser.JoinStartFailed)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	cfg, cfgErr := b.loadGuildSettings(ctx, guildID.String())
	if cfgErr != nil {
		b.logger.Warn("failed to load guild settings on /join", slog.String("guild_id", guildID.String()), slog.Any("err", cfgErr))
		cfg = b.defaultGuildSettings(guildID.String())
	}
	guildLoc := i18n.ResolveGuildLocale(cfg.Locale, e.GuildLocale(), e.Locale())
	changelogPlan := b.prepareJoinChangelogNotice(ctx, guildID.String(), guildLoc)
	cancel()

	b.pipeline.SetAutoReadVCChat(guildID, cfg.AutoReadTextInVoice)

	panel := ttsui.BuildJoinPanelComponents(guildLoc, vcID, textChID, toGuildSettingsView(cfg), botAvatarURL(e.Client()), changelogPlan.notice)
	err := e.CreateMessage(discord.NewMessageCreateV2(panel...).WithAllowedMentions(&discord.AllowedMentions{}))
	if err != nil {
		b.logger.Warn("failed to send /join control panel", slog.String("guild_id", guildID.String()), slog.Any("err", err))
	} else if changelogPlan.commit != nil {
		changelogPlan.commit()
	}
	var rollbackFn func()
	if err == nil {
		rollbackFn = changelogPlan.rollback
	}
	panelOutcome <- joinPanelOutcome{sent: err == nil, loc: guildLoc, rollback: rollbackFn}
	close(panelOutcome)

	// Trigger predictive prewarm asynchronously after the initial 3s interaction response is sent.
	go b.handleJoinPrewarmWithMembers(guildID, e.User().ID, memberStates)
}

func (b *Bot) handleSimpleCommand(e *events.ApplicationCommandInteractionCreate, data discord.SlashCommandInteractionData, action string, loc i18n.Locale) {
	m := i18n.Catalog(loc)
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
			b.editDeferred(e, m.ErrVCControlRequired)
			return
		}
		if !b.pipeline.Leave(ctx, guildID) {
			if b.store != nil {
				_ = b.store.DeleteActiveSession(ctx, guildID.String())
			}
			b.editDeferred(e, m.ErrNotConnected)
			return
		}
		if b.store != nil {
			_ = b.store.DeleteActiveSession(ctx, guildID.String())
		}
		b.editDeferred(e, m.LeaveSuccess)

	case "skip":
		if _, _, connected := b.pipeline.MonitoredChannels(guildID); connected && !b.canControlActiveVC(guildID, e.User().ID, e.Member()) {
			b.recordPermDenied(e.GuildID(), e.User().ID, "skip")
			b.editDeferred(e, m.ErrVCControlRequired)
			return
		}
		skipAll, _ := data.OptBool("all")
		if skipAll {
			if !b.pipeline.Skip(guildID) {
				b.editDeferred(e, m.ErrNotConnected)
				return
			}
			b.editDeferred(e, m.SkipAllSuccess)
			return
		}
		if !b.pipeline.SkipCurrent(guildID) {
			b.editDeferred(e, m.ErrNotConnected)
			return
		}
		b.editDeferred(e, m.SkipCurrentSuccess)
	}
}

func (b *Bot) handleSettingsCommand(e *events.ApplicationCommandInteractionCreate, data discord.SlashCommandInteractionData, loc i18n.Locale) {
	m := i18n.Catalog(loc)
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
	langOpt, hasLang := data.OptString("language")
	hasAnyUpdate := hasProv || hasVoice || hasSpeed || hasVol || hasAutoAssign || hasAutoRead || hasVCOnly || hasAllowMemberDict || hasLang

	if hasAnyUpdate && !canManage {
		b.recordPermDenied(e.GuildID(), e.User().ID, "settings")
		b.editDeferred(e, m.ErrManageRequired)
		return
	}

	cfg, err := b.loadGuildSettings(ctx, guildID)
	if err != nil {
		b.logger.Error("failed to get guild settings", slog.String("guild_id", guildID), slog.Any("err", err))
		b.editDeferred(e, m.ErrGenericLoad)
		return
	}

	if !hasAnyUpdate {
		b.editDeferredV2(e, b.buildSettingsCardForConfig(loc, cfg, botAvatarURL(e.Client()), canManage, ""))
		return
	}

	if hasProv {
		if !isValidProvider(provOpt) {
			b.editDeferred(e, m.SettingsErrProvider)
			return
		}
		applyGuildProviderSwitch(&cfg, provOpt)
	}
	if hasVoice && strings.TrimSpace(voiceOpt) != "" {
		voiceID, styleID, _, err := b.parseVoiceSelection(loc, cfg.DefaultProvider, voiceOpt)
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
			b.editDeferred(e, fmt.Sprintf(m.SettingsErrSpeedRangeFmt, speech.MinSpeedScale, speech.MaxSpeedScale))
			return
		}
		cfg.SpeedScale = speech.ClampSpeedScale(speedOpt)
	}
	if hasVol {
		if volOpt < speech.MinVolumePercent || volOpt > speech.MaxVolumePercent {
			b.editDeferred(e, fmt.Sprintf(m.SettingsErrVolumeRangeFmt, speech.MinVolumePercent, speech.MaxVolumePercent))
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
	if hasLang {
		parsedLang, ok := i18n.ParseGuildLocaleSetting(langOpt)
		if !ok {
			b.editDeferred(e, m.ErrInvalidLanguage)
			return
		}
		cfg.Locale = parsedLang
	}

	if err := b.requireStore(); err != nil {
		b.logger.Error("failed to save guild settings", slog.String("guild_id", guildID), slog.Any("err", err))
		b.editDeferred(e, m.ErrGenericSave)
		return
	}
	if err := b.store.UpsertGuildSettings(ctx, cfg); err != nil {
		b.logger.Error("failed to save guild settings", slog.String("guild_id", guildID), slog.Any("err", err))
		b.editDeferred(e, m.ErrGenericSave)
		return
	}
	b.invalidateGuildSettings(guildID)
	if hasAutoRead && e.GuildID() != nil {
		b.pipeline.SetAutoReadVCChat(*e.GuildID(), cfg.AutoReadTextInVoice)
	}

	b.editDeferredV2(e, b.buildSettingsCardForConfig(loc, cfg, botAvatarURL(e.Client()), canManage, m.SettingsNoticeUpdated))
}

func (b *Bot) handleDictCommand(e *events.ApplicationCommandInteractionCreate, data discord.SlashCommandInteractionData, loc i18n.Locale) {
	m := i18n.Catalog(loc)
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
		b.editDeferred(e, m.ErrGenericLoad)
		return
	}
	canEditDict := canManage || guildCfg.AllowMemberDict

	switch sub {
	case "add":
		if !canEditDict {
			b.recordPermDenied(e.GuildID(), e.User().ID, "dict_add")
			b.editDeferred(e, m.ErrDictPerm)
			return
		}
		word := strings.TrimSpace(data.String("word"))
		reading := data.String("reading")

		saved, err := b.saveDictEntryLocale(ctx, loc, guildID, userID, word, reading, false, -1)
		if err != nil {
			b.editDeferred(e, err.Error())
			return
		}
		b.editDeferred(e, fmt.Sprintf(m.DictNoticeAddedCmdFmt, saved.EntryID, saved.Pattern, saved.Replacement))

	case "remove":
		if !canEditDict {
			b.recordPermDenied(e.GuildID(), e.User().ID, "dict_remove")
			b.editDeferred(e, m.ErrDictPerm)
			return
		}
		rawTarget := strings.TrimSpace(data.String("word"))
		entries, err := b.listDictEntries(ctx, guildID)
		if err != nil {
			b.logger.Error("failed to list dict entries for remove", slog.String("guild_id", guildID), slog.Any("err", err))
			b.editDeferred(e, m.ErrGenericList)
			return
		}
		target, errMsg := b.resolveDictRemovalTargetLocale(loc, entries, rawTarget, canManage)
		if errMsg != "" {
			if errMsg == m.ErrDictRegexPerm {
				b.recordPermDenied(e.GuildID(), e.User().ID, "dict_remove_regex")
			}
			b.editDeferred(e, errMsg)
			return
		}
		if target == nil {
			b.editDeferred(e, fmt.Sprintf(m.DictErrNotFoundFmt, rawTarget))
			return
		}
		found, err := b.removeDictEntry(ctx, guildID, userID, target.EntryID)
		if err != nil {
			b.logger.Error("failed to delete dict entry", slog.String("guild_id", guildID), slog.Int64("entry_id", target.EntryID), slog.Any("err", err))
			b.editDeferred(e, m.ErrGenericDelete)
			return
		}
		if !found {
			b.editDeferred(e, fmt.Sprintf(m.DictErrNotFoundFmt, rawTarget))
			return
		}
		b.editDeferred(e, fmt.Sprintf(m.DictNoticeRemovedFmt, target.EntryID, target.Pattern, target.Replacement))

	case "list":
		entries, err := b.listDictEntries(ctx, guildID)
		if err != nil {
			b.logger.Error("failed to list dict entries", slog.String("guild_id", guildID), slog.Any("err", err))
			b.editDeferred(e, m.ErrGenericList)
			return
		}
		b.editDeferredV2(e, ttsui.BuildDictListComponents(loc, toDictEntryViews(entries), 0, canManage, guildCfg.AllowMemberDict, ""))

	default:
		b.editDeferred(e, m.ErrUnsupportedSubcmd)
	}
}

func (b *Bot) resolveDictRemovalTarget(entries []store.DictEntry, raw string, canManage bool) (*store.DictEntry, string) {
	return b.resolveDictRemovalTargetLocale(i18n.LocaleJA, entries, raw, canManage)
}

func (b *Bot) resolveDictRemovalTargetLocale(loc i18n.Locale, entries []store.DictEntry, raw string, canManage bool) (*store.DictEntry, string) {
	m := i18n.Catalog(loc)
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, m.DictErrTargetEmpty
	}
	idCandidate := strings.TrimPrefix(trimmed, "#")
	if id, err := strconv.ParseInt(idCandidate, 10, 64); err == nil && id >= 1 {
		for i := range entries {
			if entries[i].EntryID == id {
				if entries[i].IsRegex && !canManage {
					return nil, m.ErrDictRegexPerm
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
			return nil, m.ErrDictRegexPerm
		}
		return regexMatch, ""
	}
	return nil, ""
}

func (b *Bot) saveDictEntry(ctx context.Context, guildID, userID, pattern, replacement string, isRegex bool, priority int) (store.DictEntry, error) {
	return b.saveDictEntryLocale(ctx, i18n.LocaleJA, guildID, userID, pattern, replacement, isRegex, priority)
}

func (b *Bot) saveDictEntryLocale(ctx context.Context, loc i18n.Locale, guildID, userID, pattern, replacement string, isRegex bool, priority int) (store.DictEntry, error) {
	m := i18n.Catalog(loc)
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
		switch {
		case errors.Is(err, speech.ErrDictRegexEmptyMatch):
			b.security.RecordDictInvalidRegex(guildID, userID)
			b.logger.Debug("rejected empty-matching dict regex", slog.String("guild_id", guildID), slog.String("user_id", userID), slog.Any("err", err))
			return store.DictEntry{}, errors.New(m.DictErrRegexEmptyMatch)
		case errors.Is(err, speech.ErrInvalidRegex):
			b.security.RecordDictInvalidRegex(guildID, userID)
			b.logger.Debug("rejected invalid dict regex", slog.String("guild_id", guildID), slog.String("user_id", userID), slog.Any("err", err))
			return store.DictEntry{}, errors.New(m.DictErrRegexInvalid)
		case errors.Is(err, speech.ErrDictPatternEmpty):
			return store.DictEntry{}, errors.New(m.DictErrPatternEmpty)
		case errors.Is(err, speech.ErrDictPatternTooLong):
			return store.DictEntry{}, fmt.Errorf(m.DictErrPatternTooLongFmt, speech.MaxDictPatternRunes)
		case errors.Is(err, speech.ErrDictReplacementTooLong):
			return store.DictEntry{}, fmt.Errorf(m.DictErrReplacementLongFmt, speech.MaxDictReplacementRunes)
		default:
			b.logger.Debug("rejected invalid dict entry", slog.String("guild_id", guildID), slog.String("user_id", userID), slog.Any("err", err))
			return store.DictEntry{}, errors.New(m.ErrGenericSave)
		}
	}

	if err := b.requireStore(); err != nil {
		b.logger.Error("failed to upsert dict entry", slog.String("guild_id", guildID), slog.Any("err", err))
		return store.DictEntry{}, errors.New(m.ErrGenericSave)
	}
	existing, err := b.store.ListDictEntries(ctx, guildID)
	if err != nil {
		b.logger.Error("failed to list dict entries for add", slog.String("guild_id", guildID), slog.Any("err", err))
		return store.DictEntry{}, errors.New(m.ErrGenericLoad)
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
		return store.DictEntry{}, fmt.Errorf(m.DictErrLimitFmt, speech.MaxDictEntriesPerGuild)
	}
	draft.Pattern = trimmedPattern

	saved, err := b.store.UpsertDictEntry(ctx, draft)
	if err != nil {
		b.logger.Error("failed to upsert dict entry", slog.String("guild_id", guildID), slog.Any("err", err))
		return store.DictEntry{}, errors.New(m.ErrGenericSave)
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
