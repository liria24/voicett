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
	ttsui "github.com/liria24/voicett/internal/ui"
)

func (b *Bot) checkDictComponentPerm(ctx context.Context, loc i18n.Locale, e *events.ComponentInteractionCreate, action string) (bool, bool) {
	m := i18n.Catalog(loc)
	canManage := hasManageGuild(e.Member())
	if canManage {
		return true, true
	}
	guildStr := e.GuildID().String()
	cfg, err := b.loadGuildSettings(ctx, guildStr)
	if err != nil {
		b.logger.Error("failed to load guild settings for "+action, slog.String("guild_id", guildStr), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericLoad)
		return false, false
	}
	if !cfg.AllowMemberDict {
		b.recordPermDenied(e.GuildID(), e.User().ID, action)
		b.replyComponentEphemeral(e, m.ErrDictPerm)
		return false, false
	}
	return false, true
}

func (b *Bot) handleDictAddOpen(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	customID, _ := componentCustomID(e)
	page, _ := strconv.Atoi(strings.TrimPrefix(customID, ttsui.CustomIDDictAddPrefix))
	canManage, ok := b.checkDictComponentPerm(ctx, loc, e, "dict_add_open")
	if !ok {
		return
	}
	_ = e.Modal(ttsui.BuildDictAddModal(loc, page, canManage))
}

func (b *Bot) handleDictRemoveOpen(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	customID, _ := componentCustomID(e)
	page, _ := strconv.Atoi(strings.TrimPrefix(customID, ttsui.CustomIDDictRemovePrefix))
	if _, ok := b.checkDictComponentPerm(ctx, loc, e, "dict_remove_open"); !ok {
		return
	}
	_ = e.Modal(ttsui.BuildDictRemoveModal(loc, page))
}

func (b *Bot) handleDictPage(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	customID, _ := componentCustomID(e)
	page, err := strconv.Atoi(strings.TrimPrefix(customID, ttsui.CustomIDDictPagePrefix))
	if err != nil {
		page = 0
	}
	b.updateDictListPage(ctx, loc, e, e.GuildID().String(), page, hasManageGuild(e.Member()), "")
}

func (b *Bot) handleDictRefresh(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	customID, _ := componentCustomID(e)
	page, err := strconv.Atoi(strings.TrimPrefix(customID, ttsui.CustomIDDictRefreshPrefix))
	if err != nil {
		page = 0
	}
	b.updateDictListPage(ctx, loc, e, e.GuildID().String(), page, hasManageGuild(e.Member()), i18n.Catalog(loc).DictNoticeRefreshed)
}

func (b *Bot) updateDictListPage(ctx context.Context, loc i18n.Locale, e *events.ComponentInteractionCreate, guildStr string, page int, canManage bool, notice string) {
	m := i18n.Catalog(loc)
	guildCfg, err := b.loadGuildSettings(ctx, guildStr)
	if err != nil {
		b.logger.Error("failed to load guild settings for dict page", slog.String("guild_id", guildStr), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericLoad)
		return
	}
	entries, err := b.listDictEntries(ctx, guildStr)
	if err != nil {
		b.logger.Error("failed to list dict entries", slog.String("guild_id", guildStr), slog.Any("err", err))
		b.replyComponentEphemeral(e, m.ErrGenericList)
		return
	}
	_ = e.UpdateMessage(discord.NewMessageUpdateV2(ttsui.BuildDictListComponents(loc, toDictEntryViews(entries), page, canManage, guildCfg.AllowMemberDict, notice)...))
}

func (b *Bot) handleDictAddModalSubmit(e *events.ModalSubmitInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	m := i18n.Catalog(loc)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	guildStr := e.GuildID().String()
	userStr := e.User().ID.String()
	canManage := hasManageGuild(e.Member())

	guildCfg, err := b.loadGuildSettings(ctx, guildStr)
	if err != nil {
		b.logger.Error("failed to load guild settings on dict add modal", slog.String("guild_id", guildStr), slog.Any("err", err))
		b.replyModalEphemeral(e, m.ErrGenericLoad)
		return
	}
	if !canManage && !guildCfg.AllowMemberDict {
		b.recordPermDenied(e.GuildID(), e.User().ID, "dict_add_modal")
		b.replyModalEphemeral(e, m.ErrDictPerm)
		return
	}
	page, _ := strconv.Atoi(strings.TrimPrefix(e.Data.CustomID, ttsui.CustomIDModalDictAddPrefix))
	pattern := strings.TrimSpace(e.Data.Text("pattern"))
	replacement := e.Data.Text("replacement")
	isRegex := false
	priority := -1
	if canManage {
		isRegex, _ = e.Data.OptBool("is_regex")
		priority = 100
		if pRaw := strings.TrimSpace(e.Data.Text("priority")); pRaw != "" {
			p, err := strconv.Atoi(pRaw)
			if err != nil || p < 0 || p > 1000 {
				b.replyModalEphemeral(e, m.DictErrPriorityRange)
				return
			}
			priority = p
		}
	}

	saved, err := b.saveDictEntryLocale(ctx, loc, guildStr, userStr, pattern, replacement, isRegex, priority)
	if err != nil {
		b.replyModalEphemeral(e, err.Error())
		return
	}
	kind := m.DictKindWord
	if saved.IsRegex {
		kind = m.DictKindRegex
	}
	notice := fmt.Sprintf(m.DictNoticeAddedModalFmt, saved.EntryID, kind, saved.Pattern, saved.Replacement)
	entries, err := b.listDictEntries(ctx, guildStr)
	if err != nil {
		b.replyModalEphemeral(e, notice)
		return
	}
	b.respondModalCardUpdate(e, ttsui.BuildDictListComponents(loc, toDictEntryViews(entries), page, canManage, guildCfg.AllowMemberDict, notice))
}

func (b *Bot) handleDictRemoveModalSubmit(e *events.ModalSubmitInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	m := i18n.Catalog(loc)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	guildStr := e.GuildID().String()
	canManage := hasManageGuild(e.Member())

	guildCfg, err := b.loadGuildSettings(ctx, guildStr)
	if err != nil {
		b.logger.Error("failed to load guild settings on dict remove modal", slog.String("guild_id", guildStr), slog.Any("err", err))
		b.replyModalEphemeral(e, m.ErrGenericLoad)
		return
	}
	if !canManage && !guildCfg.AllowMemberDict {
		b.recordPermDenied(e.GuildID(), e.User().ID, "dict_remove_modal")
		b.replyModalEphemeral(e, m.ErrDictPerm)
		return
	}
	page, _ := strconv.Atoi(strings.TrimPrefix(e.Data.CustomID, ttsui.CustomIDModalDictRemovePrefix))
	rawTarget := strings.TrimSpace(e.Data.Text("target"))
	entries, err := b.listDictEntries(ctx, guildStr)
	if err != nil {
		b.logger.Error("failed to list dict entries on remove modal", slog.String("guild_id", guildStr), slog.Any("err", err))
		b.replyModalEphemeral(e, m.ErrGenericList)
		return
	}
	target, errMsg := b.resolveDictRemovalTargetLocale(loc, entries, rawTarget, canManage)
	if errMsg != "" {
		if errMsg == m.ErrDictRegexPerm {
			b.recordPermDenied(e.GuildID(), e.User().ID, "dict_remove_regex")
		}
		b.replyModalEphemeral(e, errMsg)
		return
	}
	if target == nil {
		b.replyModalEphemeral(e, fmt.Sprintf(m.DictErrNotFoundFmt, rawTarget))
		return
	}
	found, err := b.removeDictEntry(ctx, guildStr, e.User().ID.String(), target.EntryID)
	if err != nil {
		b.logger.Error("failed to remove dict entry from modal", slog.String("guild_id", guildStr), slog.Int64("entry_id", target.EntryID), slog.Any("err", err))
		b.replyModalEphemeral(e, m.ErrGenericDelete)
		return
	}
	if !found {
		b.replyModalEphemeral(e, fmt.Sprintf(m.DictErrNotFoundFmt, rawTarget))
		return
	}
	notice := fmt.Sprintf(m.DictNoticeRemovedFmt, target.EntryID, target.Pattern, target.Replacement)
	updatedEntries, err := b.listDictEntries(ctx, guildStr)
	if err != nil {
		b.replyModalEphemeral(e, notice)
		return
	}
	b.respondModalCardUpdate(e, ttsui.BuildDictListComponents(loc, toDictEntryViews(updatedEntries), page, canManage, guildCfg.AllowMemberDict, notice))
}
