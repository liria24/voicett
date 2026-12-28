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
	b.openDictModal(e, ttsui.CustomIDDictAddPrefix, "dict_add_open", true)
}

func (b *Bot) handleDictRemoveOpen(e *events.ComponentInteractionCreate) {
	b.openDictModal(e, ttsui.CustomIDDictRemovePrefix, "dict_remove_open", false)
}

func (b *Bot) openDictModal(e *events.ComponentInteractionCreate, prefix, action string, isAdd bool) {
	loc := i18n.ResolveUserLocale(e.Locale())
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	customID, _ := componentCustomID(e)
	page, _ := strconv.Atoi(strings.TrimPrefix(customID, prefix))
	canManage, ok := b.checkDictComponentPerm(ctx, loc, e, action)
	if !ok {
		return
	}
	if isAdd {
		_ = e.Modal(ttsui.BuildDictAddModal(loc, page, canManage))
		return
	}
	_ = e.Modal(ttsui.BuildDictRemoveModal(loc, page))
}

func (b *Bot) handleDictPage(e *events.ComponentInteractionCreate) {
	b.handleDictListAction(e, ttsui.CustomIDDictPagePrefix, false)
}

func (b *Bot) handleDictRefresh(e *events.ComponentInteractionCreate) {
	b.handleDictListAction(e, ttsui.CustomIDDictRefreshPrefix, true)
}

func (b *Bot) handleDictListAction(e *events.ComponentInteractionCreate, prefix string, refreshed bool) {
	loc := i18n.ResolveUserLocale(e.Locale())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	customID, _ := componentCustomID(e)
	page, err := strconv.Atoi(strings.TrimPrefix(customID, prefix))
	if err != nil {
		page = 0
	}
	notice := ""
	if refreshed {
		notice = i18n.Catalog(loc).DictNoticeRefreshed
	}
	b.updateDictListPage(ctx, loc, e, e.GuildID().String(), page, hasManageGuild(e.Member()), notice)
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
	_ = e.UpdateMessage(discord.NewMessageUpdateV2(ttsui.BuildDictListComponents(loc, entries, page, canManage, guildCfg.AllowMemberDict, notice)...))
}

func (b *Bot) checkDictModalPerm(ctx context.Context, loc i18n.Locale, e *events.ModalSubmitInteractionCreate, action string) (canManage, allowMemberDict, ok bool) {
	m := i18n.Catalog(loc)
	guildStr := e.GuildID().String()
	canManage = hasManageGuild(e.Member())
	guildCfg, err := b.loadGuildSettings(ctx, guildStr)
	if err != nil {
		b.logger.Error("failed to load guild settings on "+action, slog.String("guild_id", guildStr), slog.Any("err", err))
		b.replyModalEphemeral(e, m.ErrGenericLoad)
		return false, false, false
	}
	if !canManage && !guildCfg.AllowMemberDict {
		b.recordPermDenied(e.GuildID(), e.User().ID, action)
		b.replyModalEphemeral(e, m.ErrDictPerm)
		return false, false, false
	}
	return canManage, guildCfg.AllowMemberDict, true
}

func (b *Bot) refreshDictModalCard(ctx context.Context, loc i18n.Locale, e *events.ModalSubmitInteractionCreate, guildStr string, page int, canManage, allowMemberDict bool, notice string) {
	entries, err := b.listDictEntries(ctx, guildStr)
	if err != nil {
		b.replyModalEphemeral(e, notice)
		return
	}
	b.respondModalCardUpdate(e, ttsui.BuildDictListComponents(loc, entries, page, canManage, allowMemberDict, notice))
}

func (b *Bot) handleDictAddModalSubmit(e *events.ModalSubmitInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	m := i18n.Catalog(loc)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	canManage, allowMemberDict, ok := b.checkDictModalPerm(ctx, loc, e, "dict_add_modal")
	if !ok {
		return
	}
	guildStr := e.GuildID().String()
	userStr := e.User().ID.String()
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

	saved, err := b.saveDictEntry(ctx, loc, guildStr, userStr, pattern, replacement, isRegex, priority)
	if err != nil {
		b.replyModalEphemeral(e, err.Error())
		return
	}
	kind := m.DictKindWord
	if saved.IsRegex {
		kind = m.DictKindRegex
	}
	notice := fmt.Sprintf(m.DictNoticeAddedModalFmt, saved.EntryID, kind, saved.Pattern, saved.Replacement)
	b.refreshDictModalCard(ctx, loc, e, guildStr, page, canManage, allowMemberDict, notice)
}

func (b *Bot) handleDictRemoveModalSubmit(e *events.ModalSubmitInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	canManage, allowMemberDict, ok := b.checkDictModalPerm(ctx, loc, e, "dict_remove_modal")
	if !ok {
		return
	}
	page, _ := strconv.Atoi(strings.TrimPrefix(e.Data.CustomID, ttsui.CustomIDModalDictRemovePrefix))
	notice, errMsg := b.executeDictRemove(ctx, loc, e.GuildID(), e.User().ID, strings.TrimSpace(e.Data.Text("target")), canManage)
	if errMsg != "" {
		b.replyModalEphemeral(e, errMsg)
		return
	}
	b.refreshDictModalCard(ctx, loc, e, e.GuildID().String(), page, canManage, allowMemberDict, notice)
}
