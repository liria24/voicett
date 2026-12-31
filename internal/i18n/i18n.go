package i18n

import (
	"strings"

	"github.com/disgoorg/disgo/discord"
)

// Locale identifies a supported user-facing Discord UI language.
type Locale string

const (
	// LocaleJA is the primary default and fallback locale for voicett.
	LocaleJA Locale = "ja"
	// LocaleEN is the optional English locale for English-configured users and servers.
	LocaleEN Locale = "en"
)

// GuildLocaleAuto represents automatic server language resolution (Japanese default).
const GuildLocaleAuto = ""

// IsEnglishDiscordLocale reports whether a Discord locale code is an English variant.
func IsEnglishDiscordLocale(loc discord.Locale) bool {
	switch loc {
	case discord.LocaleEnglishUS, discord.LocaleEnglishGB:
		return true
	default:
		lower := strings.ToLower(strings.TrimSpace(string(loc)))
		return lower == "en" || strings.HasPrefix(lower, "en-")
	}
}

// IsJapaneseDiscordLocale reports whether a Discord locale code is Japanese.
func IsJapaneseDiscordLocale(loc discord.Locale) bool {
	if loc == discord.LocaleJapanese {
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(string(loc)))
	return lower == "ja" || strings.HasPrefix(lower, "ja-")
}

// NormalizeGuildLocaleSetting normalizes a persisted guild_settings.locale value.
// Returns "" (auto), "ja", or "en".
func NormalizeGuildLocaleSetting(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "ja", "ja-jp":
		return string(LocaleJA)
	case "en", "en-us", "en-gb":
		return string(LocaleEN)
	default:
		return GuildLocaleAuto
	}
}

// ParseGuildLocaleSetting validates user input for the /settings language option.
func ParseGuildLocaleSetting(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto":
		return GuildLocaleAuto, true
	case "ja", "ja-jp":
		return string(LocaleJA), true
	case "en", "en-us", "en-gb":
		return string(LocaleEN), true
	default:
		return "", false
	}
}

// ResolveUserLocale resolves the locale for Ephemeral (user-private) Discord interactions.
// English Discord clients receive English; all other locales default to Japanese.
func ResolveUserLocale(userLocale discord.Locale) Locale {
	if IsEnglishDiscordLocale(userLocale) {
		return LocaleEN
	}
	return LocaleJA
}

// ResolveGuildLocale resolves the locale for Public (guild-shared) Discord messages such as /join.
// Priority:
//  1. Explicit guild setting ("ja" or "en") always wins.
//  2. Auto (""): defaults to Japanese so Japanese servers with Discord's default en-US guild
//     locale never accidentally switch to English. Switches to English only when the invoking
//     user uses English AND the server's Discord locale is not Japanese.
func ResolveGuildLocale(guildSetting string, guildLocale *discord.Locale, userLocale discord.Locale) Locale {
	switch NormalizeGuildLocaleSetting(guildSetting) {
	case string(LocaleJA):
		return LocaleJA
	case string(LocaleEN):
		return LocaleEN
	}
	if IsEnglishDiscordLocale(userLocale) && (guildLocale == nil || !IsJapaneseDiscordLocale(*guildLocale)) {
		return LocaleEN
	}
	return LocaleJA
}

// Messages holds all user-facing Discord strings for a single Locale.
// All fields are immutable after package init so lookups are zero-allocation and race-free.
type Messages struct {
	Locale Locale

	// Shared errors & permissions
	ErrGuildOnly         string
	ErrAccessRestricted  string
	ErrManageRequired    string
	ErrDictPerm          string
	ErrDictRegexPerm     string
	ErrGenericLoad       string
	ErrGenericSave       string
	ErrGenericDelete     string
	ErrGenericList       string
	ErrNotConnected      string
	ErrVCControlRequired string
	ErrInvalidProvider   string
	ErrInvalidLanguage   string
	ErrUnsupportedSubcmd string

	// Auto bio
	AutoBio string

	// /join, /leave, /skip
	JoinNeedVC          string
	JoinNoStageVC       string
	JoinNoStageText     string
	JoinStartFailed     string
	JoinOpenFailTitle   string
	JoinOpenFailBodyFmt string // (vcID)
	LeaveSuccess        string
	SkipCurrentSuccess  string
	SkipAllSuccess      string

	// Join / Disconnected panels
	JoinPanelTitle          string
	JoinPanelVCOnlyNote     string
	JoinPanelBodyFmt        string // (vcID, textChID, vcOnlyNote, vol, speed)
	JoinBtnVoice            string
	JoinBtnSkip             string
	JoinBtnLeave            string
	JoinMenuGroupPlayback   string
	JoinMenuSkipAll         string
	JoinMenuSkipAllDesc     string
	JoinMenuGroupServer     string
	JoinMenuDict            string
	JoinMenuDictDesc        string
	JoinMenuSettings        string
	JoinMenuSettingsDesc    string
	JoinMenuGroupOther      string
	JoinMenuChangelog       string
	JoinMenuChangelogDesc   string
	JoinMenuHelp            string
	JoinMenuHelpDesc        string
	DisconnectedTitle       string
	DisconnectedDescription string

	// Changelog Discord UI
	ChangelogCollapsibleLabelOne    string
	ChangelogCollapsibleLabelFmt    string // (count)
	ChangelogCollapsibleDescMoreFmt string // (headline, moreCount)
	ChangelogOverflowOne            string
	ChangelogOverflowFmt            string // (count)
	ChangelogBtnHistory             string
	ChangelogBtnWeb                 string
	ChangelogTranslateBtn           string
	ChangelogTranslateFallbackNote  string
	ChangelogTranslateNotFound      string
	ChangelogReviewDenied           string
	ChangelogReviewNotDraft         string
	ChangelogReviewCancelled        string
	ChangelogCardTitle              string
	ChangelogCardPageFmt            string // (total, page, totalPages)
	ChangelogCardEmpty              string
	ChangelogCatFeature             string
	ChangelogCatImprovement         string
	ChangelogCatFix                 string
	ChangelogCatAnnouncement        string
	ChangelogDateLayout             string
	ChangelogPagePrev               string
	ChangelogPageNext               string
	ChangelogFallbackJaSuffix       string

	// /help card
	HelpTitle           string
	HelpIntro           string
	HelpSecBasic        string
	HelpSecBasicBody    string
	HelpSecVoice        string
	HelpSecVoiceBody    string
	HelpSecDictSettings string
	HelpSecDictBody     string
	HelpSecRules        string
	HelpSecRulesBody    string
	HelpSecLicenses     string
	HelpSecLicensesBody string
	HelpLinkTerms       string
	HelpLinkPrivacy     string

	// /voice card, modal, responses
	VoiceCardTitle           string
	VoiceAutoAssignedSuffix  string
	VoiceSummaryFmt          string // (sourceLabel, providerBadge, voiceDisplay, speed, vol)
	VoiceDetailPitchFmt      string // (normPitch)
	VoiceDetailAlphaFmt      string // (alphaText)
	VoiceDetailAlphaDefault  string
	VoiceDetailPriority      string
	VoiceDetailCollapsible   string
	VoiceSelectProviderPH    string
	VoiceSelectSpeakerPH     string
	VoiceSelectVoicePH       string
	VoiceSelectStylePH       string
	VoiceOverflowSpeakersFmt string // (command)
	VoiceBtnEdit             string
	VoiceBtnReroll           string
	VoiceMenuGroupProvider   string
	VoiceMenuToggleFmt       string // (providerName)
	VoiceMenuToggleDesc      string
	VoiceMenuGroupReset      string
	VoiceMenuResetGuild      string
	VoiceMenuResetGuildDesc  string
	VoiceMenuResetGlobal     string
	VoiceMenuResetGlobalDesc string
	VoiceMenuResetAll        string
	VoiceMenuResetAllDesc    string
	VoiceModalTitle          string
	VoiceModalProviderLabel  string
	VoiceModalVoiceLabel     string
	VoiceModalVoiceDesc      string
	VoiceModalVoiceKeepPH    string
	VoiceModalSpeedLabel     string
	VoiceModalSpeedPH        string
	VoiceModalSpeedDesc      string
	VoiceModalPitchLabel     string
	VoiceModalPitchPH        string
	VoiceModalPitchDesc      string
	VoiceModalScopeLabel     string
	VoiceScopeGlobal         string
	VoiceScopeGuild          string
	VoiceNoticeProviderFmt   string // (providerName, scopeLabel)
	VoiceNoticeVoiceFmt      string // (voiceLabel, scopeLabel)
	VoiceNoticeSavedFmt      string // (scopeLabel)
	VoiceNoticeClearWarn     string
	VoiceNoticePatchedFmt    string // (scopeLabel, parts)
	VoicePartVoiceFmt        string // (label, providerName)
	VoicePartSpeedFmt        string // (speed)
	VoiceResetGuildNone      string
	VoiceResetGuildDone      string
	VoiceResetGlobalNone     string
	VoiceResetGlobalDone     string
	VoiceResetAllNone        string
	VoiceResetAllDone        string
	VoiceErrSpeedRangeFmt    string // (min, max)
	VoiceErrPitchRangeFmt    string // (min, max)
	VoiceErrPitchFinite      string
	VoiceErrTimbreFinite     string
	VoiceErrTimbreOJTOnlyFmt string // (providerName)
	VoiceErrVVStyleNotFound  string // (id)
	VoiceErrVVStyleInvalid   string // (raw)
	VoiceErrChibiInvalid     string // (raw)
	VoiceErrOJTInvalid       string // (raw)
	VoiceErrInputEmpty       string
	VoiceErrNotFoundFmt      string // (raw)
	VoiceStyleFallbackFmt    string // (styleID)
	VoiceStyleCountOneDesc   string
	VoiceStyleCountDescFmt   string // (count)
	VoiceStyleIDDescFmt      string // (id)

	// Provider options & labels
	ProviderVVDesc         string
	ProviderOJTDesc        string
	ProviderChibiDesc      string
	BoolOn                 string
	BoolOff                string
	MemberDictAllowed      string
	MemberDictAdminsOnly   string
	VoiceSourceGuild       string
	VoiceSourceGlobal      string
	VoiceSourceAutoFixed   string
	VoiceSourceAutoPending string
	VoiceSourceDefaultAuto string
	VoiceSourceDefault     string
	GuildLocaleAutoLabel   string
	GuildLocaleJALabel     string
	GuildLocaleENLabel     string

	// /settings card, modal, responses
	SettingsCardTitle         string
	SettingsSummaryFmt        string // (providerBadge, voiceLabel, speed, vol, autoAssign, autoRead, vcOnly, memberDict, langLabel)
	SettingsSelectProviderPH  string
	SettingsSelectSpeakerPH   string
	SettingsSelectVoicePH     string
	SettingsSelectStylePH     string
	SettingsBtnEdit           string
	SettingsMenuGroupDisplay  string
	SettingsMenuProfile       string
	SettingsMenuProfileDesc   string
	SettingsManageHint        string
	SettingsModalTitle        string
	SettingsModalProviderLbl  string
	SettingsModalVoiceLbl     string
	SettingsModalSpeedLbl     string
	SettingsModalSpeedPH      string
	SettingsModalSpeedDesc    string
	SettingsModalVolumeLbl    string
	SettingsModalVolumePH     string
	SettingsModalVolumeDesc   string
	SettingsModalOptionsLbl   string
	SettingsOptAutoAssign     string
	SettingsOptAutoAssignDesc string
	SettingsOptAutoRead       string
	SettingsOptAutoReadDesc   string
	SettingsOptVCOnly         string
	SettingsOptVCOnlyDesc     string
	SettingsOptMemberDict     string
	SettingsOptMemberDictDesc string
	SettingsNoticeUpdated     string
	SettingsNoticeProviderFmt string // (providerName)
	SettingsNoticeVoiceFmt    string // (voiceLabel)
	SettingsErrProvider       string
	SettingsErrSpeedRangeFmt  string // (min, max)
	SettingsErrVolumeRangeFmt string // (min, max)

	// /dict card, modals, responses
	DictCardTitle             string
	DictCardHeaderStatsFmt    string // (count, max, page, totalPages)
	DictCardEmpty             string
	DictKindWord              string
	DictKindRegex             string
	DictEntryLineFmt          string // (id, kind, priority, pattern, replacement)
	DictBtnPrev               string
	DictBtnNext               string
	DictBtnAddRule            string
	DictBtnAddWord            string
	DictBtnRefresh            string
	DictMenuGroupOps          string
	DictMenuRemoveRule        string
	DictMenuRemoveRuleDesc    string
	DictMenuRemoveWord        string
	DictMenuRemoveWordDesc    string
	DictMenuRefresh           string
	DictMenuRefreshDesc       string
	DictRulesCollapsible      string
	DictRulesBase             string
	DictRulesMemberAllowed    string
	DictRulesAdminOnly        string
	DictModalAddRuleTitle     string
	DictModalAddWordTitle     string
	DictModalWordLabel        string
	DictModalWordRegexLabel   string
	DictModalMaxCharsFmt      string // (max)
	DictModalReadingLabel     string
	DictModalReadingDescFmt   string // (max)
	DictModalPriorityLabel    string
	DictModalPriorityPH       string
	DictModalPriorityDesc     string
	DictModalRegexLabel       string
	DictModalRegexDesc        string
	DictModalRemoveTitle      string
	DictModalRemoveLabel      string
	DictModalRemovePH         string
	DictModalRemoveDesc       string
	DictNoticeRefreshed       string
	DictNoticeAddedCmdFmt     string // (id, pattern, replacement)
	DictNoticeAddedModalFmt   string // (id, kind, pattern, replacement)
	DictNoticeRemovedFmt      string // (id, pattern, replacement)
	DictErrPriorityRange      string
	DictErrTargetEmpty        string
	DictErrNotFoundFmt        string // (raw)
	DictErrLimitFmt           string // (max)
	DictErrPatternEmpty       string
	DictErrPatternTooLongFmt  string // (max)
	DictErrReplacementLongFmt string // (max)
	DictErrRegexEmptyMatch    string
	DictErrRegexInvalid       string
	DictAutocompleteRegexTag  string

	// /feedback modal & responses
	FeedbackModalTitle     string
	FeedbackCategoryLabel  string
	FeedbackCatBug         string
	FeedbackCatBugDesc     string
	FeedbackCatFeature     string
	FeedbackCatFeatureDesc string
	FeedbackCatOther       string
	FeedbackCatOtherDesc   string
	FeedbackMessageLabel   string
	FeedbackMessagePH      string
	FeedbackMessageDescFmt string // (max)
	FeedbackErrSendFailed  string
	FeedbackErrMinLenFmt   string // (min)
	FeedbackErrMaxLenFmt   string // (max)
	FeedbackErrCooldownFmt string // (secs)
	FeedbackSuccess        string

	// /profile card, modal, responses
	ProfileManageDenied       string
	ProfileCardTitle          string
	ProfileCardDescFmt        string // (botName)
	ProfileCardPreviewDefault string
	ProfileCardPreviewLabel   string
	ProfileBtnEdit            string
	ProfileBtnAutoBio         string
	ProfileMenuGroupReset     string
	ProfileMenuReset          string
	ProfileMenuResetDesc      string
	ProfileModalTitle         string
	ProfileModalNickLabel     string
	ProfileModalNickPH        string
	ProfileModalNickDesc      string
	ProfileModalBioLabel      string
	ProfileModalBioPH         string
	ProfileModalBioDesc       string
	ProfileModalAvatarLabel   string
	ProfileModalBannerLabel   string
	ProfileModalImageDesc     string
	ProfilePartNick           string
	ProfilePartBio            string
	ProfilePartAvatar         string
	ProfilePartBanner         string
	ProfileListSep            string
	ProfileLabelAvatar        string
	ProfileLabelBanner        string
	ProfileErrNickPerm        string
	ProfileErrNotReady        string
	ProfileErrNoChanges       string
	ProfileErrNickLen         string
	ProfileErrBioLen          string
	ProfileErrImageSize       string
	ProfileErrAttachNoURL     string
	ProfileErrAttachBadURL    string
	ProfileErrTooManyRedir    string
	ProfileErrImageReqCreate  string
	ProfileErrImageDownload   string
	ProfileErrImageFetch      string
	ProfileErrImageRead       string
	ProfileErrImageEmpty      string
	ProfileErrImageFormat     string
	ProfileErrURLNotAllowed   string
	ProfileErrHostNotAllowed  string
	ProfileErrUpdateFailed    string
	ProfileErrResetFailed     string
	ProfileErrBannerFetchFmt  string // (parts, errMsg)
	ProfileErrBannerUpdateFmt string // (parts)
	ProfileNoticeUpdatedFmt   string // (parts)
	ProfileNoticePartialFmt   string // (parts, nickPerm)
	ProfileNoticeResetDone    string
	ProfileNoticeResetPartial string

	// Changelog review publish result card (official review channel)
	ChangelogReviewSkipTitle          string
	ChangelogReviewFailTitle          string
	ChangelogReviewFailBody           string
	ChangelogReviewPublishedTitle     string
	ChangelogReviewSummaryHeaderFmt   string // (version, title)
	ChangelogReviewSummaryAnnounced   string
	ChangelogReviewSummaryCrossposted string
	ChangelogReviewSummaryAnnWarnFmt  string // (warn)
	ChangelogReviewSummaryWebOK       string
	ChangelogReviewSummaryReleaseFmt  string // (url)
	ChangelogReviewSummaryWebWarnFmt  string // (warn)
	ChangelogReviewSummaryPageFmt     string // (url)

	// Voice validation & reroll notices
	VoiceErrPitchRangeVVFmt    string // (min, max, got)
	VoiceErrPitchRangeChibiFmt string // (min, max, got)
	VoiceErrPitchRangeOJTFmt   string // (min, max, got)
	VoiceErrTimbreRangeOJTFmt  string // (min, max, got)
	VoiceRerollNone            string
	VoiceRerollSuccessFmt      string // (emoji, label)
}

// Catalog returns the immutable message catalog for loc (defaulting to Japanese).
func Catalog(loc Locale) *Messages {
	if loc == LocaleEN {
		return &messagesEN
	}
	return &messagesJA
}
