package ui

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/disgoorg/disgo/discord"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

func countComponentsAndOverflow(t *testing.T, comps any) (total int, maxOverflow int) {
	t.Helper()
	raw, err := json.Marshal(comps)
	if err != nil {
		t.Fatalf("marshal components: %v", err)
	}
	var root any
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatalf("unmarshal components: %v", err)
	}
	seenCustomIDs := make(map[string]struct{})
	var walk func(node any)
	walk = func(node any) {
		switch v := node.(type) {
		case []any:
			for _, elem := range v {
				walk(elem)
			}
		case map[string]any:
			if cid, ok := v["custom_id"].(string); ok && cid != "" {
				if _, dup := seenCustomIDs[cid]; dup {
					t.Fatalf("duplicate component custom_id %q in message tree", cid)
				}
				seenCustomIDs[cid] = struct{}{}
			}
			if tv, ok := v["type"].(float64); ok {
				cType := int(tv)
				total++
				if cType == int(discord.ComponentTypeSection) && v["accessory"] == nil {
					t.Fatalf("Section must have non-nil accessory: %+v", v)
				}
				if cType == int(discord.ComponentTypeCollapsible) {
					if items, ok := v["items"].([]any); ok {
						for _, rawIt := range items {
							it, ok := rawIt.(map[string]any)
							if !ok {
								continue
							}
							if lbl, ok := it["label"].(string); ok {
								if utf8.RuneCountInString(lbl) < 1 || utf8.RuneCountInString(lbl) > 100 {
									t.Fatalf("CollapsibleItem label must be 1..100 runes: %q", lbl)
								}
								if strings.ContainsAny(lbl, "\n\r") {
									t.Fatalf("CollapsibleItem label must be single-line plain text: %q", lbl)
								}
							}
							if desc, ok := it["description"].(string); ok && desc != "" {
								if utf8.RuneCountInString(desc) > 100 {
									t.Fatalf("CollapsibleItem description exceeds 100 runes: %q", desc)
								}
								if strings.ContainsAny(desc, "\n\r") {
									t.Fatalf("CollapsibleItem description must be single-line plain text: %q", desc)
								}
							}
						}
					}
				}
				if cType == int(discord.ComponentTypeOverflowMenu) {
					items := 0
					if groups, ok := v["groups"].([]any); ok {
						for _, g := range groups {
							if gm, ok := g.(map[string]any); ok {
								if gc, ok := gm["components"].([]any); ok {
									items += len(gc)
								}
							}
						}
					}
					if items > maxOverflow {
						maxOverflow = items
					}
				}
			}
			for _, child := range v {
				walk(child)
			}
		}
	}
	walk(root)
	return total, maxOverflow
}

func TestClampChoiceNameAndCapOptionsWithCurrent(t *testing.T) {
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

func TestCardsAndModalsRespectDiscordLimitsAllLocales(t *testing.T) {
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
	dictEntries := make([]store.DictEntry, 10)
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

	for _, loc := range []i18n.Locale{i18n.LocaleJA, i18n.LocaleEN} {
		cards := [][]discord.LayoutComponent{
			BuildHelpComponents(loc, "https://example.com/a.png"),
			BuildJoinPanelComponents(loc, 1, 2, cfg, "https://example.com/a.png", nil),
			BuildJoinPanelComponents(loc, 1, 2, cfg, "https://example.com/a.png", notice),
			BuildChangelogCard(loc, nil, 0, "https://voicett.liria.me/changelog"),
			BuildChangelogCard(loc, changelogEntries, 0, "https://voicett.liria.me/changelog"),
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
			BuildDictListComponents(loc, nil, 0, true, true, ""),
		}
		for i, comps := range cards {
			total, maxOverflow := countComponentsAndOverflow(t, comps)
			if total == 0 || total > 40 {
				t.Fatalf("locale=%s card %d component count %d exceeds 1..40", loc, i, total)
			}
			if maxOverflow > 8 {
				t.Fatalf("locale=%s card %d overflow menu count %d exceeds 8", loc, i, maxOverflow)
			}
			raw, err := json.Marshal(comps)
			if err != nil {
				t.Fatalf("locale=%s card %d marshal: %v", loc, i, err)
			}
			s := string(raw)
			for _, forbidden := range []string{"/usr/share/licenses/", "$0", "voicevox-go", "ManageGuild", "RE2", "%v"} {
				if strings.Contains(s, forbidden) {
					t.Fatalf("locale=%s card %d exposes forbidden token %q", loc, i, forbidden)
				}
			}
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

		chibiCfg := cfg
		chibiCfg.DefaultProvider = speech.ProviderChibi
		chibiCfg.DefaultVoiceID = "yamato"
		modals := []discord.ModalCreate{
			BuildVoiceEditModal(loc, req, "global", voiceOpts),
			BuildVoiceEditModal(loc, speech.SynthesisRequest{Provider: speech.ProviderVoicevox, StyleID: 3, SpeedScale: 1.0}, "guild", voiceOpts),
			BuildVoiceEditModal(loc, speech.SynthesisRequest{Provider: speech.ProviderChibi, VoiceID: "yamato", SpeedScale: 1.0, PitchScale: 1.5}, "global", voiceOpts),
			BuildSettingsEditModal(loc, cfg, voiceOpts),
			BuildSettingsEditModal(loc, chibiCfg, voiceOpts),
			BuildDictAddModal(loc, 0, true),
			BuildDictAddModal(loc, 0, false),
			BuildDictRemoveModal(loc, 0),
			BuildFeedbackModal(loc),
		}
		for _, m := range modals {
			if utf8.RuneCountInString(m.Title) > 45 {
				t.Fatalf("locale=%s modal %s title exceeds 45 runes: %q", loc, m.CustomID, m.Title)
			}
			if len(m.Components) < 1 || len(m.Components) > 5 {
				t.Fatalf("locale=%s modal %s must have 1..5 top-level labels, got %d", loc, m.CustomID, len(m.Components))
			}
			for _, comp := range m.Components {
				lbl, ok := comp.(discord.LabelComponent)
				if !ok {
					t.Fatalf("locale=%s modal %s component must be LabelComponent, got %T", loc, m.CustomID, comp)
				}
				if utf8.RuneCountInString(lbl.Label) > 45 {
					t.Fatalf("locale=%s modal %s label exceeds 45 runes: %q", loc, m.CustomID, lbl.Label)
				}
				if utf8.RuneCountInString(lbl.Description) > 100 {
					t.Fatalf("locale=%s modal %s label description exceeds 100 runes: %q", loc, m.CustomID, lbl.Description)
				}
				if ti, ok := lbl.Component.(discord.TextInputComponent); ok {
					if utf8.RuneCountInString(ti.Placeholder) > 100 {
						t.Fatalf("locale=%s modal %s text input placeholder exceeds 100 runes: %q", loc, m.CustomID, ti.Placeholder)
					}
				}
			}
		}

		// Verify feedback modal advertises Markdown and matches MaxFeedbackMessageRunes (2000).
		fbModalRaw, err := json.Marshal(BuildFeedbackModal(loc))
		if err != nil {
			t.Fatalf("marshal feedback modal (%s): %v", loc, err)
		}
		if !strings.Contains(string(fbModalRaw), "Markdown") || !strings.Contains(string(fbModalRaw), fmt.Sprintf("%d", store.MaxFeedbackMessageRunes)) {
			t.Fatalf("locale=%s expected feedback modal to mention Markdown and %d limit: %s", loc, store.MaxFeedbackMessageRunes, string(fbModalRaw))
		}

		// Verify /join panel uses clear voice settings copy (no misleading "自分の声" / "My Voice").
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

	// VOICEVOX is labeled as the default provider in both JA and EN.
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

	// Plan C: /join with notice keeps a single Container containing an initially collapsed Collapsible.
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

	// Official Discord changelog cards respect Discord limits and carry expected actions.
	draftEntry := store.ChangelogEntry{
		ID:           7,
		Slug:         "v1.0.0",
		Version:      "v1.0.0",
		Categories:   []string{store.ChangelogCategoryAnnouncement, store.ChangelogCategoryFeature},
		Status:       store.ChangelogStatusDraft,
		NotifyOnJoin: true,
		TitleJA:      "正式公開リリース",
		BodyJA:       "voicett を正式公開しました。\n\n## 主な変更\n- 新機能を追加",
		TitleEN:      "Official Launch Release",
		BodyEN:       "voicett is officially live.\n\n## Highlights\n- Added new features",
		GitFromRef:   "v0.9.0",
		GitToSHA:     "abcdef1234567890",
		UpdatedAt:    pubAt,
	}
	pubEntry := draftEntry
	pubEntry.Status = store.ChangelogStatusPublished
	pubEntry.PublishedAt = &pubAt

	officialCards := [][]discord.LayoutComponent{
		BuildChangelogReviewCard(ChangelogReviewCardInput{
			Entry:        draftEntry,
			AdminEditURL: "https://voicett.liria.me/admin/changelog/7",
			PublicWebURL: "https://voicett.liria.me/changelog#v1.0.0",
		}),
		BuildChangelogReviewCard(ChangelogReviewCardInput{
			Entry:            pubEntry,
			AdminEditURL:     "https://voicett.liria.me/admin/changelog/7",
			PublicWebURL:     "https://voicett.liria.me/changelog#v1.0.0",
			PublishedByLabel: "owner",
		}),
		BuildChangelogReviewConfirmCard(draftEntry, "123456789012345678", true),
		BuildChangelogDraftFailureCard(ChangelogDraftFailureInput{
			Version:        "v1.0.0",
			Reason:         "Gemini API returned HTTP 503",
			WorkflowRunURL: "https://github.com/liria24/voicett/actions/runs/1",
			AdminWebURL:    "https://voicett.liria.me/admin/changelog",
			OccurredAt:     pubAt,
		}),
		BuildChangelogAnnouncementCard(pubEntry, "https://voicett.liria.me/changelog"),
		BuildChangelogTranslateCard(pubEntry, "https://voicett.liria.me/changelog"),
		BuildOfficialServerTestReviewCard(pubAt),
	}
	for i, comps := range officialCards {
		total, maxOverflow := countComponentsAndOverflow(t, comps)
		if total == 0 || total > 40 || maxOverflow > 8 {
			t.Fatalf("official card %d violated Discord limits: total=%d maxOverflow=%d", i, total, maxOverflow)
		}
	}
	annRaw, _ := json.Marshal(officialCards[4])
	if !strings.Contains(string(annRaw), CustomIDChangelogTranslatePrefix+"v1.0.0") || !strings.Contains(string(annRaw), "https://voicett.liria.me/changelog#v1.0.0") {
		t.Fatalf("announcement card missing Translate button or crosspost anchor link: %s", string(annRaw))
	}
}
