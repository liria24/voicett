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

type officialChannelIssue uint8

const (
	officialChannelOK officialChannelIssue = iota
	officialChannelNoStore
	officialChannelStoreError
	officialChannelNotConfigured
	officialChannelDisconnected
	officialChannelInvalidID
)

type officialChannelTarget struct {
	settings  store.OfficialServerSettings
	rest      rest.Rest
	channelID snowflake.ID
	rawID     string
}

func (b *Bot) resolveOfficialChannel(
	ctx context.Context,
	pickChannel func(store.OfficialServerSettings) string,
) (officialChannelTarget, officialChannelIssue, error) {
	if b.store == nil {
		return officialChannelTarget{}, officialChannelNoStore, nil
	}
	st, err := b.store.GetOfficialServerSettings(ctx)
	if err != nil {
		return officialChannelTarget{}, officialChannelStoreError, err
	}
	rawID := pickChannel(st)
	if !st.Configured() || rawID == "" {
		return officialChannelTarget{}, officialChannelNotConfigured, nil
	}
	client := b.discordClient()
	if client == nil || client.Rest == nil {
		return officialChannelTarget{}, officialChannelDisconnected, nil
	}
	chID, err := snowflake.Parse(rawID)
	if err != nil || chID == 0 {
		return officialChannelTarget{}, officialChannelInvalidID, nil
	}
	return officialChannelTarget{
		settings:  st,
		rest:      client.Rest,
		channelID: chID,
		rawID:     rawID,
	}, officialChannelOK, nil
}

func (b *Bot) officialChannelWarning(issue officialChannelIssue, err error, logMsg, invalidMsg string) string {
	switch issue {
	case officialChannelStoreError:
		b.logger.Warn(logMsg, slog.Any("err", err))
		return "failed to read official server settings"
	case officialChannelDisconnected:
		return "discord client is not connected"
	case officialChannelInvalidID:
		return invalidMsg
	default:
		return ""
	}
}

func (b *Bot) adminChangelogEditURL(id int64) string {
	return b.publicURLWithPath(fmt.Sprintf("/admin/changelog/%d", id))
}

func (b *Bot) adminChangelogIndexURL() string {
	return b.publicURLWithPath("/admin/changelog")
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
	target, issue, err := b.resolveOfficialChannel(ctx, func(st store.OfficialServerSettings) string { return st.ReviewChannelID })
	if issue != officialChannelOK {
		return ent, b.officialChannelWarning(issue, err, "failed to load official server settings for review post", "invalid review channel ID")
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
	if ent.ReviewChannelID == target.rawID && ent.ReviewMessageID != "" {
		if msgID, pErr := snowflake.Parse(ent.ReviewMessageID); pErr == nil && msgID != 0 {
			if _, uErr := target.rest.UpdateMessage(
				target.channelID,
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

	msg, err := target.rest.CreateMessage(
		target.channelID,
		discord.NewMessageCreateV2(card...).WithAllowedMentions(&discord.AllowedMentions{}),
		rest.WithCtx(callCtx),
	)
	if err != nil {
		b.logger.Warn("failed to post changelog review card", slog.String("version", ent.Version), slog.String("channel_id", target.rawID), slog.Any("err", err))
		return ent, "failed to post review notification to Discord"
	}

	chStr := target.rawID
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
	target, issue, err := b.resolveOfficialChannel(ctx, func(st store.OfficialServerSettings) string { return st.AnnounceChannelID })
	if issue != officialChannelOK {
		return ent, false, b.officialChannelWarning(issue, err, "failed to load official server settings for announcement", "invalid announcement channel ID")
	}

	card := ttsui.BuildChangelogAnnouncementCard(ent, b.publicChangelogURL())
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	// Edit in-place during explicit resync when a message already exists in the configured channel.
	if allowEditExisting && ent.AnnounceChannelID == target.rawID && ent.AnnounceMessageID != "" {
		if msgID, pErr := snowflake.Parse(ent.AnnounceMessageID); pErr == nil && msgID != 0 {
			if _, uErr := target.rest.UpdateMessage(
				target.channelID,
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

	msg, err := target.rest.CreateMessage(
		target.channelID,
		discord.NewMessageCreateV2(card...).WithAllowedMentions(&discord.AllowedMentions{}),
		rest.WithCtx(callCtx),
	)
	if err != nil {
		b.logger.Warn("failed to post changelog announcement", slog.String("version", ent.Version), slog.String("channel_id", target.rawID), slog.Any("err", err))
		return ent, false, "failed to post announcement to Discord"
	}

	crossposted := false
	warn := ""
	if target.settings.AutoCrosspost {
		if ch, chErr := target.rest.GetChannel(target.channelID, rest.WithCtx(callCtx)); chErr == nil && ch.Type() == discord.ChannelTypeGuildNews {
			if _, cpErr := target.rest.CrosspostMessage(target.channelID, msg.ID, rest.WithCtx(callCtx)); cpErr != nil {
				b.logger.Warn("auto-crosspost failed for changelog announcement",
					slog.String("version", ent.Version),
					slog.String("channel_id", target.rawID),
					slog.String("message_id", msg.ID.String()),
					slog.Any("err", cpErr),
				)
				warn = "posted announcement, but auto-crosspost failed"
			} else {
				crossposted = true
			}
		}
	}

	chStr := target.rawID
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
	target, issue, err := b.resolveOfficialChannel(ctx, func(st store.OfficialServerSettings) string { return st.ReviewChannelID })
	switch issue {
	case officialChannelNoStore:
		return "", ErrChangelogBadRequest
	case officialChannelStoreError:
		return "", err
	case officialChannelOK:
	default:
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
	msg, err := target.rest.CreateMessage(
		target.channelID,
		discord.NewMessageCreateV2(card...).WithAllowedMentions(&discord.AllowedMentions{}),
		rest.WithCtx(callCtx),
	)
	if err != nil {
		b.logger.Warn("failed to post changelog draft failure alert", slog.String("channel_id", target.rawID), slog.Any("err", err))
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

func (b *Bot) formatChangelogPublishSummary(
	loc i18n.Locale,
	publishedEnt store.ChangelogEntry,
	crossposted bool,
	annWarn string,
	webRes webPostPublishResult,
) string {
	m := i18n.Catalog(loc)
	title := publishedEnt.TitleJA
	if loc == i18n.LocaleEN && strings.TrimSpace(publishedEnt.TitleEN) != "" {
		title = publishedEnt.TitleEN
	}
	var summary strings.Builder
	fmt.Fprintf(&summary, m.ChangelogReviewSummaryHeaderFmt, publishedEnt.Version, title)
	if publishedEnt.AnnounceMessageID != "" {
		if crossposted {
			summary.WriteString(m.ChangelogReviewSummaryCrossposted)
		} else {
			summary.WriteString(m.ChangelogReviewSummaryAnnounced)
		}
	}
	if annWarn != "" {
		fmt.Fprintf(&summary, m.ChangelogReviewSummaryAnnWarnFmt, annWarn)
	}
	if webRes.OK {
		summary.WriteString(m.ChangelogReviewSummaryWebOK)
		if webRes.GitHubReleaseURL != "" {
			fmt.Fprintf(&summary, m.ChangelogReviewSummaryReleaseFmt, webRes.GitHubReleaseURL)
		}
	}
	if webRes.Warning != "" {
		fmt.Fprintf(&summary, m.ChangelogReviewSummaryWebWarnFmt, webRes.Warning)
	}
	if anchor := b.publicChangelogAnchorURL(publishedEnt.Version); anchor != "" {
		fmt.Fprintf(&summary, m.ChangelogReviewSummaryPageFmt, anchor)
	}
	return summary.String()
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
		b.editComponentEphemeralCard(e, m.ChangelogReviewSkipTitle, m.ChangelogReviewNotDraft, ttsui.MutedAccentColor)
		return
	}

	pubStatus := store.ChangelogStatusPublished
	updated, prevStatus, err := b.store.UpdateChangelog(ctx, ent.ID, store.ChangelogPatchInput{
		Status:        &pubStatus,
		RequireStatus: store.ChangelogStatusDraft,
	}, b.nowFn().UTC())
	if errors.Is(err, store.ErrChangelogAlreadyPublished) || (err == nil && prevStatus == store.ChangelogStatusPublished) {
		b.editComponentEphemeralCard(e, m.ChangelogReviewSkipTitle, m.ChangelogReviewNotDraft, ttsui.MutedAccentColor)
		return
	}
	if err != nil || updated == nil {
		b.logger.Error("failed to publish changelog from discord review", slog.String("version", ent.Version), slog.Any("err", err))
		b.editComponentEphemeralCard(e, m.ChangelogReviewFailTitle, m.ChangelogReviewFailBody, ttsui.DangerAccentColor)
		return
	}
	b.invalidateChangelogCache()

	publishedEnt, crossposted, annWarn := b.postOrUpdateChangelogAnnouncement(ctx, *updated, false)
	publishedEnt, _ = b.postOrUpdateChangelogReview(ctx, publishedEnt, e.User().Tag())
	webRes := b.notifyWebPostPublish(ctx, publishedEnt.ID, publishedEnt.Version, "discord:"+e.User().ID.String())

	accent := ttsui.AccentColor
	if annWarn != "" || webRes.Warning != "" {
		accent = ttsui.WarningAccentColor
	}
	b.editComponentEphemeralCard(e, m.ChangelogReviewPublishedTitle, b.formatChangelogPublishSummary(loc, publishedEnt, crossposted, annWarn, webRes), accent)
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

func (b *Bot) editComponentEphemeralCard(e *events.ComponentInteractionCreate, title, body string, accent int) {
	client := e.Client()
	if client == nil || client.Rest == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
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
