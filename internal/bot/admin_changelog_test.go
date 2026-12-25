package bot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/store"
	ttsui "github.com/liria24/voicett/internal/ui"
)

func boolPtr(v bool) *bool { return &v }

func TestJoinChangelogNoticeLifecycleAndRollback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	base := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	b := NewBot(Config{PublicBaseURL: "https://voicett.liria.me"}, st, nil, nil)
	b.nowFn = func() time.Time { return base }
	defer func() { _ = b.Shutdown(ctx) }()

	// 0. Zero published entries -> no notice, no DB write.
	plan0 := b.prepareJoinChangelogNotice(ctx, "g-new", i18n.LocaleJA)
	if plan0.notice != nil || plan0.needsWrite {
		t.Fatalf("expected empty plan when nothing published, got %+v", plan0)
	}

	// Publish initial entry (publish_seq = 1).
	if _, err := b.AdminCreateChangelog(ctx, AdminChangelogUpsertRequest{
		Slug:      "ga-launch",
		Version:   "v1.0.0",
		Category:  store.ChangelogCategoryAnnouncement,
		Status:    store.ChangelogStatusPublished,
		TitleJA:   "一般提供開始",
		SummaryJA: "voicett を一般公開しました。",
		TitleEN:   "General Availability",
		SummaryEN: "voicett is now publicly available.",
	}); err != nil {
		t.Fatalf("AdminCreateChangelog: %v", err)
	}

	// 1. New server's FIRST /join: must NOT show past history, but commits latest publish_seq=1.
	planFirst := b.prepareJoinChangelogNotice(ctx, "g-new", i18n.LocaleJA)
	if planFirst.notice != nil {
		t.Fatalf("expected no notice on new server's first /join, got %+v", planFirst.notice)
	}
	if !planFirst.needsWrite || planFirst.commit == nil {
		t.Fatal("expected first /join to schedule initial cursor commit")
	}
	planFirst.commit()

	// Wait briefly for async persistence to land.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		seq, exists, _ := st.GetGuildChangelogSeen(ctx, "g-new")
		if exists && seq == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if seq, exists, err := st.GetGuildChangelogSeen(ctx, "g-new"); err != nil || !exists || seq != 1 {
		t.Fatalf("expected persisted cursor=1 after first /join, got seq=%d exists=%v err=%v", seq, exists, err)
	}

	// 2. Publish 5 new entries: 4 notify_on_join=true and 1 notify_on_join=false.
	//    One of the notify entries intentionally omits English to verify JA fallback.
	if _, err := b.AdminCreateChangelog(ctx, AdminChangelogUpsertRequest{
		Slug:         "quiet-bugfix",
		Category:     store.ChangelogCategoryFix,
		Status:       store.ChangelogStatusPublished,
		NotifyOnJoin: boolPtr(false),
		TitleJA:      "サイレント修正",
		SummaryJA:    "一覧のみ表示",
	}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 4; i++ {
		titleEN := ""
		summaryEN := ""
		if i != 4 {
			titleEN = "English Feature"
			summaryEN = "English summary"
		}
		if _, err := b.AdminCreateChangelog(ctx, AdminChangelogUpsertRequest{
			Slug:         "update-" + string(rune('a'+i-1)),
			Category:     store.ChangelogCategoryFeature,
			Status:       store.ChangelogStatusPublished,
			NotifyOnJoin: boolPtr(true),
			TitleJA:      "アップデート " + string(rune('A'+i-1)),
			SummaryJA:    "新機能を追加しました。",
			TitleEN:      titleEN,
			SummaryEN:    summaryEN,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 3. Second /join on existing guild: shows at most 3 notify_on_join items + overflow=1, excludes quiet-bugfix.
	planSecond := b.prepareJoinChangelogNotice(ctx, "g-new", i18n.LocaleEN)
	if planSecond.notice == nil {
		t.Fatal("expected unread changelog notice on second /join")
	}
	if len(planSecond.notice.Entries) != ttsui.JoinChangelogMaxItems {
		t.Fatalf("expected %d entries, got %d", ttsui.JoinChangelogMaxItems, len(planSecond.notice.Entries))
	}
	if planSecond.notice.OverflowCount != 1 {
		t.Fatalf("expected OverflowCount=1, got %d", planSecond.notice.OverflowCount)
	}
	if planSecond.notice.ChangelogURL != "https://voicett.liria.me/changelog" {
		t.Fatalf("unexpected ChangelogURL: %q", planSecond.notice.ChangelogURL)
	}
	// Newest entry (update-d) had no EN text -> falls back to JA with FallbackToJA=true.
	if planSecond.notice.Entries[0].Slug != "update-d" || !planSecond.notice.Entries[0].FallbackToJA || planSecond.notice.Entries[0].Title != "アップデート D" {
		t.Fatalf("expected newest entry to fallback cleanly to JA, got %+v", planSecond.notice.Entries[0])
	}
	// Second newest (update-c) has EN text -> uses EN with FallbackToJA=false.
	if planSecond.notice.Entries[1].Slug != "update-c" || planSecond.notice.Entries[1].FallbackToJA || planSecond.notice.Entries[1].Title != "English Feature" {
		t.Fatalf("expected EN localization on update-c, got %+v", planSecond.notice.Entries[1])
	}

	// Commit then simulate async VC open failure rollback -> notice must reappear on retry!
	planSecond.commit()
	planDuring := b.prepareJoinChangelogNotice(ctx, "g-new", i18n.LocaleJA)
	if planDuring.notice != nil {
		t.Fatalf("expected no duplicate notice immediately after commit, got %+v", planDuring.notice)
	}
	planSecond.rollback()
	planRetry := b.prepareJoinChangelogNotice(ctx, "g-new", i18n.LocaleJA)
	if planRetry.notice == nil || len(planRetry.notice.Entries) != 3 {
		t.Fatalf("expected notice restored after rollback, got %+v", planRetry.notice)
	}
	planRetry.commit()

	// 4. Subsequent /join after commit has no notice.
	planThird := b.prepareJoinChangelogNotice(ctx, "g-new", i18n.LocaleJA)
	if planThird.notice != nil || planThird.needsWrite {
		t.Fatalf("expected caught-up guild to have empty plan, got %+v", planThird)
	}

	// 5. Ephemeral changelog viewer includes ALL published entries (including notify_on_join=false).
	views, err := b.listLocalizedChangelogViews(ctx, i18n.LocaleJA)
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 6 {
		t.Fatalf("expected all 6 published entries in viewer, got %d", len(views))
	}
}

func TestAdminChangelogUpsertIdempotencyAndErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	b := NewBot(Config{}, st, nil, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	// Idempotent slug upsert: first creates draft, second updates same ID while preserving omitted fields.
	strPtr := func(s string) *string { return &s }
	r1, err := b.AdminUpsertChangelogBySlug(ctx, "voice-tuning", AdminChangelogSlugUpsertRequest{
		Version:   strPtr("v1.1.0"),
		Category:  strPtr(store.ChangelogCategoryImprovement),
		TitleJA:   "音質調整",
		SummaryJA: "初稿",
		TitleEN:   strPtr("Voice Tuning"),
	})
	if err != nil || !r1.Created || r1.Item.Status != store.ChangelogStatusDraft || r1.Item.Version != "v1.1.0" {
		t.Fatalf("first upsert unexpected: res=%+v err=%v", r1, err)
	}
	r2, err := b.AdminUpsertChangelogBySlug(ctx, "voice-tuning", AdminChangelogSlugUpsertRequest{
		Status:    strPtr(store.ChangelogStatusPublished),
		TitleJA:   "音質を改善しました",
		SummaryJA: "公開版",
	})
	if err != nil || r2.Created || r2.Item.ID != r1.Item.ID || r2.Item.PublishSeq != 1 || r2.Item.Version != "v1.1.0" || r2.Item.Category != store.ChangelogCategoryImprovement || r2.Item.TitleEN != "Voice Tuning" {
		t.Fatalf("second upsert unexpected: res=%+v err=%v", r2, err)
	}

	// Verify publicChangelogURL rejects malformed/credentialed URLs safely.
	for _, bad := range []string{"", "javascript:alert(1)", "https://user:pass@example.com", "https://example.com?a=1", "https://example.com#frag", "https://example.com/a b"} {
		badBot := NewBot(Config{PublicBaseURL: bad}, nil, nil, nil)
		if got := badBot.publicChangelogURL(); got != "" {
			t.Fatalf("expected empty changelog URL for %q, got %q", bad, got)
		}
		_ = badBot.Shutdown(ctx)
	}

	// Verify join panel JSON contains distinct custom_ids for overflow menu and notice button.
	notice := &ttsui.JoinChangelogNotice{
		Entries:       []ttsui.ChangelogEntryView{{Slug: "voice-tuning", Category: store.ChangelogCategoryImprovement, Title: "音質改善", Summary: "改善しました"}},
		OverflowCount: 1,
		ChangelogURL:  "https://voicett.liria.me/changelog",
	}
	rawPanelWithNotice, err := json.Marshal(ttsui.BuildJoinPanelComponents(i18n.LocaleJA, 1, 2, ttsui.GuildSettingsView{VolumePercent: 100, SpeedScale: 1.0}, "", notice))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawPanelWithNotice), ttsui.CustomIDJoinOpenChangelog) || !strings.Contains(string(rawPanelWithNotice), ttsui.CustomIDJoinNoticeChangelog) {
		t.Fatalf("expected distinct custom_ids %s and %s in join panel with notice", ttsui.CustomIDJoinOpenChangelog, ttsui.CustomIDJoinNoticeChangelog)
	}

	// Deleting a published item maps to ErrChangelogBadRequest.
	if _, err := b.AdminDeleteChangelog(ctx, r2.Item.ID); !errors.Is(err, ErrChangelogBadRequest) {
		t.Fatalf("expected ErrChangelogBadRequest deleting published entry, got %v", err)
	}

	// Duplicate slug on create maps to ErrChangelogConflict.
	if _, err := b.AdminCreateChangelog(ctx, AdminChangelogUpsertRequest{
		Slug:      "voice-tuning",
		TitleJA:   "重複",
		SummaryJA: "重複",
	}); !errors.Is(err, ErrChangelogConflict) {
		t.Fatalf("expected ErrChangelogConflict, got %v", err)
	}

	// Slash command localizations cover all commands including /settings language.
	cmds := buildSlashCommands()
	var sawSettingsLang bool
	for _, raw := range cmds {
		sc := raw.(discord.SlashCommandCreate)
		if sc.DescriptionLocalizations[discord.LocaleEnglishUS] == "" || sc.DescriptionLocalizations[discord.LocaleJapanese] == "" {
			t.Fatalf("command /%s missing ja/en-US description localizations", sc.Name)
		}
		if sc.Name == "settings" {
			for _, opt := range sc.Options {
				if so, ok := opt.(discord.ApplicationCommandOptionString); ok && so.Name == "language" {
					sawSettingsLang = true
				}
			}
		}
	}
	if !sawSettingsLang {
		t.Fatal("expected /settings to expose language option")
	}

	// Verify join panel JSON contains changelog button and overflow item.
	rawPanel, err := json.Marshal(ttsui.BuildJoinPanelComponents(i18n.LocaleJA, 1, 2, ttsui.GuildSettingsView{VolumePercent: 100, SpeedScale: 1.0}, "", nil))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawPanel), ttsui.CustomIDJoinOpenChangelog) {
		t.Fatalf("expected join panel overflow menu to contain %s", ttsui.CustomIDJoinOpenChangelog)
	}
}
