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
	cfg := GuildSettingsView{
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
	dictEntries := make([]DictEntryView, 10)
	for i := range dictEntries {
		dictEntries[i] = DictEntryView{EntryID: int64(i + 1), Pattern: fmt.Sprintf("w%d", i), Replacement: "よみ", Priority: 100}
	}
	pubAt := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	changelogEntries := []ChangelogEntryView{
		{Slug: "rel-3", Version: "v1.2.0", Category: store.ChangelogCategoryFeature, Title: "新機能", Summary: "読み上げがさらに快適になりました。", PublishedAt: pubAt},
		{Slug: "rel-2", Version: "v1.1.0", Category: store.ChangelogCategoryImprovement, Title: "改善", Summary: "応答速度を改善しました。", PublishedAt: pubAt},
		{Slug: "rel-1", Category: store.ChangelogCategoryFix, Title: "修正", Summary: "軽微な不具合を修正しました。", FallbackToJA: true, PublishedAt: pubAt},
		{Slug: "rel-0", Category: store.ChangelogCategoryAnnouncement, Title: "お知らせ", Summary: "一般提供を開始しました。", PublishedAt: pubAt},
		{Slug: "rel-prev", Category: store.ChangelogCategoryFeature, Title: "過去", Summary: "過去の更新です。", PublishedAt: pubAt},
		{Slug: "rel-p2", Category: store.ChangelogCategoryFix, Title: "2ページ目", Summary: "2ページ目の更新です。", PublishedAt: pubAt},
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
			BuildSettingsCard(loc, cfg, "メイ", "https://example.com/a.png", true, "", voiceOpts, nil, 0, nil),
			BuildDictListComponents(loc, dictEntries, 0, true, true, ""),
		}
		for i, comps := range cards {
			total, maxOverflow := countComponentsAndOverflow(t, comps)
			if total == 0 || total > 40 {
				t.Fatalf("locale=%s card %d component count %d exceeds 1..40", loc, i, total)
			}
			if maxOverflow > 8 {
				t.Fatalf("locale=%s card %d overflow menu count %d exceeds 8", loc, i, maxOverflow)
			}
		}

		modals := []discord.ModalCreate{
			BuildVoiceEditModal(loc, req, "global", voiceOpts),
			BuildSettingsEditModal(loc, cfg, voiceOpts),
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

	// English join notice with Japanese fallback appends (JA) tag and includes web link.
	joinENRaw, err := json.Marshal(BuildJoinPanelComponents(i18n.LocaleEN, 1, 2, cfg, "", notice))
	if err != nil {
		t.Fatalf("marshal EN join panel: %v", err)
	}
	if !strings.Contains(string(joinENRaw), "What's New") || !strings.Contains(string(joinENRaw), "(JA)") || !strings.Contains(string(joinENRaw), "https://voicett.liria.me/changelog") {
		t.Fatalf("unexpected EN join notice payload: %s", string(joinENRaw))
	}
}
