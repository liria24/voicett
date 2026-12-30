package ui

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/liria24/voicett/internal/store"
	"github.com/liria24/voicett/internal/testkit"
)

func TestOfficialChangelogCardsRespectDiscordV2Limits(t *testing.T) {
	t.Parallel()
	pubAt := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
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

	jaOnlyEntry := pubEntry
	jaOnlyEntry.TitleEN = ""
	jaOnlyEntry.BodyEN = ""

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
		BuildChangelogTranslateCard(jaOnlyEntry, "https://voicett.liria.me/changelog"),
		BuildOfficialServerTestReviewCard(pubAt),
	}
	for _, comps := range officialCards {
		testkit.AssertComponentsV2(t, comps)
	}
	annRaw, _ := json.Marshal(officialCards[4])
	if !strings.Contains(string(annRaw), CustomIDChangelogTranslatePrefix+"v1.0.0") || !strings.Contains(string(annRaw), "https://voicett.liria.me/changelog#v1.0.0") {
		t.Fatalf("announcement card missing Translate button or crosspost anchor link: %s", string(annRaw))
	}
}
