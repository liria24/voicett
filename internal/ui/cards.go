package ui

import (
	"fmt"
	"strings"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/appemoji"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
	"github.com/liria24/voicett/internal/textutil"
)

const (
	joinChangelogSummaryMaxRunes = 180
	cardChangelogSummaryMaxRunes = 240
)

// headerBlock builds a Section with a Small Thumbnail when avatarURL is non-empty,
// or returns the text blocks directly to avoid invalid Accessory-less Sections.
func headerBlock(avatarURL string, texts ...discord.TextDisplayComponent) []discord.ContainerSubComponent {
	if avatarURL == "" {
		out := make([]discord.ContainerSubComponent, 0, len(texts))
		for _, t := range texts {
			out = append(out, t)
		}
		return out
	}
	sub := make([]discord.SectionSubComponent, 0, len(texts))
	for _, t := range texts {
		sub = append(sub, t)
	}
	return []discord.ContainerSubComponent{
		discord.NewSection(sub...).WithAccessory(
			discord.NewThumbnail(avatarURL).WithSize(discord.ThumbnailSizeSmall),
		),
	}
}

// HelpLinks supplies optional external web links rendered at the bottom of /help.
type HelpLinks struct {
	TermsURL   string
	PrivacyURL string
}

func BuildHelpComponents(loc i18n.Locale, avatarURL string, links ...HelpLinks) []discord.LayoutComponent {
	m := i18n.Catalog(loc)
	collapsibleItems := []discord.CollapsibleItem{
		discord.NewCollapsibleItem(
			m.HelpSecBasic,
			discord.NewTextDisplay(m.HelpSecBasicBody),
		).WithExpanded(true),
		discord.NewCollapsibleItem(
			m.HelpSecVoice,
			discord.NewTextDisplay(m.HelpSecVoiceBody),
		),
		discord.NewCollapsibleItem(
			m.HelpSecDictSettings,
			discord.NewTextDisplay(m.HelpSecDictBody),
		),
		discord.NewCollapsibleItem(
			m.HelpSecRules,
			discord.NewTextDisplay(m.HelpSecRulesBody),
		),
		discord.NewCollapsibleItem(
			m.HelpSecLicenses,
			discord.NewTextDisplay(m.HelpSecLicensesBody),
		),
	}
	items := make([]discord.ContainerSubComponent, 0, 5)
	items = append(items, headerBlock(
		avatarURL,
		discord.NewTextDisplay(m.HelpTitle),
		discord.NewTextDisplay(m.HelpIntro),
	)...)
	items = append(items,
		discord.NewSmallSeparator(),
		discord.NewCollapsible(collapsibleItems...),
	)
	if len(links) > 0 {
		var btns []discord.ActionRowSubComponent
		if u := strings.TrimSpace(links[0].TermsURL); u != "" {
			btns = append(btns, discord.NewLinkButton(m.HelpLinkTerms, u))
		}
		if u := strings.TrimSpace(links[0].PrivacyURL); u != "" {
			btns = append(btns, discord.NewLinkButton(m.HelpLinkPrivacy, u))
		}
		if len(btns) > 0 {
			items = append(items,
				discord.NewSmallSeparator(),
				discord.NewActionRow(btns...),
			)
		}
	}
	return []discord.LayoutComponent{
		discord.NewContainer(items...).WithAccentColor(AccentColor),
	}
}

func BuildHelpMessage(loc i18n.Locale, avatarURL string, links ...HelpLinks) discord.MessageCreate {
	return discord.NewMessageCreateV2(BuildHelpComponents(loc, avatarURL, links...)...).WithEphemeral(true)
}

func formatChangelogCategories(loc i18n.Locale, categories []string) (primaryEmoji string, labels string) {
	if len(categories) == 0 {
		return FormatChangelogCategory(loc, "feature")
	}
	sep := "・"
	if loc == i18n.LocaleEN {
		sep = " / "
	}
	parts := make([]string, 0, len(categories))
	for i, cat := range categories {
		emoji, lbl := FormatChangelogCategory(loc, cat)
		if i == 0 {
			primaryEmoji = emoji
		}
		parts = append(parts, lbl)
	}
	return primaryEmoji, strings.Join(parts, sep)
}

func formatChangelogEntryBlock(loc i18n.Locale, ent ChangelogEntryView, maxLeadRunes int) string {
	m := i18n.Catalog(loc)
	emoji, catLabel := formatChangelogCategories(loc, ent.Categories)
	title := textutil.TruncateRunes(strings.TrimSpace(ent.Title), 100)
	if ent.FallbackToJA && m.ChangelogFallbackJaSuffix != "" {
		title += m.ChangelogFallbackJaSuffix
	}
	metaParts := make([]string, 0, 3)
	if strings.TrimSpace(ent.Version) != "" {
		metaParts = append(metaParts, "`"+strings.TrimSpace(ent.Version)+"`")
	}
	metaParts = append(metaParts, catLabel)
	if !ent.PublishedAt.IsZero() {
		metaParts = append(metaParts, ent.PublishedAt.UTC().Format(m.ChangelogDateLayout))
	}
	lead := textutil.TruncateRunes(strings.TrimSpace(ent.Lead), maxLeadRunes)
	var b strings.Builder
	fmt.Fprintf(&b, "%s **%s** (%s)", emoji, title, strings.Join(metaParts, " · "))
	if lead != "" {
		b.WriteByte('\n')
		b.WriteString(lead)
	}
	return b.String()
}

func sanitizePlainCollapsibleText(raw string, maxRunes int) string {
	cleaned := strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\t", " ").Replace(raw)
	cleaned = store.StripInlineMarkdown(cleaned)
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	return textutil.TruncateRunes(cleaned, maxRunes)
}

func buildJoinChangelogCollapsibleItem(loc i18n.Locale, notice *JoinChangelogNotice) discord.CollapsibleItem {
	m := i18n.Catalog(loc)
	entries := notice.Entries
	if len(entries) > JoinChangelogMaxItems {
		entries = entries[:JoinChangelogMaxItems]
	}
	totalUnread := len(entries) + max(0, notice.OverflowCount)

	var label string
	if totalUnread == 1 {
		label = m.ChangelogCollapsibleLabelOne
	} else {
		label = fmt.Sprintf(m.ChangelogCollapsibleLabelFmt, totalUnread)
	}
	label = sanitizePlainCollapsibleText(label, 100)

	// Plain-text collapsible description previewing the latest unread release (<= 100 runes, no Markdown).
	first := entries[0]
	headline := strings.TrimSpace(first.Title)
	if ver := strings.TrimSpace(first.Version); ver != "" {
		headline = ver + " " + headline
	}
	if first.FallbackToJA && m.ChangelogFallbackJaSuffix != "" {
		headline += m.ChangelogFallbackJaSuffix
	}
	var desc string
	if totalUnread > 1 {
		desc = fmt.Sprintf(m.ChangelogCollapsibleDescMoreFmt, textutil.TruncateRunes(headline, 72), totalUnread-1)
	} else {
		desc = headline
	}
	desc = sanitizePlainCollapsibleText(desc, 100)

	var body strings.Builder
	for i, ent := range entries {
		if i > 0 {
			body.WriteString("\n\n")
		}
		body.WriteString(formatChangelogEntryBlock(loc, ent, joinChangelogSummaryMaxRunes))
	}
	if notice.OverflowCount > 0 {
		body.WriteString("\n\n")
		if notice.OverflowCount == 1 {
			body.WriteString(m.ChangelogOverflowOne)
		} else {
			fmt.Fprintf(&body, m.ChangelogOverflowFmt, notice.OverflowCount)
		}
	}

	rowButtons := []discord.ActionRowSubComponent{
		discord.NewSecondaryButton(m.ChangelogBtnHistory, CustomIDJoinNoticeChangelog).WithEmoji(discord.NewComponentEmoji("📋")),
	}
	if strings.TrimSpace(notice.ChangelogURL) != "" {
		rowButtons = append(rowButtons, discord.NewLinkButton(m.ChangelogBtnWeb, strings.TrimSpace(notice.ChangelogURL)))
	}

	return discord.NewCollapsibleItem(
		label,
		discord.NewTextDisplay(body.String()),
		discord.NewActionRow(rowButtons...),
	).WithDescription(desc).WithExpanded(false)
}

func BuildJoinPanelComponents(loc i18n.Locale, vcID, textChID snowflake.ID, cfg store.GuildSettings, avatarURL string, notice *JoinChangelogNotice) []discord.LayoutComponent {
	m := i18n.Catalog(loc)
	vcOnlyNote := ""
	if cfg.ReadVCMembersOnly {
		vcOnlyNote = m.JoinPanelVCOnlyNote
	}
	items := make([]discord.ContainerSubComponent, 0, 7)
	items = append(items, headerBlock(
		avatarURL,
		discord.NewTextDisplay(m.JoinPanelTitle),
		discord.NewTextDisplay(fmt.Sprintf(
			m.JoinPanelBodyFmt,
			vcID.String(), textChID.String(), vcOnlyNote, cfg.VolumePercent, cfg.SpeedScale,
		)),
	)...)
	items = append(items,
		discord.NewSmallSeparator(),
		discord.NewActionRow(
			discord.NewPrimaryButton(m.JoinBtnVoice, CustomIDJoinOpenVoice).WithEmoji(discord.NewComponentEmoji("🎛️")),
			discord.NewSecondaryButton(m.JoinBtnSkip, CustomIDJoinSkip).WithEmoji(discord.NewComponentEmoji("⏭️")),
			discord.NewDangerButton(m.JoinBtnLeave, CustomIDJoinLeave).WithEmoji(discord.NewComponentEmoji("👋")),
			discord.NewOverflowMenu(
				discord.NewOverflowMenuGroup(
					discord.NewDefaultMenuActionItem(m.JoinMenuSkipAll, CustomIDJoinSkipAll).
						WithEmoji(discord.NewComponentEmoji("⏩")).
						WithDescription(m.JoinMenuSkipAllDesc),
				).WithLabel(m.JoinMenuGroupPlayback),
				discord.NewOverflowMenuGroup(
					discord.NewDefaultMenuActionItem(m.JoinMenuDict, CustomIDJoinOpenDict).
						WithEmoji(discord.NewComponentEmoji("📖")).
						WithDescription(m.JoinMenuDictDesc),
					discord.NewDefaultMenuActionItem(m.JoinMenuSettings, CustomIDJoinOpenSettings).
						WithEmoji(discord.NewComponentEmoji("⚙️")).
						WithDescription(m.JoinMenuSettingsDesc),
				).WithLabel(m.JoinMenuGroupServer),
				discord.NewOverflowMenuGroup(
					discord.NewDefaultMenuActionItem(m.JoinMenuChangelog, CustomIDJoinOpenChangelog).
						WithEmoji(discord.NewComponentEmoji("🆕")).
						WithDescription(m.JoinMenuChangelogDesc),
					discord.NewDefaultMenuActionItem(m.JoinMenuHelp, CustomIDJoinOpenHelp).
						WithEmoji(discord.NewComponentEmoji("❓")).
						WithDescription(m.JoinMenuHelpDesc),
				).WithLabel(m.JoinMenuGroupOther),
			),
		),
	)
	if notice != nil && len(notice.Entries) > 0 {
		items = append(items,
			discord.NewSmallSeparator(),
			discord.NewCollapsible(buildJoinChangelogCollapsibleItem(loc, notice)),
		)
	}
	return []discord.LayoutComponent{
		discord.NewContainer(items...).WithAccentColor(AccentColor),
	}
}

func BuildChangelogCard(loc i18n.Locale, entries []ChangelogEntryView, page int, changelogURL string) []discord.LayoutComponent {
	m := i18n.Catalog(loc)
	totalPages := max(1, (len(entries)+ChangelogPageSize-1)/ChangelogPageSize)
	if page < 0 {
		page = 0
	}
	if page >= totalPages {
		page = totalPages - 1
	}

	header := fmt.Sprintf("%s\n%s", m.ChangelogCardTitle, fmt.Sprintf(m.ChangelogCardPageFmt, len(entries), page+1, totalPages))
	var body string
	if len(entries) == 0 {
		body = m.ChangelogCardEmpty
	} else {
		start := page * ChangelogPageSize
		end := min(len(entries), start+ChangelogPageSize)
		var out strings.Builder
		for i, ent := range entries[start:end] {
			if i > 0 {
				out.WriteString("\n\n")
			}
			out.WriteString(formatChangelogEntryBlock(loc, ent, cardChangelogSummaryMaxRunes))
		}
		body = out.String()
	}

	items := []discord.ContainerSubComponent{
		discord.NewTextDisplay(header),
		discord.NewSmallSeparator(),
		discord.NewTextDisplay(body),
	}

	var rowItems []discord.ActionRowSubComponent
	if totalPages > 1 {
		rowItems = append(rowItems,
			discord.NewSecondaryButton(m.ChangelogPagePrev, fmt.Sprintf("%s%d", CustomIDChangelogPagePrefix, page-1)).
				WithEmoji(discord.NewComponentEmoji("◀️")).
				WithDisabled(page == 0),
			discord.NewSecondaryButton(m.ChangelogPageNext, fmt.Sprintf("%s%d", CustomIDChangelogPagePrefix, page+1)).
				WithEmoji(discord.NewComponentEmoji("▶️")).
				WithDisabled(page >= totalPages-1),
		)
	}
	if strings.TrimSpace(changelogURL) != "" {
		rowItems = append(rowItems, discord.NewLinkButton(m.ChangelogBtnWeb, strings.TrimSpace(changelogURL)))
	}
	if len(rowItems) > 0 {
		items = append(items, discord.NewSmallSeparator(), discord.NewActionRow(rowItems...))
	}

	return []discord.LayoutComponent{
		discord.NewContainer(items...).WithAccentColor(UpdateAccentColor),
	}
}

func BuildDisconnectedPanelComponents(loc i18n.Locale, avatarURL string) []discord.LayoutComponent {
	m := i18n.Catalog(loc)
	items := headerBlock(
		avatarURL,
		discord.NewTextDisplay(m.DisconnectedTitle),
		discord.NewTextDisplay(m.DisconnectedDescription),
	)
	return []discord.LayoutComponent{
		discord.NewContainer(items...).WithAccentColor(MutedAccentColor),
	}
}

func BuildVoiceCard(
	loc i18n.Locale,
	req speech.SynthesisRequest,
	guildCfg store.GuildSettings,
	source string,
	voiceLabel string,
	userAvatarURL string,
	notice string,
	voiceOptions []discord.StringSelectMenuOption,
	speakerOptions []discord.StringSelectMenuOption,
	totalSpeakers int,
	emojis *appemoji.Registry,
) []discord.LayoutComponent {
	m := i18n.Catalog(loc)
	summary := strings.Builder{}
	if notice != "" {
		summary.WriteString(notice)
		summary.WriteString("\n\n")
	}
	voiceDisplay := voiceLabel
	if source == "guild_auto_assigned" {
		voiceDisplay += m.VoiceAutoAssignedSuffix
	}
	fmt.Fprintf(&summary,
		m.VoiceSummaryFmt,
		FormatVoiceSourceLabel(loc, source),
		ProviderBadge(req.Provider, emojis),
		voiceDisplay,
		req.SpeedScale,
		guildCfg.VolumePercent,
	)

	normPitch := speech.NormalizePitchToScale(req.Provider, req.PitchScale)
	detail := strings.Builder{}
	fmt.Fprintf(&detail, m.VoiceDetailPitchFmt, normPitch)
	if req.Provider == speech.ProviderOpenJTalk {
		alphaText := m.VoiceDetailAlphaDefault
		if req.AlphaScale != nil {
			alphaText = fmt.Sprintf("%.3f", *req.AlphaScale)
		}
		fmt.Fprintf(&detail, m.VoiceDetailAlphaFmt, alphaText)
	}
	detail.WriteString(m.VoiceDetailPriority)

	toggleLabel := fmt.Sprintf(m.VoiceMenuToggleFmt, FormatProviderName(NextProvider(req.Provider)))

	items := make([]discord.ContainerSubComponent, 0, 10)
	items = append(items, headerBlock(
		userAvatarURL,
		discord.NewTextDisplay(m.VoiceCardTitle),
		discord.NewTextDisplay(summary.String()),
	)...)
	items = append(items,
		discord.NewCollapsible(
			discord.NewCollapsibleItem(
				m.VoiceDetailCollapsible,
				discord.NewTextDisplay(detail.String()),
			),
		),
		discord.NewSmallSeparator(),
	)
	items = appendVoiceSelectRows(loc, items, voiceSelectRowConfig{
		provider:            req.Provider,
		providerCustomID:    CustomIDVoiceSelectProvider,
		providerPlaceholder: m.VoiceSelectProviderPH,
		speakerCustomID:     CustomIDVoiceSelectSpeaker,
		speakerPlaceholder:  m.VoiceSelectSpeakerPH,
		voiceCustomID:       CustomIDVoiceSelect,
		voicePlaceholder:    m.VoiceSelectVoicePH,
		stylePlaceholder:    m.VoiceSelectStylePH,
		overflowHintCommand: "/voice voice:",
		voiceOptions:        voiceOptions,
		speakerOptions:      speakerOptions,
		totalSpeakers:       totalSpeakers,
		emojis:              emojis,
	})
	items = append(items, discord.NewActionRow(
		discord.NewPrimaryButton(m.VoiceBtnEdit, CustomIDVoiceEdit).WithEmoji(discord.NewComponentEmoji("🎛️")),
		discord.NewSecondaryButton(m.VoiceBtnReroll, CustomIDVoiceReroll).WithEmoji(emojis.ComponentEmoji(appemoji.EmojiDice, "🎲")),
		discord.NewOverflowMenu(
			discord.NewOverflowMenuGroup(
				discord.NewDefaultMenuActionItem(toggleLabel, CustomIDVoiceToggleProvider).
					WithEmoji(discord.NewComponentEmoji("🔁")).
					WithDescription(m.VoiceMenuToggleDesc),
			).WithLabel(m.VoiceMenuGroupProvider),
			discord.NewOverflowMenuGroup(
				discord.NewDangerMenuActionItem(m.VoiceMenuResetGuild, CustomIDVoiceResetGuild).
					WithDescription(m.VoiceMenuResetGuildDesc),
				discord.NewDangerMenuActionItem(m.VoiceMenuResetGlobal, CustomIDVoiceResetGlobal).
					WithDescription(m.VoiceMenuResetGlobalDesc),
				discord.NewDangerMenuActionItem(m.VoiceMenuResetAll, CustomIDVoiceResetAll).
					WithDescription(m.VoiceMenuResetAllDesc),
			).WithLabel(m.VoiceMenuGroupReset),
		),
	))

	return []discord.LayoutComponent{
		discord.NewContainer(items...).WithAccentColor(AccentColor),
	}
}

func BuildDictListComponents(loc i18n.Locale, entries []store.DictEntry, page int, canManage bool, allowMemberDict bool, notice string) []discord.LayoutComponent {
	m := i18n.Catalog(loc)
	totalPages := max(1, (len(entries)+DictPageSize-1)/DictPageSize)
	if page < 0 {
		page = 0
	}
	if page >= totalPages {
		page = totalPages - 1
	}

	header := strings.Builder{}
	header.WriteString(m.DictCardTitle)
	if notice != "" {
		header.WriteString("\n")
		header.WriteString(notice)
	}
	header.WriteString("\n")
	fmt.Fprintf(&header, m.DictCardHeaderStatsFmt, len(entries), speech.MaxDictEntriesPerGuild, page+1, totalPages)

	var body string
	if len(entries) == 0 {
		body = m.DictCardEmpty
	} else {
		start := page * DictPageSize
		end := min(len(entries), start+DictPageSize)
		var out strings.Builder
		for _, ent := range entries[start:end] {
			kind := m.DictKindWord
			if ent.IsRegex {
				kind = m.DictKindRegex
			}
			fmt.Fprintf(&out, m.DictEntryLineFmt, ent.EntryID, kind, ent.Priority, ent.Pattern, ent.Replacement)
		}
		body = strings.TrimRight(out.String(), "\n")
	}

	var rowItems []discord.ActionRowSubComponent
	if totalPages > 1 {
		rowItems = append(rowItems,
			discord.NewSecondaryButton(m.DictBtnPrev, fmt.Sprintf("%s%d", CustomIDDictPagePrefix, page-1)).
				WithEmoji(discord.NewComponentEmoji("◀️")).
				WithDisabled(page == 0),
			discord.NewSecondaryButton(m.DictBtnNext, fmt.Sprintf("%s%d", CustomIDDictPagePrefix, page+1)).
				WithEmoji(discord.NewComponentEmoji("▶️")).
				WithDisabled(page >= totalPages-1),
		)
	}
	if canManage || allowMemberDict {
		addLabel, removeLabel, removeDesc := m.DictBtnAddWord, m.DictMenuRemoveWord, m.DictMenuRemoveWordDesc
		if canManage {
			addLabel, removeLabel, removeDesc = m.DictBtnAddRule, m.DictMenuRemoveRule, m.DictMenuRemoveRuleDesc
		}
		rowItems = append(rowItems,
			discord.NewPrimaryButton(addLabel, fmt.Sprintf("%s%d", CustomIDDictAddPrefix, page)).WithEmoji(discord.NewComponentEmoji("➕")),
			discord.NewOverflowMenu(
				discord.NewOverflowMenuGroup(
					discord.NewDangerMenuActionItem(removeLabel, fmt.Sprintf("%s%d", CustomIDDictRemovePrefix, page)).
						WithEmoji(discord.NewComponentEmoji("🗑️")).
						WithDescription(removeDesc),
					discord.NewDefaultMenuActionItem(m.DictMenuRefresh, fmt.Sprintf("%s%d", CustomIDDictRefreshPrefix, page)).
						WithEmoji(discord.NewComponentEmoji("🔄")).
						WithDescription(m.DictMenuRefreshDesc),
				).WithLabel(m.DictMenuGroupOps),
			),
		)
	} else {
		rowItems = append(rowItems,
			discord.NewSecondaryButton(m.DictBtnRefresh, fmt.Sprintf("%s%d", CustomIDDictRefreshPrefix, page)).
				WithEmoji(discord.NewComponentEmoji("🔄")),
		)
	}

	rulesText := m.DictRulesBase
	if allowMemberDict {
		rulesText += m.DictRulesMemberAllowed
	} else {
		rulesText += m.DictRulesAdminOnly
	}

	items := []discord.ContainerSubComponent{
		discord.NewTextDisplay(header.String()),
		discord.NewSmallSeparator(),
		discord.NewTextDisplay(body),
		discord.NewCollapsible(
			discord.NewCollapsibleItem(
				m.DictRulesCollapsible,
				discord.NewTextDisplay(rulesText),
			),
		),
		discord.NewSmallSeparator(),
		discord.NewActionRow(rowItems...),
	}
	return []discord.LayoutComponent{
		discord.NewContainer(items...).WithAccentColor(AccentColor),
	}
}

func BuildSettingsCard(
	loc i18n.Locale,
	cfg store.GuildSettings,
	voiceLabel string,
	avatarURL string,
	canManage bool,
	notice string,
	voiceOptions []discord.StringSelectMenuOption,
	speakerOptions []discord.StringSelectMenuOption,
	totalSpeakers int,
	emojis *appemoji.Registry,
) []discord.LayoutComponent {
	m := i18n.Catalog(loc)
	summary := strings.Builder{}
	if notice != "" {
		summary.WriteString(notice)
		summary.WriteString("\n\n")
	}
	fmt.Fprintf(&summary,
		m.SettingsSummaryFmt,
		ProviderBadge(cfg.DefaultProvider, emojis),
		voiceLabel,
		cfg.SpeedScale,
		cfg.VolumePercent,
		FormatBoolOnOff(loc, cfg.AutoAssignVoice),
		FormatBoolOnOff(loc, cfg.AutoReadTextInVoice),
		FormatBoolOnOff(loc, cfg.ReadVCMembersOnly),
		FormatMemberDictLabel(loc, cfg.AllowMemberDict),
		FormatGuildLocaleLabel(loc, cfg.Locale),
	)

	items := make([]discord.ContainerSubComponent, 0, 8)
	items = append(items, headerBlock(
		avatarURL,
		discord.NewTextDisplay(m.SettingsCardTitle),
		discord.NewTextDisplay(summary.String()),
	)...)
	items = append(items, discord.NewSmallSeparator())

	if canManage {
		items = appendVoiceSelectRows(loc, items, voiceSelectRowConfig{
			provider:            cfg.DefaultProvider,
			providerCustomID:    CustomIDSettingsSelectProvider,
			providerPlaceholder: m.SettingsSelectProviderPH,
			speakerCustomID:     CustomIDSettingsSelectSpeaker,
			speakerPlaceholder:  m.SettingsSelectSpeakerPH,
			voiceCustomID:       CustomIDSettingsSelectVoice,
			voicePlaceholder:    m.SettingsSelectVoicePH,
			stylePlaceholder:    m.SettingsSelectStylePH,
			overflowHintCommand: "/settings voice:",
			voiceOptions:        voiceOptions,
			speakerOptions:      speakerOptions,
			totalSpeakers:       totalSpeakers,
			emojis:              emojis,
		})
		toggleLabel := fmt.Sprintf(m.VoiceMenuToggleFmt, FormatProviderName(NextProvider(cfg.DefaultProvider)))
		items = append(items, discord.NewActionRow(
			discord.NewPrimaryButton(m.SettingsBtnEdit, CustomIDSettingsEdit).WithEmoji(discord.NewComponentEmoji("⚙️")),
			discord.NewSecondaryButton(toggleLabel, CustomIDSettingsToggleProvider).WithEmoji(discord.NewComponentEmoji("🔁")),
			discord.NewOverflowMenu(
				discord.NewOverflowMenuGroup(
					discord.NewDefaultMenuActionItem(m.SettingsMenuProfile, CustomIDSettingsOpenProfile).
						WithEmoji(discord.NewComponentEmoji("🪪")).
						WithDescription(m.SettingsMenuProfileDesc),
				).WithLabel(m.SettingsMenuGroupDisplay),
			),
		))
	} else {
		items = append(items, discord.NewTextDisplay(m.SettingsManageHint))
	}

	return []discord.LayoutComponent{
		discord.NewContainer(items...).WithAccentColor(AccentColor),
	}
}

type voiceSelectRowConfig struct {
	provider            string
	providerCustomID    string
	providerPlaceholder string
	speakerCustomID     string
	speakerPlaceholder  string
	voiceCustomID       string
	voicePlaceholder    string
	stylePlaceholder    string
	overflowHintCommand string
	voiceOptions        []discord.StringSelectMenuOption
	speakerOptions      []discord.StringSelectMenuOption
	totalSpeakers       int
	emojis              *appemoji.Registry
}

func appendVoiceSelectRows(loc i18n.Locale, items []discord.ContainerSubComponent, cfg voiceSelectRowConfig) []discord.ContainerSubComponent {
	m := i18n.Catalog(loc)
	items = append(items, discord.NewActionRow(
		discord.NewStringSelectMenu(cfg.providerCustomID, cfg.providerPlaceholder, BuildProviderSelectOptions(loc, cfg.provider, cfg.emojis)...),
	))
	if cfg.provider == speech.ProviderVoicevox && len(cfg.speakerOptions) > 0 {
		items = append(items, discord.NewActionRow(
			discord.NewStringSelectMenu(cfg.speakerCustomID, cfg.speakerPlaceholder, cfg.speakerOptions...),
		))
	}
	if len(cfg.voiceOptions) > 0 {
		placeholder := cfg.voicePlaceholder
		if cfg.provider == speech.ProviderVoicevox {
			placeholder = cfg.stylePlaceholder
		}
		items = append(items, discord.NewActionRow(
			discord.NewStringSelectMenu(cfg.voiceCustomID, placeholder, cfg.voiceOptions...),
		))
	}
	if cfg.provider == speech.ProviderVoicevox && cfg.totalSpeakers > 25 {
		items = append(items, discord.NewTextDisplay(fmt.Sprintf(m.VoiceOverflowSpeakersFmt, cfg.overflowHintCommand)))
	}
	return items
}
