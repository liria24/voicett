package ui

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
	"github.com/liria24/voicett/internal/testkit"
)

func TestCardsRespectDiscordV2LimitsAllLocales(t *testing.T) {
	t.Parallel()
	voiceOpts := BuildVoiceSelectOptions(speech.ProviderOpenJTalk, speech.DefaultOpenJTalkVoiceID)
	cfg := store.GuildSettings{
		DefaultProvider:     speech.ProviderOpenJTalk,
		DefaultVoiceID:      speech.DefaultOpenJTalkVoiceID,
		StyleID:             speech.DefaultStyleID,
		SpeedScale:          1.0,
		VolumePercent:       100,
		AutoReadTextInVoice: true,
		AllowMemberDict:     true,
		Locale:              "",
	}
	req := speech.SynthesisRequest{
		Provider:      speech.ProviderOpenJTalk,
		VoiceID:       speech.DefaultOpenJTalkVoiceID,
		SpeedScale:    1.0,
		VolumePercent: 100,
	}
	dictEntries := make([]store.DictEntry, 12)
	for i := range dictEntries {
		dictEntries[i] = store.DictEntry{EntryID: int64(i + 1), Pattern: fmt.Sprintf("w%d", i), Replacement: "よみ", Priority: 100}
	}
	pubAt := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	changelogEntries := []ChangelogEntryView{
		{Slug: "v1.3.0", Version: "v1.3.0", Categories: []string{store.ChangelogCategoryFeature, store.ChangelogCategoryImprovement}, Title: "新機能", Lead: "読み上げがさらに快適になりました。", PublishedAt: pubAt},
		{Slug: "v1.2.0", Version: "v1.2.0", Categories: []string{store.ChangelogCategoryImprovement}, Title: "改善", Lead: "応答速度を改善しました。", PublishedAt: pubAt},
		{Slug: "v1.1.0", Version: "v1.1.0", Categories: []string{store.ChangelogCategoryFix}, Title: "修正", Lead: "軽微な不具合を修正しました。", FallbackToJA: true, PublishedAt: pubAt},
		{Slug: "v1.0.3", Version: "v1.0.3", Categories: []string{store.ChangelogCategoryAnnouncement}, Title: "お知らせ", Lead: "正式公開しました。", PublishedAt: pubAt},
		{Slug: "v1.0.2", Version: "v1.0.2", Categories: []string{store.ChangelogCategoryFeature}, Title: "過去", Lead: "過去の更新です。", PublishedAt: pubAt},
		{Slug: "v1.0.1", Version: "v1.0.1", Categories: []string{store.ChangelogCategoryFix}, Title: "2ページ目", Lead: "2ページ目の更新です。", PublishedAt: pubAt},
	}
	notice := &JoinChangelogNotice{
		Entries:       changelogEntries[:3],
		OverflowCount: 2,
		ChangelogURL:  "https://voicett.liria.me/changelog",
	}

	v2Opts := testkit.V2CheckOptions{ForbiddenTokens: testkit.DefaultForbiddenUserTokens}
	for _, loc := range []i18n.Locale{i18n.LocaleJA, i18n.LocaleEN} {
		cards := [][]discord.LayoutComponent{
			BuildHelpComponents(loc, "https://example.com/a.png"),
			BuildHelpComponents(loc, "https://example.com/a.png", HelpLinks{
				TermsURL:   "https://voicett.liria.me/terms",
				PrivacyURL: "https://voicett.liria.me/privacy",
			}),
			BuildJoinPanelComponents(loc, 1, 2, cfg, "https://example.com/a.png", nil),
			BuildJoinPanelComponents(loc, 1, 2, cfg, "https://example.com/a.png", notice),
			BuildChangelogCard(loc, nil, 0, "https://voicett.liria.me/changelog"),
			BuildChangelogCard(loc, changelogEntries, 0, "https://voicett.liria.me/changelog"),
			BuildChangelogCard(loc, changelogEntries, 1, "https://voicett.liria.me/changelog"),
			BuildDisconnectedPanelComponents(loc, "https://example.com/a.png"),
			BuildVoiceCard(loc, req, cfg, "guild_override", "メイ", "https://example.com/a.png", "", voiceOpts, nil, 0, nil),
			BuildVoiceCard(loc, req, cfg, "global_pref", "メイ", "", "", voiceOpts, nil, 0, nil),
			BuildVoiceCard(
				loc,
				speech.SynthesisRequest{Provider: speech.ProviderVoicevox, StyleID: 3, SpeedScale: 1.0, PitchScale: 0.075},
				cfg, "global_pref", "ずんだもん (ID: 3)", "https://example.com/a.png", "",
				[]discord.StringSelectMenuOption{discord.NewStringSelectMenuOption("ノーマル", "3").WithDefault(true)},
				[]discord.StringSelectMenuOption{discord.NewStringSelectMenuOption("ずんだもん", "3").WithDefault(true)},
				30, nil,
			),
			BuildVoiceCard(
				loc,
				speech.SynthesisRequest{Provider: speech.ProviderChibi, VoiceID: "yamato", SpeedScale: 1.0, PitchScale: 1.5},
				cfg, "global_pref", "ヤマト", "https://example.com/a.png", "", voiceOpts, nil, 0, nil,
			),
			BuildSettingsCard(loc, cfg, "メイ", "https://example.com/a.png", true, "", voiceOpts, nil, 0, nil),
			BuildSettingsCard(loc, cfg, "メイ", "", false, "", voiceOpts, nil, 0, nil),
			BuildDictListComponents(loc, dictEntries, 0, true, true, ""),
			BuildDictListComponents(loc, dictEntries, 1, false, false, ""),
			BuildDictListComponents(loc, nil, 0, true, true, ""),
		}
		for _, comps := range cards {
			testkit.AssertComponentsV2(t, comps, v2Opts)
		}
		for _, noAvatarComps := range [][]discord.LayoutComponent{
			BuildJoinPanelComponents(loc, 1, 2, cfg, "", nil),
			BuildVoiceCard(loc, req, cfg, "global_pref", "メイ", "", "", voiceOpts, nil, 0, nil),
			BuildSettingsCard(loc, cfg, "メイ", "", false, "", voiceOpts, nil, 0, nil),
		} {
			raw, _ := json.Marshal(noAvatarComps)
			if strings.Contains(string(raw), `"type":9`) {
				t.Fatalf("locale=%s expected no Section component when avatar is empty: %s", loc, string(raw))
			}
		}

		joinRaw, err := json.Marshal(BuildJoinPanelComponents(loc, 1, 2, cfg, "", nil))
		if err != nil {
			t.Fatalf("marshal join panel (%s): %v", loc, err)
		}
		joinStr := string(joinRaw)
		if strings.Contains(joinStr, "自分の声") || strings.Contains(joinStr, "My Voice") {
			t.Fatalf("locale=%s join panel should not contain misleading voice-changer wording: %s", loc, joinStr)
		}
		expectedBtn := "ボイス設定"
		if loc == i18n.LocaleEN {
			expectedBtn = "Voice Settings"
		}
		if !strings.Contains(joinStr, expectedBtn) || !strings.Contains(joinStr, "🎛️") {
			t.Fatalf("locale=%s expected join panel button %q with 🎛️ emoji: %s", loc, expectedBtn, joinStr)
		}

		helpRaw, err := json.Marshal(BuildHelpComponents(loc, ""))
		if err != nil {
			t.Fatalf("marshal help card (%s): %v", loc, err)
		}
		if !strings.Contains(string(helpRaw), "/feedback") || strings.Contains(string(helpRaw), "/telemetry") {
			t.Fatalf("locale=%s expected help card to include /feedback and exclude /telemetry", loc)
		}
		if !strings.Contains(string(helpRaw), "`/`") {
			t.Fatalf("locale=%s expected help card to document '/' prefix exclusion", loc)
		}
	}

	joinENComps := BuildJoinPanelComponents(i18n.LocaleEN, 1, 2, cfg, "", notice)
	if len(joinENComps) != 1 {
		t.Fatalf("Plan C /join panel must stay a single Container, got %d top-level components", len(joinENComps))
	}
	joinENRaw, err := json.Marshal(joinENComps)
	if err != nil {
		t.Fatalf("marshal EN join panel: %v", err)
	}
	joinENStr := string(joinENRaw)
	if !strings.Contains(joinENStr, "What's New (5 updates)") || !strings.Contains(joinENStr, "Plus 2 more updates") || !strings.Contains(joinENStr, "(JA)") || !strings.Contains(joinENStr, "https://voicett.liria.me/changelog") {
		t.Fatalf("unexpected EN Plan C join notice payload: %s", joinENStr)
	}
	if strings.Contains(joinENStr, `"expanded":true`) {
		t.Fatalf("Plan C /join changelog Collapsible must start collapsed: %s", joinENStr)
	}
}
