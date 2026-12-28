package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/guildguard"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/store"
	ttsui "github.com/liria24/voicett/internal/ui"
)

func (b *Bot) adminChangelogEditURL(id int64) string {
	base := b.publicChangelogURL()
	if base == "" {
		return ""
	}
	root := strings.TrimSuffix(base, "/changelog")
	return fmt.Sprintf("%s/admin/changelog/%d", root, id)
}

func (b *Bot) adminChangelogIndexURL() string {
	base := b.publicChangelogURL()
	if base == "" {
		return ""
	}
	return strings.TrimSuffix(base, "/changelog") + "/admin/changelog"
}

func (b *Bot) publicChangelogAnchorURL(version string) string {
	base := b.publicChangelogURL()
	if base == "" || strings.TrimSpace(version) == "" {
		return base
	}
	return base + "#" + strings.TrimSpace(version)
}

// postOrUpdateChangelogReview posts or updates the admin review card in the official server's review channel.
// Best-effort: returns an updated entry and an optional warning string without failing DB writes.
func (b *Bot) postOrUpdateChangelogReview(ctx context.Context, ent store.ChangelogEntry, publishedByLabel string) (store.ChangelogEntry, string) {
	if b.store == nil {
		return ent, ""
	}
	st, err := b.store.GetOfficialServerSettings(ctx)
	if err != nil {
		b.logger.Warn("failed to load official server settings for review post", slog.Any("err", err))
		return ent, "failed to read official server settings"
	}
	if !st.Configured() || st.ReviewChannelID == "" {
		return ent, ""
	}
	client := b.discordClient()
	if client == nil || client.Rest == nil {
		return ent, "discord client is not connected"
	}
	chID, err := snowflake.Parse(st.ReviewChannelID)
	if err != nil || chID == 0 {
		return ent, "invalid review channel ID"
	}

	card := ttsui.BuildChangelogReviewCard(ttsui.ChangelogReviewCardInput{
		Entry:            ent,
		AdminEditURL:     b.adminChangelogEditURL(ent.ID),
		PublicWebURL:     b.publicChangelogAnchorURL(ent.Version),
		PublishedByLabel: publishedByLabel,
	})

	callCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	// Update existing review card in-place when posting to the same review channel.
	if ent.ReviewChannelID == st.ReviewChannelID && ent.ReviewMessageID != "" {
		if msgID, pErr := snowflake.Parse(ent.ReviewMessageID); pErr == nil && msgID != 0 {
			if _, uErr := client.Rest.UpdateMessage(
				chID,
				msgID,
				discord.NewMessageUpdateV2(card...).WithAllowedMentions(&discord.AllowedMentions{}),
				rest.WithCtx(callCtx),
			); uErr == nil {
				return ent, ""
			} else {
				b.logger.Warn("failed to edit existing changelog review message; posting new card",
					slog.String("version", ent.Version),
					slog.Any("err", uErr),
				)
			}
		}
	}

	msg, err := client.Rest.CreateMessage(
		chID,
		discord.NewMessageCreateV2(card...).WithAllowedMentions(&discord.AllowedMentions{}),
		rest.WithCtx(callCtx),
	)
	if err != nil {
		b.logger.Warn("failed to post changelog review card", slog.String("version", ent.Version), slog.String("channel_id", st.ReviewChannelID), slog.Any("err", err))
		return ent, "failed to post review notification to Discord"
	}

	chStr := st.ReviewChannelID
	msgStr := msg.ID.String()
	if patched, pErr := b.store.PatchChangelogSyncMeta(ctx, ent.ID, store.ChangelogSyncMetaPatch{
		ReviewChannelID: &chStr,
		ReviewMessageID: &msgStr,
	}); pErr == nil && patched != nil {
		return *patched, ""
	}
	ent.ReviewChannelID = chStr
	ent.ReviewMessageID = msgStr
	return ent, ""
}

// postOrUpdateChangelogAnnouncement posts a new announcement (with optional auto-Crosspost)
// or edits an existing announcement message when allowEditExisting is true (explicit Resync).
func (b *Bot) postOrUpdateChangelogAnnouncement(ctx context.Context, ent store.ChangelogEntry, allowEditExisting bool) (store.ChangelogEntry, bool, string) {
	if b.store == nil {
		return ent, false, ""
	}
	st, err := b.store.GetOfficialServerSettings(ctx)
	if err != nil {
		b.logger.Warn("failed to load official server settings for announcement", slog.Any("err", err))
		return ent, false, "failed to read official server settings"
	}
	if !st.Configured() || st.AnnounceChannelID == "" {
		return ent, false, ""
	}
	client := b.discordClient()
	if client == nil || client.Rest == nil {
		return ent, false, "discord client is not connected"
	}
	chID, err := snowflake.Parse(st.AnnounceChannelID)
	if err != nil || chID == 0 {
		return ent, false, "invalid announcement channel ID"
	}

	card := ttsui.BuildChangelogAnnouncementCard(ent, b.publicChangelogURL())
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	// Edit in-place during explicit resync when a message already exists in the configured channel.
	if allowEditExisting && ent.AnnounceChannelID == st.AnnounceChannelID && ent.AnnounceMessageID != "" {
		if msgID, pErr := snowflake.Parse(ent.AnnounceMessageID); pErr == nil && msgID != 0 {
			if _, uErr := client.Rest.UpdateMessage(
				chID,
				msgID,
				discord.NewMessageUpdateV2(card...).WithAllowedMentions(&discord.AllowedMentions{}),
				rest.WithCtx(callCtx),
			); uErr == nil {
				now := b.nowFn().UTC()
				if patched, pErr := b.store.PatchChangelogSyncMeta(ctx, ent.ID, store.ChangelogSyncMetaPatch{
					ExternalSyncedAt: &now,
				}); pErr == nil && patched != nil {
					return *patched, false, ""
				}
				return ent, false, ""
			} else {
				b.logger.Warn("failed to update existing announcement message",
					slog.String("version", ent.Version),
					slog.String("message_id", ent.AnnounceMessageID),
					slog.Any("err", uErr),
				)
				return ent, false, "failed to update existing Discord announcement message"
			}
		}
	}

	// Do not duplicate announcements on normal publish if already posted.
	if !allowEditExisting && ent.AnnounceMessageID != "" {
		return ent, false, ""
	}

	msg, err := client.Rest.CreateMessage(
		chID,
		discord.NewMessageCreateV2(card...).WithAllowedMentions(&discord.AllowedMentions{}),
		rest.WithCtx(callCtx),
	)
	if err != nil {
		b.logger.Warn("failed to post changelog announcement", slog.String("version", ent.Version), slog.String("channel_id", st.AnnounceChannelID), slog.Any("err", err))
		return ent, false, "failed to post announcement to Discord"
	}

	crossposted := false
	warn := ""
	if st.AutoCrosspost {
		if ch, chErr := client.Rest.GetChannel(chID, rest.WithCtx(callCtx)); chErr == nil && ch.Type() == discord.ChannelTypeGuildNews {
			if _, cpErr := client.Rest.CrosspostMessage(chID, msg.ID, rest.WithCtx(callCtx)); cpErr != nil {
				b.logger.Warn("auto-crosspost failed for changelog announcement",
					slog.String("version", ent.Version),
					slog.String("channel_id", st.AnnounceChannelID),
					slog.String("message_id", msg.ID.String()),
					slog.Any("err", cpErr),
				)
				warn = "posted announcement, but auto-crosspost failed"
			} else {
				crossposted = true
			}
		}
	}

	chStr := st.AnnounceChannelID
	msgStr := msg.ID.String()
	now := b.nowFn().UTC()
	if patched, pErr := b.store.PatchChangelogSyncMeta(ctx, ent.ID, store.ChangelogSyncMetaPatch{
		AnnounceChannelID: &chStr,
		AnnounceMessageID: &msgStr,
		ExternalSyncedAt:  &now,
	}); pErr == nil && patched != nil {
		return *patched, crossposted, warn
	}
	ent.AnnounceChannelID = chStr
	ent.AnnounceMessageID = msgStr
	return ent, crossposted, warn
}

func (b *Bot) postChangelogDraftFailure(ctx context.Context, req AdminChangelogDraftFailureRequest) (string, error) {
	if b.store == nil {
		return "", ErrChangelogBadRequest
	}
	st, err := b.store.GetOfficialServerSettings(ctx)
	if err != nil {
		return "", err
	}
	if !st.Configured() || st.ReviewChannelID == "" {
		return "", nil
	}
	client := b.discordClient()
	if client == nil || client.Rest == nil {
		return "", nil
	}
	chID, err := snowflake.Parse(st.ReviewChannelID)
	if err != nil || chID == 0 {
		return "", nil
	}
	card := ttsui.BuildChangelogDraftFailureCard(ttsui.ChangelogDraftFailureInput{
		Version:        req.Version,
		Reason:         req.Reason,
		WorkflowRunURL: req.WorkflowRunURL,
		AdminWebURL:    b.adminChangelogIndexURL(),
		OccurredAt:     b.nowFn().UTC(),
	})
	callCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	msg, err := client.Rest.CreateMessage(
		chID,
		discord.NewMessageCreateV2(card...).WithAllowedMentions(&discord.AllowedMentions{}),
		rest.WithCtx(callCtx),
	)
	if err != nil {
		b.logger.Warn("failed to post changelog draft failure alert", slog.String("channel_id", st.ReviewChannelID), slog.Any("err", err))
		return "", err
	}
	return msg.ID.String(), nil
}

// handleChangelogTranslate handles the 🌐 Translate button on public #announcements cards.
func (b *Bot) handleChangelogTranslate(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	if err := guildguard.RequireGuild(e.GuildID()); err != nil {
		b.replyComponentEphemeral(e, i18n.Catalog(loc).ErrGuildOnly)
		return
	}
	customID, _ := componentCustomID(e)
	rawVer := strings.TrimPrefix(customID, ttsui.CustomIDChangelogTranslatePrefix)
	normVer, ok := store.NormalizeChangelogVersion(rawVer)
	if !ok {
		b.replyComponentEphemeral(e, i18n.Catalog(loc).ChangelogTranslateNotFound)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	entries, _, err := b.listPublishedChangelogCached(ctx)
	if err != nil {
		b.logger.Error("failed to load changelog for translate button", slog.String("version", normVer), slog.Any("err", err))
		b.replyComponentEphemeral(e, i18n.Catalog(loc).ErrGenericLoad)
		return
	}
	for _, ent := range entries {
		if ent.Version == normVer || ent.Slug == normVer {
			card := ttsui.BuildChangelogTranslateCard(ent, b.publicChangelogURL())
			_ = e.CreateMessage(discord.NewMessageCreateV2(card...).WithEphemeral(true).WithAllowedMentions(&discord.AllowedMentions{}))
			return
		}
	}
	b.replyComponentEphemeral(e, i18n.Catalog(loc).ChangelogTranslateNotFound)
}

func (b *Bot) authorizeOfficialReviewInteraction(ctx context.Context, e *events.ComponentInteractionCreate) (store.OfficialServerSettings, bool) {
	if err := guildguard.RequireGuild(e.GuildID()); err != nil {
		return store.OfficialServerSettings{}, false
	}
	if b.authz == nil || !b.authz.IsOwner(e.User().ID) {
		b.recordPermDenied(e.GuildID(), e.User().ID, "changelog_review_publish")
		return store.OfficialServerSettings{}, false
	}
	if b.store == nil {
		return store.OfficialServerSettings{}, false
	}
	st, err := b.store.GetOfficialServerSettings(ctx)
	if err != nil || !st.Configured() || st.ReviewChannelID == "" {
		return store.OfficialServerSettings{}, false
	}
	if e.GuildID().String() != st.GuildID || e.Channel().ID().String() != st.ReviewChannelID {
		b.recordPermDenied(e.GuildID(), e.User().ID, "changelog_review_channel_mismatch")
		return store.OfficialServerSettings{}, false
	}
	return st, true
}

// handleChangelogReviewPublish opens an Ephemeral 2-step confirmation before publishing a draft from Discord.
func (b *Bot) handleChangelogReviewPublish(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	m := i18n.Catalog(loc)
	if err := guildguard.RequireGuild(e.GuildID()); err != nil {
		b.replyComponentEphemeral(e, m.ErrGuildOnly)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st, ok := b.authorizeOfficialReviewInteraction(ctx, e)
	if !ok {
		b.replyComponentEphemeral(e, m.ChangelogReviewDenied)
		return
	}
	customID, _ := componentCustomID(e)
	version := strings.TrimPrefix(customID, ttsui.CustomIDChangelogReviewPublishPrefix)
	ent, err := b.store.GetChangelogBySlug(ctx, version)
	if err != nil || ent == nil || ent.Status != store.ChangelogStatusDraft {
		b.replyComponentEphemeral(e, m.ChangelogReviewNotDraft)
		return
	}
	card := ttsui.BuildChangelogReviewConfirmCard(*ent, st.AnnounceChannelID, st.AutoCrosspost)
	_ = e.CreateMessage(discord.NewMessageCreateV2(card...).WithEphemeral(true).WithAllowedMentions(&discord.AllowedMentions{}))
}

// handleChangelogConfirmPublish executes the confirmed release publication from the official review channel.
func (b *Bot) handleChangelogConfirmPublish(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	m := i18n.Catalog(loc)
	if err := guildguard.RequireGuild(e.GuildID()); err != nil {
		b.replyComponentEphemeral(e, m.ErrGuildOnly)
		return
	}
	authCtx, authCancel := context.WithTimeout(context.Background(), 5*time.Second)
	_, ok := b.authorizeOfficialReviewInteraction(authCtx, e)
	authCancel()
	if !ok {
		b.replyComponentEphemeral(e, m.ChangelogReviewDenied)
		return
	}
	if err := e.DeferUpdateMessage(); err != nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	customID, _ := componentCustomID(e)
	version := strings.TrimPrefix(customID, ttsui.CustomIDChangelogConfirmPublishPrefix)
	ent, err := b.store.GetChangelogBySlug(ctx, version)
	if err != nil || ent == nil || ent.Status != store.ChangelogStatusDraft {
		editCtx, editCancel := context.WithTimeout(context.Background(), 5*time.Second)
		b.editComponentEphemeralCard(editCtx, e, "ℹ️ 公開スキップ", m.ChangelogReviewNotDraft, ttsui.MutedAccentColor)
		editCancel()
		return
	}

	pubStatus := store.ChangelogStatusPublished
	updated, prevStatus, err := b.store.UpdateChangelog(ctx, ent.ID, store.ChangelogPatchInput{
		Status:        &pubStatus,
		RequireStatus: store.ChangelogStatusDraft,
	}, b.nowFn().UTC())
	if errors.Is(err, store.ErrChangelogAlreadyPublished) || (err == nil && prevStatus == store.ChangelogStatusPublished) {
		editCtx, editCancel := context.WithTimeout(context.Background(), 5*time.Second)
		b.editComponentEphemeralCard(editCtx, e, "ℹ️ 公開スキップ", m.ChangelogReviewNotDraft, ttsui.MutedAccentColor)
		editCancel()
		return
	}
	if err != nil || updated == nil {
		b.logger.Error("failed to publish changelog from discord review", slog.String("version", ent.Version), slog.Any("err", err))
		editCtx, editCancel := context.WithTimeout(context.Background(), 5*time.Second)
		b.editComponentEphemeralCard(editCtx, e, "❌ 公開に失敗しました", "データベースの更新に失敗しました。管理画面から再度お試しください。", ttsui.DangerAccentColor)
		editCancel()
		return
	}
	b.invalidateChangelogCache()

	publishedEnt, crossposted, annWarn := b.postOrUpdateChangelogAnnouncement(ctx, *updated, false)
	publishedEnt, _ = b.postOrUpdateChangelogReview(ctx, publishedEnt, e.User().Tag())
	webRes := b.notifyWebPostPublish(ctx, publishedEnt.ID, publishedEnt.Version, "discord:"+e.User().ID.String())

	var summary strings.Builder
	fmt.Fprintf(&summary, "`%s` **%s** を公開しました。\n", publishedEnt.Version, publishedEnt.TitleJA)
	if publishedEnt.AnnounceMessageID != "" {
		if crossposted {
			summary.WriteString("• 公式お知らせチャンネルへ投稿＆Crosspost 完了\n")
		} else {
			summary.WriteString("• 公式お知らせチャンネルへ投稿完了\n")
		}
	}
	if annWarn != "" {
		fmt.Fprintf(&summary, "• ⚠️ Discord お知らせ: %s\n", annWarn)
	}
	if webRes.OK {
		summary.WriteString("• Web キャッシュ更新＆GitHub Release 同期完了\n")
		if webRes.GitHubReleaseURL != "" {
			fmt.Fprintf(&summary, "• GitHub Release: <%s>\n", webRes.GitHubReleaseURL)
		}
	}
	if webRes.Warning != "" {
		fmt.Fprintf(&summary, "• ⚠️ Web / GitHub 同期: %s\n", webRes.Warning)
	}
	if anchor := b.publicChangelogAnchorURL(publishedEnt.Version); anchor != "" {
		fmt.Fprintf(&summary, "• Web 公開ページ: <%s>", anchor)
	}

	accent := ttsui.AccentColor
	if annWarn != "" || webRes.Warning != "" {
		accent = ttsui.WarningAccentColor
	}
	editCtx, editCancel := context.WithTimeout(context.Background(), 5*time.Second)
	b.editComponentEphemeralCard(editCtx, e, "✅ リリースを公開しました", summary.String(), accent)
	editCancel()
}

func (b *Bot) handleChangelogCancelPublish(e *events.ComponentInteractionCreate) {
	loc := i18n.ResolveUserLocale(e.Locale())
	m := i18n.Catalog(loc)
	if err := guildguard.RequireGuild(e.GuildID()); err != nil {
		b.replyComponentEphemeral(e, m.ErrGuildOnly)
		return
	}
	_ = e.UpdateMessage(discord.NewMessageUpdateV2(
		discord.NewContainer(
			discord.NewTextDisplay(m.ChangelogReviewCancelled),
		).WithAccentColor(ttsui.MutedAccentColor),
	).WithAllowedMentions(&discord.AllowedMentions{}))
}

func (b *Bot) editComponentEphemeralCard(ctx context.Context, e *events.ComponentInteractionCreate, title, body string, accent int) {
	client := e.Client()
	if client == nil || client.Rest == nil {
		return
	}
	card := []discord.LayoutComponent{
		discord.NewContainer(
			discord.NewTextDisplay("### "+title),
			discord.NewTextDisplay(body),
		).WithAccentColor(accent),
	}
	if _, err := client.Rest.UpdateInteractionResponse(
		e.ApplicationID(),
		e.Token(),
		discord.NewMessageUpdateV2(card...).WithAllowedMentions(&discord.AllowedMentions{}),
		rest.WithCtx(ctx),
	); err != nil {
		b.logger.Warn("failed to update deferred changelog interaction response", slog.Any("err", err))
	}
}
