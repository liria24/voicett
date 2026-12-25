package ui

import (
	"fmt"
	"strconv"

	"github.com/disgoorg/disgo/discord"
	"github.com/liria24/voicett/internal/appemoji"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
	"github.com/liria24/voicett/internal/textutil"
)

// ClampChoiceName truncates Discord select/autocomplete labels to 100 runes.
func ClampChoiceName(s string) string {
	return textutil.TruncateRunes(s, 100)
}

// CapOptionsWithCurrent returns up to maxOpts items from items, prepending the matching
// current item if it would otherwise be truncated past maxOpts.
func CapOptionsWithCurrent[T any](items []T, maxOpts int, isCurrent func(T) bool) []T {
	if maxOpts <= 0 || len(items) <= maxOpts {
		return items
	}
	trimmed := make([]T, 0, maxOpts)
	found := false
	for _, it := range items[:maxOpts] {
		if isCurrent != nil && isCurrent(it) {
			found = true
		}
		trimmed = append(trimmed, it)
	}
	if !found && isCurrent != nil {
		for _, it := range items[maxOpts:] {
			if isCurrent(it) {
				trimmed = append([]T{it}, trimmed[:maxOpts-1]...)
				break
			}
		}
	}
	return trimmed
}

func FormatProviderName(provider string) string {
	switch provider {
	case speech.ProviderVoicevox:
		return "VOICEVOX"
	case speech.ProviderChibi:
		return "Chibi-TTS"
	default:
		return "Open JTalk"
	}
}

func NextProvider(cur string) string {
	switch cur {
	case speech.ProviderOpenJTalk:
		return speech.ProviderChibi
	case speech.ProviderChibi:
		return speech.ProviderVoicevox
	default:
		return speech.ProviderOpenJTalk
	}
}

func BuildProviderSelectOptions(loc i18n.Locale, current string, emojis *appemoji.Registry) []discord.StringSelectMenuOption {
	m := i18n.Catalog(loc)
	return []discord.StringSelectMenuOption{
		discord.NewStringSelectMenuOption("VOICEVOX", speech.ProviderVoicevox).
			WithDescription(m.ProviderVVDesc).
			WithEmoji(emojis.ComponentEmoji(appemoji.EmojiVoicevox, "🗣️")).
			WithDefault(current == speech.ProviderVoicevox),
		discord.NewStringSelectMenuOption("Open JTalk", speech.ProviderOpenJTalk).
			WithDescription(m.ProviderOJTDesc).
			WithEmoji(emojis.ComponentEmoji(appemoji.EmojiOpenJTalk, "🌊")).
			WithDefault(current == speech.ProviderOpenJTalk),
		discord.NewStringSelectMenuOption("Chibi-TTS", speech.ProviderChibi).
			WithDescription(m.ProviderChibiDesc).
			WithEmoji(emojis.ComponentEmoji(appemoji.EmojiChibi, "✨")).
			WithDefault(current == speech.ProviderChibi),
	}
}

func ProviderBadge(provider string, emojis *appemoji.Registry) string {
	switch provider {
	case speech.ProviderVoicevox:
		return emojis.Markdown(appemoji.EmojiVoicevox, "🗣️") + " VOICEVOX"
	case speech.ProviderChibi:
		return emojis.Markdown(appemoji.EmojiChibi, "✨") + " Chibi-TTS"
	default:
		return emojis.Markdown(appemoji.EmojiOpenJTalk, "🌊") + " Open JTalk"
	}
}

func FormatBoolOnOff(loc i18n.Locale, v bool) string {
	m := i18n.Catalog(loc)
	if v {
		return m.BoolOn
	}
	return m.BoolOff
}

func FormatMemberDictLabel(loc i18n.Locale, allow bool) string {
	m := i18n.Catalog(loc)
	if allow {
		return m.MemberDictAllowed
	}
	return m.MemberDictAdminsOnly
}

func FormatVoiceSourceLabel(loc i18n.Locale, source string) string {
	m := i18n.Catalog(loc)
	switch source {
	case "guild_override":
		return m.VoiceSourceGuild
	case "global_pref":
		return m.VoiceSourceGlobal
	case "guild_auto_assigned":
		return m.VoiceSourceAutoFixed
	case "guild_auto_pending":
		return m.VoiceSourceAutoPending
	case "guild_default_auto":
		return m.VoiceSourceDefaultAuto
	default:
		return m.VoiceSourceDefault
	}
}

func FormatGuildLocaleLabel(loc i18n.Locale, setting string) string {
	m := i18n.Catalog(loc)
	switch i18n.NormalizeGuildLocaleSetting(setting) {
	case string(i18n.LocaleJA):
		return m.GuildLocaleJALabel
	case string(i18n.LocaleEN):
		return m.GuildLocaleENLabel
	default:
		return m.GuildLocaleAutoLabel
	}
}

func FormatChangelogCategory(loc i18n.Locale, category string) (emoji string, label string) {
	m := i18n.Catalog(loc)
	switch category {
	case store.ChangelogCategoryImprovement:
		return "⚡", m.ChangelogCatImprovement
	case store.ChangelogCategoryFix:
		return "🛠️", m.ChangelogCatFix
	case store.ChangelogCategoryAnnouncement:
		return "📢", m.ChangelogCatAnnouncement
	default:
		return "✨", m.ChangelogCatFeature
	}
}

// BuildVoicevoxSpeakerSelectOptions returns up to 25 speaker options, keeping currentSpeaker visible.
func BuildVoicevoxSpeakerSelectOptions(loc i18n.Locale, groups []speech.SpeakerGroup, currentStyle *speech.Style) (opts []discord.StringSelectMenuOption, currentSpeaker string, totalSpeakers int) {
	m := i18n.Catalog(loc)
	totalSpeakers = len(groups)
	if currentStyle != nil {
		currentSpeaker = currentStyle.SpeakerName
		if currentSpeaker == "" {
			currentSpeaker = currentStyle.DisplayName()
		}
	}
	if totalSpeakers == 0 {
		return nil, currentSpeaker, 0
	}

	selected := CapOptionsWithCurrent(groups, 25, func(g speech.SpeakerGroup) bool {
		return currentSpeaker != "" && g.SpeakerName == currentSpeaker
	})
	if currentSpeaker == "" && len(selected) > 0 {
		currentSpeaker = selected[0].SpeakerName
	}

	opts = make([]discord.StringSelectMenuOption, 0, len(selected))
	for _, g := range selected {
		pref := g.PreferredStyle()
		styleCountDesc := m.VoiceStyleCountOneDesc
		if len(g.Styles) != 1 {
			styleCountDesc = fmt.Sprintf(m.VoiceStyleCountDescFmt, len(g.Styles))
		}
		opts = append(opts, discord.NewStringSelectMenuOption(ClampChoiceName(g.SpeakerName), strconv.Itoa(pref.ID)).
			WithDescription(styleCountDesc).
			WithDefault(g.SpeakerName == currentSpeaker))
	}
	return opts, currentSpeaker, totalSpeakers
}

// BuildVoicevoxStyleSelectOptions returns up to 25 style options for a speaker, keeping currentStyleID visible.
func BuildVoicevoxStyleSelectOptions(loc i18n.Locale, styles []speech.Style, currentStyle *speech.Style, currentStyleID int) []discord.StringSelectMenuOption {
	m := i18n.Catalog(loc)
	if len(styles) == 0 {
		if currentStyle != nil {
			styles = []speech.Style{*currentStyle}
		} else {
			return nil
		}
	}
	selected := CapOptionsWithCurrent(styles, 25, func(st speech.Style) bool {
		return st.ID == currentStyleID
	})
	opts := make([]discord.StringSelectMenuOption, 0, len(selected))
	for _, st := range selected {
		name := st.StyleName
		if name == "" {
			name = st.DisplayName()
		}
		opts = append(opts, discord.NewStringSelectMenuOption(ClampChoiceName(name), strconv.Itoa(st.ID)).
			WithDescription(fmt.Sprintf(m.VoiceStyleIDDescFmt, st.ID)).
			WithDefault(st.ID == currentStyleID))
	}
	return opts
}

// BuildVoiceSelectOptions builds select menu options for Open JTalk or Chibi-TTS voices.
func BuildVoiceSelectOptions(provider, currentVoiceID string) []discord.StringSelectMenuOption {
	if provider == speech.ProviderChibi {
		voices := speech.ChibiVoices()
		opts := make([]discord.StringSelectMenuOption, 0, len(voices))
		for _, v := range voices {
			opts = append(opts, discord.NewStringSelectMenuOption(ClampChoiceName(v.Name), v.ID).WithDefault(v.ID == currentVoiceID))
		}
		return opts
	}
	voices := speech.OpenJTalkVoices()
	opts := make([]discord.StringSelectMenuOption, 0, len(voices))
	for _, v := range voices {
		opts = append(opts, discord.NewStringSelectMenuOption(ClampChoiceName(v.Name), v.ID).WithDefault(v.ID == currentVoiceID))
	}
	return opts
}
