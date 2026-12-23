package ui

const (
	AccentColor      = 0x22C55E
	MutedAccentColor = 0x64748B
	TelemetryAccent  = 0x3B82F6
	DictPageSize     = 8

	TelemetryWindowCurrent = "current"
	TelemetryWindow24h     = "24h"
	TelemetryWindow7d      = "7d"

	CustomIDJoinSkip         = "voicett:join:skip"
	CustomIDJoinSkipAll      = "voicett:join:skip_all"
	CustomIDJoinLeave        = "voicett:join:leave"
	CustomIDJoinOpenVoice    = "voicett:join:open_voice"
	CustomIDJoinOpenDict     = "voicett:join:open_dict"
	CustomIDJoinOpenSettings = "voicett:join:open_settings"
	CustomIDJoinOpenHelp     = "voicett:join:open_help"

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

	CustomIDTelemetryWindowCurrent = "voicett:telemetry:win:current"
	CustomIDTelemetryWindow24h     = "voicett:telemetry:win:24h"
	CustomIDTelemetryWindow7d      = "voicett:telemetry:win:7d"
	CustomIDTelemetryRefreshPrefix = "voicett:telemetry:refresh:"

	CustomIDModalVoiceEdit        = "voicett:modal:voice_edit"
	CustomIDModalSettingsEdit     = "voicett:modal:settings_edit"
	CustomIDModalDictAddPrefix    = "voicett:modal:dict_add:"
	CustomIDModalDictRemovePrefix = "voicett:modal:dict_remove:"
)

// GuildSettingsView carries guild VoiceTT settings for pure card/modal rendering.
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
}

// DictEntryView carries a dictionary rule for pure list rendering.
type DictEntryView struct {
	EntryID     int64
	Pattern     string
	IsRegex     bool
	Replacement string
	Priority    int
}
