package ui

import "time"

const (
	AccentColor        = 0x22C55E
	UpdateAccentColor  = 0x0EA5E9
	WarningAccentColor = 0xF59E0B
	DangerAccentColor  = 0xEF4444
	MutedAccentColor   = 0x64748B
	DictPageSize       = 8
	ChangelogPageSize  = 5

	// JoinChangelogMaxItems caps how many unread updates are shown inline in the /join panel.
	JoinChangelogMaxItems = 3

	CustomIDJoinSkip            = "voicett:join:skip"
	CustomIDJoinSkipAll         = "voicett:join:skip_all"
	CustomIDJoinLeave           = "voicett:join:leave"
	CustomIDJoinOpenVoice       = "voicett:join:open_voice"
	CustomIDJoinOpenDict        = "voicett:join:open_dict"
	CustomIDJoinOpenSettings    = "voicett:join:open_settings"
	CustomIDJoinOpenChangelog   = "voicett:join:open_changelog"
	CustomIDJoinNoticeChangelog = "voicett:join:notice_changelog"
	CustomIDJoinOpenHelp        = "voicett:join:open_help"

	CustomIDChangelogPagePrefix           = "voicett:changelog:page:"
	CustomIDChangelogTranslatePrefix      = "voicett:changelog:translate:"
	CustomIDChangelogReviewPublishPrefix  = "voicett:changelog:review_publish:"
	CustomIDChangelogConfirmPublishPrefix = "voicett:changelog:confirm_publish:"
	CustomIDChangelogCancelPublishPrefix  = "voicett:changelog:cancel_publish:"

	CustomIDVoiceSelect         = "voicett:voice:select"
	CustomIDVoiceSelectSpeaker  = "voicett:voice:select_speaker"
	CustomIDVoiceSelectProvider = "voicett:voice:select_provider"
	CustomIDVoiceEdit           = "voicett:voice:edit"
	CustomIDVoiceReroll         = "voicett:voice:reroll"
	CustomIDVoiceToggleProvider = "voicett:voice:toggle_provider"
	CustomIDVoiceResetGuild     = "voicett:voice:reset:guild"
	CustomIDVoiceResetGlobal    = "voicett:voice:reset:global"
	CustomIDVoiceResetAll       = "voicett:voice:reset:all"

	CustomIDDictPagePrefix    = "voicett:dict:page:"
	CustomIDDictAddPrefix     = "voicett:dict:add:"
	CustomIDDictRemovePrefix  = "voicett:dict:remove:"
	CustomIDDictRefreshPrefix = "voicett:dict:refresh:"

	CustomIDSettingsSelectVoice    = "voicett:settings:select_voice"
	CustomIDSettingsSelectSpeaker  = "voicett:settings:select_speaker"
	CustomIDSettingsSelectProvider = "voicett:settings:select_provider"
	CustomIDSettingsEdit           = "voicett:settings:edit"
	CustomIDSettingsToggleProvider = "voicett:settings:toggle_provider"
	CustomIDSettingsOpenProfile    = "voicett:settings:open_profile"

	CustomIDModalVoiceEdit        = "voicett:modal:voice_edit"
	CustomIDModalSettingsEdit     = "voicett:modal:settings_edit"
	CustomIDModalDictAddPrefix    = "voicett:modal:dict_add:"
	CustomIDModalDictRemovePrefix = "voicett:modal:dict_remove:"
	CustomIDModalFeedback         = "voicett:modal:feedback"
)

// GuildSettingsView carries guild voicett settings for pure card/modal rendering.
type GuildSettingsView struct {
	DefaultProvider     string
	DefaultVoiceID      string
	AutoAssignVoice     bool
	StyleID             int
	SpeedScale          float64
	VolumePercent       int
	AutoReadTextInVoice bool
	ReadVCMembersOnly   bool
	AllowMemberDict     bool
	Locale              string
}

// DictEntryView carries a dictionary rule for pure list rendering.
type DictEntryView struct {
	EntryID     int64
	Pattern     string
	IsRegex     bool
	Replacement string
	Priority    int
}

// ChangelogEntryView carries a localized published changelog entry for pure Discord rendering.
type ChangelogEntryView struct {
	Slug         string
	Version      string
	Categories   []string
	Title        string
	Lead         string
	FallbackToJA bool
	PublishedAt  time.Time
}

// PrimaryCategory returns the entry's first category or "feature".
func (v ChangelogEntryView) PrimaryCategory() string {
	if len(v.Categories) > 0 && v.Categories[0] != "" {
		return v.Categories[0]
	}
	return "feature"
}

// JoinChangelogNotice carries unread release notes attached to the /join control panel.
type JoinChangelogNotice struct {
	Entries       []ChangelogEntryView
	OverflowCount int
	ChangelogURL  string
}
