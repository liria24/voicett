package ui

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

func TestClampChoiceNameAndCapOptionsWithCurrent(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("あ", 150)
	clamped := ClampChoiceName(long)
	if n := utf8.RuneCountInString(clamped); n != 100 {
		t.Fatalf("expected 100 runes, got %d", n)
	}

	items := make([]int, 30)
	for i := range items {
		items[i] = i
	}
	capped := CapOptionsWithCurrent(items, 25, func(v int) bool { return v == 29 })
	if len(capped) != 25 || capped[0] != 29 {
		t.Fatalf("expected len=25 with current item 29 prepended, got len=%d first=%d", len(capped), capped[0])
	}
}

func TestOptionBuildersAndFormattingHelpers(t *testing.T) {
	t.Parallel()

	if FormatProviderName(speech.ProviderVoicevox) != "VOICEVOX" ||
		FormatProviderName(speech.ProviderChibi) != "Chibi-TTS" ||
		FormatProviderName(speech.ProviderOpenJTalk) != "Open JTalk" {
		t.Fatal("unexpected FormatProviderName mapping")
	}
	if NextProvider(speech.ProviderOpenJTalk) != speech.ProviderChibi ||
		NextProvider(speech.ProviderChibi) != speech.ProviderVoicevox ||
		NextProvider(speech.ProviderVoicevox) != speech.ProviderOpenJTalk {
		t.Fatal("unexpected NextProvider cycle")
	}
	if !strings.Contains(ProviderBadge(speech.ProviderChibi, nil), "Chibi-TTS") ||
		!strings.Contains(ProviderBadge(speech.ProviderVoicevox, nil), "VOICEVOX") ||
		!strings.Contains(ProviderBadge(speech.ProviderOpenJTalk, nil), "Open JTalk") {
		t.Fatal("unexpected ProviderBadge output")
	}

	for _, loc := range []i18n.Locale{i18n.LocaleJA, i18n.LocaleEN} {
		if FormatBoolOnOff(loc, true) == FormatBoolOnOff(loc, false) {
			t.Fatalf("locale %s FormatBoolOnOff true/false collided", loc)
		}
		if FormatMemberDictLabel(loc, true) == FormatMemberDictLabel(loc, false) {
			t.Fatalf("locale %s FormatMemberDictLabel collided", loc)
		}
		for _, src := range []string{"guild_override", "global_pref", "guild_auto_assigned", "guild_auto_pending", "guild_default_auto", "other"} {
			if FormatVoiceSourceLabel(loc, src) == "" {
				t.Fatalf("locale %s empty voice source label for %s", loc, src)
			}
		}
		for _, setting := range []string{"", "ja", "en"} {
			if FormatGuildLocaleLabel(loc, setting) == "" {
				t.Fatalf("locale %s empty guild locale label for %q", loc, setting)
			}
		}
		for _, cat := range []string{store.ChangelogCategoryFeature, store.ChangelogCategoryImprovement, store.ChangelogCategoryFix, store.ChangelogCategoryAnnouncement} {
			emoji, lbl := FormatChangelogCategory(loc, cat)
			if emoji == "" || lbl == "" {
				t.Fatalf("locale %s empty changelog category %q", loc, cat)
			}
		}
	}

	provOptsJA := BuildProviderSelectOptions(i18n.LocaleJA, speech.ProviderVoicevox, nil)
	var sawVVDefault, sawOJTDefault bool
	for _, opt := range provOptsJA {
		if opt.Value == speech.ProviderVoicevox && strings.Contains(opt.Description, "既定") {
			sawVVDefault = true
		}
		if opt.Value == speech.ProviderOpenJTalk && strings.Contains(opt.Description, "既定") {
			sawOJTDefault = true
		}
	}
	if !sawVVDefault || sawOJTDefault {
		t.Fatalf("expected （既定） on VOICEVOX only, got %+v", provOptsJA)
	}

	groups := make([]speech.SpeakerGroup, 30)
	for i := range groups {
		groups[i] = speech.SpeakerGroup{
			SpeakerName: fmt.Sprintf("Speaker-%02d", i),
			Styles:      []speech.Style{{ID: i * 10, SpeakerName: fmt.Sprintf("Speaker-%02d", i), StyleName: "ノーマル"}},
		}
	}
	curStyle := &speech.Style{ID: 280, SpeakerName: "Speaker-28", StyleName: "ノーマル"}
	opts, curSpeaker, total := BuildVoicevoxSpeakerSelectOptions(i18n.LocaleJA, groups, curStyle)
	if total != 30 || curSpeaker != "Speaker-28" || len(opts) != 25 || opts[0].Label != "Speaker-28" || !opts[0].Default {
		t.Fatalf("unexpected speaker options: total=%d cur=%q len=%d first=%+v", total, curSpeaker, len(opts), opts[0])
	}
	if emptyOpts, _, emptyTotal := BuildVoicevoxSpeakerSelectOptions(i18n.LocaleEN, nil, nil); emptyOpts != nil || emptyTotal != 0 {
		t.Fatalf("expected nil options for empty groups, got %v %d", emptyOpts, emptyTotal)
	}

	styles := make([]speech.Style, 28)
	for i := range styles {
		styles[i] = speech.Style{ID: i, SpeakerName: "S", StyleName: fmt.Sprintf("Style-%02d", i)}
	}
	styleOpts := BuildVoicevoxStyleSelectOptions(i18n.LocaleEN, styles, &styles[27], 27)
	if len(styleOpts) != 25 || styleOpts[0].Value != "27" || !styleOpts[0].Default {
		t.Fatalf("unexpected style options: len=%d first=%+v", len(styleOpts), styleOpts[0])
	}
	fallbackOpts := BuildVoicevoxStyleSelectOptions(i18n.LocaleJA, nil, &styles[3], 3)
	if len(fallbackOpts) != 1 || fallbackOpts[0].Value != "3" {
		t.Fatalf("expected fallback single style option, got %+v", fallbackOpts)
	}
	if BuildVoicevoxStyleSelectOptions(i18n.LocaleJA, nil, nil, 0) != nil {
		t.Fatal("expected nil style options when both styles and currentStyle are empty")
	}

	if chibiOpts := BuildVoiceSelectOptions(speech.ProviderChibi, "yamato"); len(chibiOpts) != len(speech.ChibiVoices()) {
		t.Fatalf("chibi options len = %d", len(chibiOpts))
	}
}
