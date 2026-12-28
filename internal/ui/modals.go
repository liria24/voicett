package ui

import (
	"fmt"
	"strconv"

	"github.com/disgoorg/disgo/discord"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

func providerRadioLabel(label, current string) discord.LabelComponent {
	return discord.NewLabel(
		label,
		discord.NewRadioGroup(
			"provider",
			discord.NewRadioGroupOption(speech.ProviderVoicevox, "VOICEVOX").WithDefault(current == speech.ProviderVoicevox || (current != speech.ProviderOpenJTalk && current != speech.ProviderChibi)),
			discord.NewRadioGroupOption(speech.ProviderOpenJTalk, "Open JTalk").WithDefault(current == speech.ProviderOpenJTalk),
			discord.NewRadioGroupOption(speech.ProviderChibi, "Chibi-TTS").WithDefault(current == speech.ProviderChibi),
		).WithRequired(true),
	)
}

func optionalVoiceSelectLabel(label, description, placeholder string, voiceOptions []discord.StringSelectMenuOption) (discord.LabelComponent, bool) {
	if len(voiceOptions) == 0 {
		return discord.LabelComponent{}, false
	}
	opts := voiceOptions
	if len(opts) > 25 {
		opts = opts[:25]
	}
	lbl := discord.NewLabel(
		label,
		discord.NewStringSelectMenu("voice", placeholder, opts...).WithRequired(false),
	)
	if description != "" {
		lbl = lbl.WithDescription(description)
	}
	return lbl, true
}

func BuildVoiceEditModal(loc i18n.Locale, req speech.SynthesisRequest, currentScope string, voiceOptions []discord.StringSelectMenuOption) discord.ModalCreate {
	m := i18n.Catalog(loc)
	speedVal := fmt.Sprintf("%.2f", req.SpeedScale)
	normPitch := speech.NormalizePitchToScale(req.Provider, req.PitchScale)
	pitchVal := fmt.Sprintf("%.1f", normPitch)

	comps := []discord.LayoutComponent{providerRadioLabel(m.VoiceModalProviderLabel, req.Provider)}
	if lbl, ok := optionalVoiceSelectLabel(m.VoiceModalVoiceLabel, m.VoiceModalVoiceDesc, m.VoiceModalVoiceKeepPH, voiceOptions); ok {
		comps = append(comps, lbl)
	}
	comps = append(comps,
		discord.NewLabel(
			m.VoiceModalSpeedLabel,
			discord.NewShortTextInput("speed").WithRequired(true).WithValue(speedVal).WithPlaceholder(m.VoiceModalSpeedPH),
		).WithDescription(m.VoiceModalSpeedDesc),
		discord.NewLabel(
			m.VoiceModalPitchLabel,
			discord.NewShortTextInput("pitch").WithRequired(true).WithValue(pitchVal).WithPlaceholder(m.VoiceModalPitchPH),
		).WithDescription(m.VoiceModalPitchDesc),
		discord.NewLabel(
			m.VoiceModalScopeLabel,
			discord.NewRadioGroup(
				"scope",
				discord.NewRadioGroupOption("global", m.VoiceScopeGlobal).WithDefault(currentScope != "guild"),
				discord.NewRadioGroupOption("guild", m.VoiceScopeGuild).WithDefault(currentScope == "guild"),
			).WithRequired(true),
		),
	)

	return discord.NewModalCreate(CustomIDModalVoiceEdit, m.VoiceModalTitle, comps...)
}

func BuildSettingsEditModal(loc i18n.Locale, cfg store.GuildSettings, voiceOptions []discord.StringSelectMenuOption) discord.ModalCreate {
	m := i18n.Catalog(loc)
	comps := []discord.LayoutComponent{providerRadioLabel(m.SettingsModalProviderLbl, cfg.DefaultProvider)}
	if lbl, ok := optionalVoiceSelectLabel(m.SettingsModalVoiceLbl, "", m.VoiceModalVoiceKeepPH, voiceOptions); ok {
		comps = append(comps, lbl)
	}
	comps = append(comps,
		discord.NewLabel(
			m.SettingsModalSpeedLbl,
			discord.NewShortTextInput("speed").WithRequired(true).WithValue(fmt.Sprintf("%.2f", cfg.SpeedScale)).WithPlaceholder(m.SettingsModalSpeedPH),
		).WithDescription(m.SettingsModalSpeedDesc),
		discord.NewLabel(
			m.SettingsModalVolumeLbl,
			discord.NewShortTextInput("volume").WithRequired(true).WithValue(strconv.Itoa(cfg.VolumePercent)).WithPlaceholder(m.SettingsModalVolumePH),
		).WithDescription(m.SettingsModalVolumeDesc),
		discord.NewLabel(
			m.SettingsModalOptionsLbl,
			discord.NewCheckboxGroup(
				"options",
				discord.NewCheckboxGroupOption("auto_assign", m.SettingsOptAutoAssign).
					WithDescription(m.SettingsOptAutoAssignDesc).
					WithDefault(cfg.AutoAssignVoice),
				discord.NewCheckboxGroupOption("auto_read_tiv", m.SettingsOptAutoRead).
					WithDescription(m.SettingsOptAutoReadDesc).
					WithDefault(cfg.AutoReadTextInVoice),
				discord.NewCheckboxGroupOption("vc_members_only", m.SettingsOptVCOnly).
					WithDescription(m.SettingsOptVCOnlyDesc).
					WithDefault(cfg.ReadVCMembersOnly),
				discord.NewCheckboxGroupOption("allow_member_dict", m.SettingsOptMemberDict).
					WithDescription(m.SettingsOptMemberDictDesc).
					WithDefault(cfg.AllowMemberDict),
			).WithRequired(false),
		),
	)
	return discord.NewModalCreate(CustomIDModalSettingsEdit, m.SettingsModalTitle, comps...)
}

func BuildDictAddModal(loc i18n.Locale, page int, allowAdvanced bool) discord.ModalCreate {
	m := i18n.Catalog(loc)
	wordLabel := m.DictModalWordLabel
	if allowAdvanced {
		wordLabel = m.DictModalWordRegexLabel
	}
	comps := []discord.LayoutComponent{
		discord.NewLabel(
			wordLabel,
			discord.NewShortTextInput("pattern").WithRequired(true).WithMaxLength(speech.MaxDictPatternRunes),
		).WithDescription(fmt.Sprintf(m.DictModalMaxCharsFmt, speech.MaxDictPatternRunes)),
		discord.NewLabel(
			m.DictModalReadingLabel,
			discord.NewShortTextInput("replacement").WithRequired(true).WithMaxLength(speech.MaxDictReplacementRunes),
		).WithDescription(fmt.Sprintf(m.DictModalReadingDescFmt, speech.MaxDictReplacementRunes)),
	}
	if allowAdvanced {
		comps = append(comps,
			discord.NewLabel(
				m.DictModalPriorityLabel,
				discord.NewShortTextInput("priority").WithRequired(false).WithValue("100").WithPlaceholder(m.DictModalPriorityPH),
			).WithDescription(m.DictModalPriorityDesc),
			discord.NewLabel(
				m.DictModalRegexLabel,
				discord.NewCheckbox("is_regex").WithDefault(false),
			).WithDescription(m.DictModalRegexDesc),
		)
	}
	title := m.DictModalAddWordTitle
	if allowAdvanced {
		title = m.DictModalAddRuleTitle
	}
	return discord.NewModalCreate(fmt.Sprintf("%s%d", CustomIDModalDictAddPrefix, page), title, comps...)
}

func BuildDictRemoveModal(loc i18n.Locale, page int) discord.ModalCreate {
	m := i18n.Catalog(loc)
	return discord.NewModalCreate(
		fmt.Sprintf("%s%d", CustomIDModalDictRemovePrefix, page),
		m.DictModalRemoveTitle,
		discord.NewLabel(
			m.DictModalRemoveLabel,
			discord.NewShortTextInput("target").WithRequired(true).WithPlaceholder(m.DictModalRemovePH),
		).WithDescription(m.DictModalRemoveDesc),
	)
}

func BuildFeedbackModal(loc i18n.Locale) discord.ModalCreate {
	m := i18n.Catalog(loc)
	return discord.NewModalCreate(
		CustomIDModalFeedback,
		m.FeedbackModalTitle,
		discord.NewLabel(
			m.FeedbackCategoryLabel,
			discord.NewRadioGroup(
				"category",
				discord.NewRadioGroupOption(store.FeedbackCategoryBug, m.FeedbackCatBug).
					WithDescription(m.FeedbackCatBugDesc),
				discord.NewRadioGroupOption(store.FeedbackCategoryFeature, m.FeedbackCatFeature).
					WithDescription(m.FeedbackCatFeatureDesc).
					WithDefault(true),
				discord.NewRadioGroupOption(store.FeedbackCategoryOther, m.FeedbackCatOther).
					WithDescription(m.FeedbackCatOtherDesc),
			).WithRequired(true),
		),
		discord.NewLabel(
			m.FeedbackMessageLabel,
			discord.NewParagraphTextInput("message").
				WithRequired(true).
				WithMinLength(5).
				WithMaxLength(store.MaxFeedbackMessageRunes).
				WithPlaceholder(m.FeedbackMessagePH),
		).WithDescription(fmt.Sprintf(m.FeedbackMessageDescFmt, store.MaxFeedbackMessageRunes)),
	)
}
