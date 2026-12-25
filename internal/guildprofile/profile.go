package guildprofile

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/omit"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/textutil"
)

const (
	MaxNickRunes                 = 32
	MaxBioRunes                  = 190
	maxProfileImageBytes         = 8 * 1024 * 1024
	maxCombinedProfileImageBytes = 8 * 1024 * 1024
	maxRedirectHops              = 3
)

type modalParseError struct {
	err error
}

func (e *modalParseError) Error() string { return e.err.Error() }
func (e *modalParseError) Unwrap() error { return e.err }

var defaultAllowedImageHosts = map[string]bool{
	"cdn.discordapp.com":   true,
	"media.discordapp.net": true,
}

// MemberUpdater abstracts the Discord REST call used to update the bot's per-guild profile.
type MemberUpdater interface {
	UpdateCurrentMember(guildID snowflake.ID, memberUpdate discord.CurrentMemberUpdate, opts ...rest.RequestOpt) (*discord.Member, error)
}

// UpdateInput holds optional fields for a per-guild profile update.
type UpdateInput struct {
	Nick   *string
	Bio    *string
	Avatar *discord.Icon
	Banner *discord.Icon
}

// CustomIDEdit returns the button custom ID that opens the profile edit modal.
func CustomIDEdit(prefix string) string { return prefix + ":profile:edit" }

// CustomIDAutoBio returns the button custom ID that writes the auto-generated bio.
func CustomIDAutoBio(prefix string) string { return prefix + ":profile:auto_bio" }

// CustomIDReset returns the overflow menu custom ID that resets guild overrides.
func CustomIDReset(prefix string) string { return prefix + ":profile:reset" }

// CustomIDModal returns the modal custom ID for submitting profile edits.
func CustomIDModal(prefix string) string { return prefix + ":modal:profile_edit" }

// BuildCommand returns the top-level /profile slash command definition with ja/en localizations.
func BuildCommand() discord.SlashCommandCreate {
	return discord.SlashCommandCreate{
		Name:        "profile",
		Description: "このサーバーでの Bot プロフィール（名前・アイコン・バナー・自己紹介）を設定",
		DescriptionLocalizations: map[discord.Locale]string{
			discord.LocaleJapanese:  "このサーバーでの Bot プロフィール（名前・アイコン・バナー・自己紹介）を設定",
			discord.LocaleEnglishUS: "Customize the bot's nickname, avatar, banner, and bio in this server",
			discord.LocaleEnglishGB: "Customize the bot's nickname, avatar, banner, and bio in this server",
		},
		DefaultMemberPermissions: omit.NewPtr(discord.PermissionManageGuild),
	}
}

// BuildCard renders the Japanese Components V2 management card for per-guild Bot profile customization.
func BuildCard(prefix, botDisplayName, avatarURL, autoBioPreview string, accentColor int, notice string) []discord.LayoutComponent {
	return BuildCardLocale(i18n.LocaleJA, prefix, botDisplayName, avatarURL, autoBioPreview, accentColor, notice)
}

// BuildCardLocale renders the localized Components V2 management card for per-guild Bot profile customization.
func BuildCardLocale(loc i18n.Locale, prefix, botDisplayName, avatarURL, autoBioPreview string, accentColor int, notice string) []discord.LayoutComponent {
	m := i18n.Catalog(loc)
	if accentColor <= 0 {
		accentColor = 0x5865F2
	}
	var desc strings.Builder
	if notice != "" {
		desc.WriteString(notice)
		desc.WriteString("\n\n")
	}
	fmt.Fprintf(&desc, m.ProfileCardDescFmt, botDisplayName)

	titleBlock := discord.NewTextDisplay(m.ProfileCardTitle)
	bodyBlock := discord.NewTextDisplay(desc.String())

	items := make([]discord.ContainerSubComponent, 0, 6)
	if avatarURL != "" {
		items = append(items, discord.NewSection(titleBlock, bodyBlock).WithAccessory(
			discord.NewThumbnail(avatarURL).WithSize(discord.ThumbnailSizeSmall),
		))
	} else {
		items = append(items, titleBlock, bodyBlock)
	}

	preview := cmp.Or(ClampBio(strings.TrimSpace(autoBioPreview)), m.ProfileCardPreviewDefault)
	items = append(items,
		discord.NewCollapsible(
			discord.NewCollapsibleItem(
				m.ProfileCardPreviewLabel,
				discord.NewTextDisplay(preview),
			),
		),
		discord.NewSmallSeparator(),
		discord.NewActionRow(
			discord.NewPrimaryButton(m.ProfileBtnEdit, CustomIDEdit(prefix)).WithEmoji(discord.NewComponentEmoji("✏️")),
			discord.NewSecondaryButton(m.ProfileBtnAutoBio, CustomIDAutoBio(prefix)).WithEmoji(discord.NewComponentEmoji("📝")),
			discord.NewOverflowMenu(
				discord.NewOverflowMenuGroup(
					discord.NewDangerMenuActionItem(m.ProfileMenuReset, CustomIDReset(prefix)).
						WithEmoji(discord.NewComponentEmoji("🔄")).
						WithDescription(m.ProfileMenuResetDesc),
				).WithLabel(m.ProfileMenuGroupReset),
			),
		),
	)

	return []discord.LayoutComponent{
		discord.NewContainer(items...).WithAccentColor(accentColor),
	}
}

// BuildEditModal builds the Japanese Modal V2 form for editing per-guild Bot profile fields.
func BuildEditModal(prefix string) discord.ModalCreate {
	return BuildEditModalLocale(i18n.LocaleJA, prefix)
}

// BuildEditModalLocale builds the localized Modal V2 form for editing per-guild Bot profile fields.
func BuildEditModalLocale(loc i18n.Locale, prefix string) discord.ModalCreate {
	m := i18n.Catalog(loc)
	return discord.NewModalCreate(
		CustomIDModal(prefix),
		m.ProfileModalTitle,
		discord.NewLabel(
			m.ProfileModalNickLabel,
			discord.NewShortTextInput("nick").WithRequired(false).WithMaxLength(MaxNickRunes).WithPlaceholder(m.ProfileModalNickPH),
		).WithDescription(m.ProfileModalNickDesc),
		discord.NewLabel(
			m.ProfileModalBioLabel,
			discord.NewParagraphTextInput("bio").WithRequired(false).WithMaxLength(MaxBioRunes).WithPlaceholder(m.ProfileModalBioPH),
		).WithDescription(m.ProfileModalBioDesc),
		discord.NewLabel(
			m.ProfileModalAvatarLabel,
			discord.NewFileUpload("avatar").WithRequired(false).WithMinValues(0).WithMaxValues(1).WithFileTypes(discord.FileTypeGroupImage),
		).WithDescription(m.ProfileModalImageDesc),
		discord.NewLabel(
			m.ProfileModalBannerLabel,
			discord.NewFileUpload("banner").WithRequired(false).WithMinValues(0).WithMaxValues(1).WithFileTypes(discord.FileTypeGroupImage),
		).WithDescription(m.ProfileModalImageDesc),
	)
}

// ClampBio trims s to at most MaxBioRunes runes.
func ClampBio(s string) string {
	return textutil.TruncateRunes(s, MaxBioRunes)
}

// FetchAttachmentIcon downloads a Discord CDN image attachment safely (SSRF-guarded, <= 8 MiB,
// magic-byte validated) and encodes it as a Discord Data URI Icon.
func FetchAttachmentIcon(ctx context.Context, httpClient *http.Client, att discord.Attachment) (*discord.Icon, error) {
	return fetchAttachmentIconWithHosts(ctx, i18n.LocaleJA, httpClient, att, defaultAllowedImageHosts, true)
}

func fetchAttachmentIconWithHosts(
	ctx context.Context,
	loc i18n.Locale,
	httpClient *http.Client,
	att discord.Attachment,
	allowedHosts map[string]bool,
	requireHTTPS bool,
) (*discord.Icon, error) {
	icon, _, err := fetchAttachmentIconBytesWithHosts(ctx, loc, httpClient, att, maxProfileImageBytes, allowedHosts, requireHTTPS)
	return icon, err
}

func fetchAttachmentIconBytesWithHosts(
	ctx context.Context,
	loc i18n.Locale,
	httpClient *http.Client,
	att discord.Attachment,
	maxBytes int,
	allowedHosts map[string]bool,
	requireHTTPS bool,
) (*discord.Icon, int, error) {
	m := i18n.Catalog(loc)
	if maxBytes <= 0 || maxBytes > maxProfileImageBytes {
		maxBytes = maxProfileImageBytes
	}
	if att.Size > maxBytes {
		return nil, 0, sizeLimitError(loc, maxBytes)
	}
	rawURL := strings.TrimSpace(att.URL)
	if rawURL == "" {
		return nil, 0, errors.New(m.ProfileErrAttachNoURL)
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, 0, errors.New(m.ProfileErrAttachBadURL)
	}
	if err := validateImageURL(loc, parsed, allowedHosts, requireHTTPS); err != nil {
		return nil, 0, err
	}

	baseClient := httpClient
	if baseClient == nil {
		baseClient = &http.Client{Timeout: 10 * time.Second}
	}
	client := *baseClient
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirectHops {
			return errors.New(m.ProfileErrTooManyRedir)
		}
		return validateImageURL(loc, req.URL, allowedHosts, requireHTTPS)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, 0, errors.New(m.ProfileErrImageReqCreate)
	}
	resp, err := client.Do(req)
	if err != nil {
		slog.Warn("guildprofile attachment fetch failed", slog.Any("err", err))
		return nil, 0, errors.New(m.ProfileErrImageDownload)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		slog.Warn("guildprofile attachment returned non-200", slog.Int("status", resp.StatusCode))
		return nil, 0, errors.New(m.ProfileErrImageFetch)
	}
	if resp.ContentLength > int64(maxBytes) {
		return nil, 0, sizeLimitError(loc, maxBytes)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxBytes)+1))
	if err != nil {
		slog.Warn("guildprofile attachment read failed", slog.Any("err", err))
		return nil, 0, errors.New(m.ProfileErrImageRead)
	}
	rawSize := len(data)
	if rawSize == 0 {
		return nil, 0, errors.New(m.ProfileErrImageEmpty)
	}
	if rawSize > maxBytes {
		return nil, 0, sizeLimitError(loc, maxBytes)
	}

	iconType, ok := detectDiscordIconType(data)
	if !ok {
		return nil, 0, errors.New(m.ProfileErrImageFormat)
	}
	icon := discord.NewIconRaw(iconType, data)
	return icon, rawSize, nil
}

func sizeLimitError(loc i18n.Locale, maxBytes int) error {
	m := i18n.Catalog(loc)
	if maxBytes < maxProfileImageBytes {
		return errors.New(m.ProfileErrCombinedSize)
	}
	return errors.New(m.ProfileErrImageSize)
}

func validateImageURL(loc i18n.Locale, u *url.URL, allowedHosts map[string]bool, requireHTTPS bool) error {
	m := i18n.Catalog(loc)
	if u == nil || u.Host == "" {
		return errors.New(m.ProfileErrURLNotAllowed)
	}
	if requireHTTPS && !strings.EqualFold(u.Scheme, "https") {
		return errors.New(m.ProfileErrURLNotAllowed)
	}
	if !requireHTTPS && !strings.EqualFold(u.Scheme, "https") && !strings.EqualFold(u.Scheme, "http") {
		return errors.New(m.ProfileErrURLNotAllowed)
	}
	host := strings.ToLower(u.Hostname())
	if !allowedHosts[host] {
		return errors.New(m.ProfileErrHostNotAllowed)
	}
	return nil
}

func detectDiscordIconType(data []byte) (discord.IconType, bool) {
	switch {
	case len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		return discord.IconTypePNG, true
	case len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF:
		return discord.IconTypeJPEG, true
	case len(data) >= 6 && (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a"):
		return discord.IconTypeGIF, true
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return discord.IconTypeWEBP, true
	default:
		return "", false
	}
}

func parseModalTextFields(loc i18n.Locale, data discord.ModalSubmitInteractionData) (nick *string, bio *string, err error) {
	m := i18n.Catalog(loc)
	if rawNick, ok := data.OptText("nick"); ok {
		trimmed := strings.TrimSpace(rawNick)
		if trimmed != "" {
			if utf8.RuneCountInString(trimmed) > MaxNickRunes {
				return nil, nil, errors.New(m.ProfileErrNickLen)
			}
			nick = &trimmed
		}
	}
	if rawBio, ok := data.OptText("bio"); ok {
		trimmed := strings.TrimSpace(rawBio)
		if trimmed != "" {
			if utf8.RuneCountInString(trimmed) > MaxBioRunes {
				return nil, nil, errors.New(m.ProfileErrBioLen)
			}
			bio = &trimmed
		}
	}
	return nick, bio, nil
}

// ParseUpdateFromModal extracts UpdateInput from a submitted profile edit modal,
// downloading any uploaded avatar/banner image attachments safely within the combined memory cap.
func ParseUpdateFromModal(ctx context.Context, data discord.ModalSubmitInteractionData, httpClient *http.Client) (UpdateInput, error) {
	return parseUpdateFromModalWithHosts(ctx, i18n.LocaleJA, data, httpClient, defaultAllowedImageHosts, true)
}

func parseUpdateFromModalWithHosts(
	ctx context.Context,
	loc i18n.Locale,
	data discord.ModalSubmitInteractionData,
	httpClient *http.Client,
	allowedHosts map[string]bool,
	requireHTTPS bool,
) (UpdateInput, error) {
	m := i18n.Catalog(loc)
	nick, bio, err := parseModalTextFields(loc, data)
	if err != nil {
		return UpdateInput{}, err
	}
	in := UpdateInput{Nick: nick, Bio: bio}

	avatarAtts, hasAvatar := data.OptAttachments("avatar")
	bannerAtts, hasBanner := data.OptAttachments("banner")
	hasAvatar = hasAvatar && len(avatarAtts) > 0
	hasBanner = hasBanner && len(bannerAtts) > 0

	if hasAvatar && hasBanner && avatarAtts[0].Size+bannerAtts[0].Size > maxCombinedProfileImageBytes {
		return UpdateInput{}, errors.New(m.ProfileErrCombinedSize)
	}

	remainingBytes := maxCombinedProfileImageBytes
	if hasAvatar {
		icon, rawBytes, err := fetchAttachmentIconBytesWithHosts(ctx, loc, httpClient, avatarAtts[0], maxProfileImageBytes, allowedHosts, requireHTTPS)
		if err != nil {
			return UpdateInput{}, fmt.Errorf("%s: %w", m.ProfileLabelAvatar, err)
		}
		in.Avatar = icon
		remainingBytes -= rawBytes
	}
	if hasBanner {
		limit := maxProfileImageBytes
		if hasAvatar && remainingBytes < limit {
			limit = remainingBytes
		}
		if hasAvatar && limit <= 0 {
			return UpdateInput{}, errors.New(m.ProfileErrCombinedSize)
		}
		icon, _, err := fetchAttachmentIconBytesWithHosts(ctx, loc, httpClient, bannerAtts[0], limit, allowedHosts, requireHTTPS)
		if err != nil {
			return UpdateInput{}, fmt.Errorf("%s: %w", m.ProfileLabelBanner, err)
		}
		in.Banner = icon
	}
	return in, nil
}

func applyModalUpdateLocale(
	ctx context.Context,
	loc i18n.Locale,
	updater MemberUpdater,
	httpClient *http.Client,
	guildID snowflake.ID,
	data discord.ModalSubmitInteractionData,
) (string, error) {
	return applyModalUpdateWithHosts(ctx, loc, updater, httpClient, guildID, data, defaultAllowedImageHosts, true)
}

func applyModalUpdateWithHosts(
	ctx context.Context,
	loc i18n.Locale,
	updater MemberUpdater,
	httpClient *http.Client,
	guildID snowflake.ID,
	data discord.ModalSubmitInteractionData,
	allowedHosts map[string]bool,
	requireHTTPS bool,
) (string, error) {
	m := i18n.Catalog(loc)
	nick, bio, err := parseModalTextFields(loc, data)
	if err != nil {
		return "", &modalParseError{err: err}
	}
	avatarAtts, hasAvatar := data.OptAttachments("avatar")
	bannerAtts, hasBanner := data.OptAttachments("banner")
	hasAvatar = hasAvatar && len(avatarAtts) > 0
	hasBanner = hasBanner && len(bannerAtts) > 0

	if !hasAvatar || !hasBanner {
		in := UpdateInput{Nick: nick, Bio: bio}
		if hasAvatar {
			icon, _, err := fetchAttachmentIconBytesWithHosts(ctx, loc, httpClient, avatarAtts[0], maxProfileImageBytes, allowedHosts, requireHTTPS)
			if err != nil {
				return "", &modalParseError{err: fmt.Errorf("%s: %w", m.ProfileLabelAvatar, err)}
			}
			in.Avatar = icon
		}
		if hasBanner {
			icon, _, err := fetchAttachmentIconBytesWithHosts(ctx, loc, httpClient, bannerAtts[0], maxProfileImageBytes, allowedHosts, requireHTTPS)
			if err != nil {
				return "", &modalParseError{err: fmt.Errorf("%s: %w", m.ProfileLabelBanner, err)}
			}
			in.Banner = icon
		}
		return ApplyUpdateLocale(ctx, loc, updater, guildID, in)
	}

	for _, item := range []struct {
		label string
		att   discord.Attachment
	}{
		{label: m.ProfileLabelAvatar, att: avatarAtts[0]},
		{label: m.ProfileLabelBanner, att: bannerAtts[0]},
	} {
		if item.att.Size > maxProfileImageBytes {
			return "", &modalParseError{err: fmt.Errorf("%s: %s", item.label, m.ProfileErrImageSize)}
		}
		parsed, pErr := url.Parse(strings.TrimSpace(item.att.URL))
		if pErr != nil || strings.TrimSpace(item.att.URL) == "" {
			return "", &modalParseError{err: fmt.Errorf("%s: %s", item.label, m.ProfileErrAttachBadURL)}
		}
		if vErr := validateImageURL(loc, parsed, allowedHosts, requireHTTPS); vErr != nil {
			return "", &modalParseError{err: fmt.Errorf("%s: %w", item.label, vErr)}
		}
	}

	avatarIcon, _, err := fetchAttachmentIconBytesWithHosts(ctx, loc, httpClient, avatarAtts[0], maxProfileImageBytes, allowedHosts, requireHTTPS)
	if err != nil {
		return "", &modalParseError{err: fmt.Errorf("%s: %w", m.ProfileLabelAvatar, err)}
	}
	firstParts, nickDenied, err := applySingleUpdate(ctx, loc, updater, guildID, UpdateInput{
		Nick:   nick,
		Bio:    bio,
		Avatar: avatarIcon,
	})
	avatarIcon = nil
	if err != nil {
		return "", err
	}

	bannerIcon, _, err := fetchAttachmentIconBytesWithHosts(ctx, loc, httpClient, bannerAtts[0], maxProfileImageBytes, allowedHosts, requireHTTPS)
	if err != nil {
		return "", fmt.Errorf(m.ProfileErrBannerFetchFmt, strings.Join(firstParts, m.ProfileListSep), err.Error())
	}
	secondParts, _, err := applySingleUpdate(ctx, loc, updater, guildID, UpdateInput{
		Banner: bannerIcon,
	})
	bannerIcon = nil
	if err != nil {
		return "", fmt.Errorf(m.ProfileErrBannerUpdateFmt, strings.Join(firstParts, m.ProfileListSep))
	}

	allParts := append(firstParts, secondParts...)
	if nickDenied {
		return fmt.Sprintf(m.ProfileNoticePartialFmt, strings.Join(allParts, m.ProfileListSep), m.ProfileErrNickPerm), nil
	}
	return fmt.Sprintf(m.ProfileNoticeUpdatedFmt, strings.Join(allParts, m.ProfileListSep)), nil
}

// ApplyUpdate applies non-nil fields in in using the default Japanese locale.
func ApplyUpdate(ctx context.Context, updater MemberUpdater, guildID snowflake.ID, in UpdateInput) (string, error) {
	return ApplyUpdateLocale(ctx, i18n.LocaleJA, updater, guildID, in)
}

// ApplyUpdateLocale applies non-nil fields in in to the bot's per-guild member profile.
func ApplyUpdateLocale(ctx context.Context, loc i18n.Locale, updater MemberUpdater, guildID snowflake.ID, in UpdateInput) (string, error) {
	m := i18n.Catalog(loc)
	if updater == nil {
		return "", errors.New(m.ProfileErrNotReady)
	}
	if in.Nick == nil && in.Bio == nil && in.Avatar == nil && in.Banner == nil {
		return m.ProfileErrNoChanges, nil
	}

	if in.Avatar != nil && in.Banner != nil {
		firstParts, nickDenied, err := applySingleUpdate(ctx, loc, updater, guildID, UpdateInput{
			Nick:   in.Nick,
			Bio:    in.Bio,
			Avatar: in.Avatar,
		})
		if err != nil {
			return "", err
		}
		secondParts, _, err := applySingleUpdate(ctx, loc, updater, guildID, UpdateInput{
			Banner: in.Banner,
		})
		if err != nil {
			return "", fmt.Errorf(m.ProfileErrBannerUpdateFmt, strings.Join(firstParts, m.ProfileListSep))
		}
		allParts := append(firstParts, secondParts...)
		if nickDenied {
			return fmt.Sprintf(m.ProfileNoticePartialFmt, strings.Join(allParts, m.ProfileListSep), m.ProfileErrNickPerm), nil
		}
		return fmt.Sprintf(m.ProfileNoticeUpdatedFmt, strings.Join(allParts, m.ProfileListSep)), nil
	}

	updatedParts, nickDenied, err := applySingleUpdate(ctx, loc, updater, guildID, in)
	if err != nil {
		return "", err
	}
	if nickDenied {
		if len(updatedParts) == 0 {
			return "⚠️ " + m.ProfileErrNickPerm, nil
		}
		return fmt.Sprintf(m.ProfileNoticePartialFmt, strings.Join(updatedParts, m.ProfileListSep), m.ProfileErrNickPerm), nil
	}
	return fmt.Sprintf(m.ProfileNoticeUpdatedFmt, strings.Join(updatedParts, m.ProfileListSep)), nil
}

func applySingleUpdate(ctx context.Context, loc i18n.Locale, updater MemberUpdater, guildID snowflake.ID, in UpdateInput) (updatedParts []string, nickDenied bool, err error) {
	m := i18n.Catalog(loc)
	if updater == nil {
		return nil, false, errors.New(m.ProfileErrNotReady)
	}
	upd := discord.CurrentMemberUpdate{}
	if in.Nick != nil {
		nick := strings.TrimSpace(*in.Nick)
		if utf8.RuneCountInString(nick) > MaxNickRunes {
			return nil, false, errors.New(m.ProfileErrNickLen)
		}
		upd.Nick = &nick
		updatedParts = append(updatedParts, m.ProfilePartNick)
	}
	if in.Bio != nil {
		bio := strings.TrimSpace(*in.Bio)
		if utf8.RuneCountInString(bio) > MaxBioRunes {
			return nil, false, errors.New(m.ProfileErrBioLen)
		}
		upd.Bio = &bio
		updatedParts = append(updatedParts, m.ProfilePartBio)
	}
	if in.Avatar != nil {
		upd.Avatar = omit.New(in.Avatar)
		updatedParts = append(updatedParts, m.ProfilePartAvatar)
	}
	if in.Banner != nil {
		upd.Banner = omit.New(in.Banner)
		updatedParts = append(updatedParts, m.ProfilePartBanner)
	}

	_, err = updater.UpdateCurrentMember(guildID, upd, rest.WithCtx(ctx))
	if err == nil {
		return updatedParts, false, nil
	}
	if upd.Nick != nil && isForbiddenError(err) {
		hasOthers := upd.Bio != nil || upd.Avatar.OK || upd.Banner.OK
		if !hasOthers {
			return nil, true, nil
		}
		upd.Nick = nil
		remaining := updatedParts[1:]
		if _, retryErr := updater.UpdateCurrentMember(guildID, upd, rest.WithCtx(ctx)); retryErr != nil {
			slog.Warn("guildprofile retry without nick failed", slog.String("guild_id", guildID.String()), slog.Any("err", retryErr))
			return nil, false, errors.New(m.ProfileErrUpdateFailed)
		}
		return remaining, true, nil
	}

	slog.Warn("guildprofile update failed", slog.String("guild_id", guildID.String()), slog.Any("err", err))
	return nil, false, errors.New(m.ProfileErrUpdateFailed)
}

// ApplyReset clears per-guild nickname, bio, avatar, and banner using the default Japanese locale.
func ApplyReset(ctx context.Context, updater MemberUpdater, guildID snowflake.ID) (string, error) {
	return ApplyResetLocale(ctx, i18n.LocaleJA, updater, guildID)
}

// ApplyResetLocale clears per-guild nickname, bio, avatar, and banner back to global defaults.
func ApplyResetLocale(ctx context.Context, loc i18n.Locale, updater MemberUpdater, guildID snowflake.ID) (string, error) {
	m := i18n.Catalog(loc)
	if updater == nil {
		return "", errors.New(m.ProfileErrNotReady)
	}
	empty := ""
	upd := discord.CurrentMemberUpdate{
		Nick:   &empty,
		Bio:    &empty,
		Avatar: omit.New[*discord.Icon](nil),
		Banner: omit.New[*discord.Icon](nil),
	}
	_, err := updater.UpdateCurrentMember(guildID, upd, rest.WithCtx(ctx))
	if err == nil {
		return m.ProfileNoticeResetDone, nil
	}
	if isForbiddenError(err) {
		upd.Nick = nil
		if _, retryErr := updater.UpdateCurrentMember(guildID, upd, rest.WithCtx(ctx)); retryErr != nil {
			slog.Warn("guildprofile reset retry without nick failed", slog.String("guild_id", guildID.String()), slog.Any("err", retryErr))
			return "", errors.New(m.ProfileErrResetFailed)
		}
		return m.ProfileNoticeResetPartial, nil
	}
	slog.Warn("guildprofile reset failed", slog.String("guild_id", guildID.String()), slog.Any("err", err))
	return "", errors.New(m.ProfileErrResetFailed)
}

func isForbiddenError(err error) bool {
	var rErr *rest.Error
	if !errors.As(err, &rErr) {
		return false
	}
	if rErr.Response != nil && rErr.Response.StatusCode == http.StatusForbidden {
		return true
	}
	return rErr.Code == rest.JSONErrorCodeLackPermissionsToPerformAction || rErr.Code == rest.JSONErrorCodeMissingAccess
}
