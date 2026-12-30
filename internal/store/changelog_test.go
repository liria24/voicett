package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestChangelogVersionNormalizationAndLeadExtraction(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		in   string
		want string
		ok   bool
	}{
		{"v1.0.0", "v1.0.0", true},
		{"V2.10.3", "v2.10.3", true},
		{"1.2.3", "v1.2.3", true},
		{"v0.1.0", "v0.1.0", true},
		{"", "", false},
		{"v1.0", "", false},
		{"v01.0.0", "", false},
		{"v1.0.0-rc.1", "", false},
		{"release-1", "", false},
		{"../v1.0.0", "", false},
	} {
		got, ok := NormalizeChangelogVersion(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("NormalizeChangelogVersion(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}

	cats, ok := NormalizeChangelogCategories([]string{"Fix", "feature", "fix", "IMPROVEMENT"})
	if !ok || !reflect.DeepEqual(cats, []string{"fix", "feature", "improvement"}) {
		t.Fatalf("NormalizeChangelogCategories unexpected: %v (%v)", cats, ok)
	}
	if _, ok := NormalizeChangelogCategories(nil); ok {
		t.Fatal("expected empty categories rejected")
	}
	if _, ok := NormalizeChangelogCategories([]string{"unknown"}); ok {
		t.Fatal("expected unknown category rejected")
	}

	for _, tc := range []struct {
		name string
		md   string
		want string
	}{
		{
			name: "standard lead paragraph with inline markdown",
			md:   "読み上げの応答速度を**大幅に改善**し、[`/voice`](https://voicett.liria.me) の操作を見直しました。\n\n## 主な変更\n- 詳細 1\n",
			want: "読み上げの応答速度を大幅に改善し、/voice の操作を見直しました。",
		},
		{
			name: "skips thematic break and h1 before lead",
			md:   "---\n# v1.0.0\n\nInitial public release with _natural_ speech and `open_jtalk` presets.\n\n## Highlights\n- Item",
			want: "Initial public release with natural speech and open_jtalk presets.",
		},
		{
			name: "multi-line first paragraph collapsed cleanly",
			md:   "First line of lead\nsecond line continues.\n\n- bullet",
			want: "First line of lead second line continues.",
		},
		{
			name: "fallback when starting directly with heading and bullet",
			md:   "## Fixes\n```txt\nignored\n```\n- Fixed **audio cutoff** on reconnect.",
			want: "Fixed audio cutoff on reconnect.",
		},
	} {
		if got := ExtractChangelogLeadParagraph(tc.md); got != tc.want {
			t.Fatalf("%s: ExtractChangelogLeadParagraph = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestChangelogCRUDPublishSeqAndGuildState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	base := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	// 1. Draft created first (ID=1) has publish_seq=0 and unified slug == version.
	d1, err := st.CreateChangelog(ctx, ChangelogUpsertInput{
		Version:    "1.1.0",
		Categories: []string{ChangelogCategoryFeature, ChangelogCategoryImprovement},
		Status:     ChangelogStatusDraft,
		TitleJA:    "先作り下書き",
		BodyJA:     "後で公開予定の新機能です。\n\n## 詳細\n- 箇条書き",
	}, base)
	if err != nil {
		t.Fatalf("CreateChangelog draft: %v", err)
	}
	if d1.Slug != "v1.1.0" || d1.Version != "v1.1.0" || d1.PublishSeq != 0 || d1.PublishedAt != nil || !d1.NotifyOnJoin {
		t.Fatalf("unexpected draft state: %+v", d1)
	}
	if !reflect.DeepEqual(d1.Categories, []string{ChangelogCategoryFeature, ChangelogCategoryImprovement}) {
		t.Fatalf("unexpected categories: %+v", d1.Categories)
	}
	if d1.LeadJA() != "後で公開予定の新機能です。" {
		t.Fatalf("unexpected LeadJA: %q", d1.LeadJA())
	}

	// Duplicate version fails CreateChangelog with ErrChangelogSlugConflict.
	if _, err := st.CreateChangelog(ctx, ChangelogUpsertInput{
		Version: "v1.1.0",
		TitleJA: "重複",
		BodyJA:  "重複本文",
	}, base); !errors.Is(err, ErrChangelogSlugConflict) {
		t.Fatalf("expected ErrChangelogSlugConflict, got %v", err)
	}

	// Mismatched slug and version fails validation.
	if _, err := st.CreateChangelog(ctx, ChangelogUpsertInput{
		Slug:    "v1.2.0",
		Version: "v1.3.0",
		TitleJA: "不一致",
		BodyJA:  "本文",
	}, base); !errors.Is(err, ErrChangelogInvalidInput) {
		t.Fatalf("expected ErrChangelogInvalidInput on slug/version mismatch, got %v", err)
	}

	// 2. Second entry published immediately gets publish_seq=1.
	p1, err := st.CreateChangelog(ctx, ChangelogUpsertInput{
		Version:    "v1.0.0",
		Categories: []string{ChangelogCategoryAnnouncement},
		Status:     ChangelogStatusPublished,
		TitleJA:    "正式公開",
		BodyJA:     "voicett を正式公開しました。",
		TitleEN:    "General Availability",
		BodyEN:     "voicett is now generally available.",
	}, base.Add(time.Minute))
	if err != nil {
		t.Fatalf("CreateChangelog published: %v", err)
	}
	if p1.PublishSeq != 1 || p1.PublishedAt == nil {
		t.Fatalf("expected publish_seq=1 and published_at, got %+v", p1)
	}

	// 3. Publishing the earlier draft later assigns publish_seq=2 (monotonic > 1) and returns prevStatus=draft atomically.
	pubStatus := ChangelogStatusPublished
	d1Pub, prevSt, err := st.UpdateChangelog(ctx, d1.ID, ChangelogPatchInput{
		Status:        &pubStatus,
		RequireStatus: ChangelogStatusDraft,
	}, base.Add(2*time.Minute))
	if err != nil || d1Pub == nil || prevSt != ChangelogStatusDraft {
		t.Fatalf("UpdateChangelog publish draft: prev=%q err=%v", prevSt, err)
	}
	if d1Pub.PublishSeq != 2 || d1Pub.PublishedAt == nil {
		t.Fatalf("expected publish_seq=2 for later-published draft, got %+v", d1Pub)
	}
	// A second concurrent draft->published transition fails atomically with ErrChangelogAlreadyPublished.
	if _, _, err := st.UpdateChangelog(ctx, d1.ID, ChangelogPatchInput{
		Status:        &pubStatus,
		RequireStatus: ChangelogStatusDraft,
	}, base.Add(130*time.Second)); !errors.Is(err, ErrChangelogAlreadyPublished) {
		t.Fatalf("expected ErrChangelogAlreadyPublished on duplicate draft->published transition, got %v", err)
	}

	// 4. PatchChangelogSyncMeta persists external sync metadata without touching publish_seq or updated_at.
	relID := int64(99001)
	relURL := "https://github.com/liria24/voicett/releases/tag/v1.1.0"
	annCh := "123456789012345678"
	annMsg := "987654321098765432"
	syncAt := base.Add(150 * time.Second)
	d1Synced, err := st.PatchChangelogSyncMeta(ctx, d1.ID, ChangelogSyncMetaPatch{
		GitHubReleaseID:   &relID,
		GitHubReleaseURL:  &relURL,
		AnnounceChannelID: &annCh,
		AnnounceMessageID: &annMsg,
		ExternalSyncedAt:  &syncAt,
	})
	if err != nil || d1Synced == nil {
		t.Fatalf("PatchChangelogSyncMeta: %v", err)
	}
	if d1Synced.GitHubReleaseID != relID || d1Synced.GitHubReleaseURL != relURL || d1Synced.AnnounceMessageID != annMsg || d1Synced.ExternalSyncedAt == nil || !d1Synced.UpdatedAt.Equal(d1Pub.UpdatedAt) {
		t.Fatalf("unexpected sync meta state: %+v", d1Synced)
	}

	// 5. Editing a published entry preserves publish_seq=2 (no duplicate notification).
	newTitle := "先作り下書き（修正版）"
	d1Edited, editPrev, err := st.UpdateChangelog(ctx, d1.ID, ChangelogPatchInput{TitleJA: &newTitle}, base.Add(3*time.Minute))
	if err != nil || d1Edited == nil || editPrev != ChangelogStatusPublished {
		t.Fatalf("UpdateChangelog edit: prev=%q err=%v", editPrev, err)
	}
	if d1Edited.PublishSeq != 2 || d1Edited.TitleJA != newTitle {
		t.Fatalf("expected publish_seq preserved at 2, got %+v", d1Edited)
	}

	// 6. Published entry cannot be hard-deleted until archived.
	if _, err := st.DeleteChangelog(ctx, d1.ID); !errors.Is(err, ErrChangelogPublishedDelete) {
		t.Fatalf("expected ErrChangelogPublishedDelete, got %v", err)
	}
	archStatus := ChangelogStatusArchived
	if _, _, err := st.UpdateChangelog(ctx, d1.ID, ChangelogPatchInput{Status: &archStatus}, base.Add(4*time.Minute)); err != nil {
		t.Fatalf("archive entry: %v", err)
	}
	deleted, err := st.DeleteChangelog(ctx, d1.ID)
	if err != nil || !deleted {
		t.Fatalf("expected archived entry deleted, got deleted=%v err=%v", deleted, err)
	}

	// 7. UpsertChangelogBySlug is idempotent, strictly monotonic across deletions, and protects published versions when requested.
	strPtr := func(s string) *string { return &s }
	catsFix := []string{ChangelogCategoryFix, ChangelogCategoryImprovement}
	notifyFalse := false
	u1, created, u1Prev, err := st.UpsertChangelogBySlug(ctx, "v1.0.1", ChangelogSlugUpsertInput{
		Categories:   &catsFix,
		Status:       strPtr(ChangelogStatusDraft),
		NotifyOnJoin: &notifyFalse,
		TitleJA:      "細かい修正",
		BodyJA:       "軽微な不具合を修正しました。\n\n- 詳細",
		TitleEN:      strPtr("Minor Fix"),
		BodyEN:       strPtr("Fixed minor issues."),
		GitFromRef:   strPtr("v1.0.0"),
		GitToSHA:     strPtr("abc1234def5678"),
	}, base.Add(5*time.Minute))
	if err != nil || !created || u1Prev != "" || u1.NotifyOnJoin || u1.Version != "v1.0.1" || u1.GitToSHA != "abc1234def5678" {
		t.Fatalf("first upsert failed: entry=%+v created=%v prev=%q err=%v", u1, created, u1Prev, err)
	}

	u2, created2, u2Prev, err := st.UpsertChangelogBySlug(ctx, "v1.0.1", ChangelogSlugUpsertInput{
		Status:  strPtr(ChangelogStatusPublished),
		TitleJA: "細かい修正 v2",
		BodyJA:  "軽微な不具合を修正しました（追記）。",
	}, base.Add(6*time.Minute))
	if err != nil || created2 || u2Prev != ChangelogStatusDraft || u2.ID != u1.ID || u2.PublishSeq != 3 {
		t.Fatalf("second upsert failed (expected publish_seq=3): entry=%+v created=%v prev=%q err=%v", u2, created2, u2Prev, err)
	}
	if !reflect.DeepEqual(u2.Categories, catsFix) || u2.TitleEN != "Minor Fix" || u2.BodyEN != "Fixed minor issues." || u2.NotifyOnJoin {
		t.Fatalf("partial slug upsert must preserve omitted optional fields, got %+v", u2)
	}

	// RejectIfPublished blocks AI draft overwrite of an already-published version.
	if _, _, _, err := st.UpsertChangelogBySlug(ctx, "v1.0.1", ChangelogSlugUpsertInput{
		TitleJA:           "上書き試行",
		BodyJA:            "本文",
		RejectIfPublished: true,
	}, base.Add(7*time.Minute)); !errors.Is(err, ErrChangelogAlreadyPublished) {
		t.Fatalf("expected ErrChangelogAlreadyPublished, got %v", err)
	}

	// Empty patch is rejected with ErrChangelogInvalidInput.
	if _, _, err := st.UpdateChangelog(ctx, u2.ID, ChangelogPatchInput{}, base.Add(7*time.Minute)); !errors.Is(err, ErrChangelogInvalidInput) {
		t.Fatalf("expected ErrChangelogInvalidInput for empty patch, got %v", err)
	}

	published, err := st.ListPublishedChangelog(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(published) != 2 || published[0].Slug != "v1.0.1" || published[1].Slug != "v1.0.0" {
		t.Fatalf("unexpected published ordering: %+v", published)
	}

	// 8. Guild changelog read cursor: absent -> monotonic upsert -> safe rollback.
	seq, exists, err := st.GetGuildChangelogSeen(ctx, "g1")
	if err != nil || exists || seq != 0 {
		t.Fatalf("expected absent cursor, got seq=%d exists=%v err=%v", seq, exists, err)
	}
	if err := st.UpsertGuildChangelogSeen(ctx, "g1", 2, base); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertGuildChangelogSeen(ctx, "g1", 1, base.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	seq, exists, err = st.GetGuildChangelogSeen(ctx, "g1")
	if err != nil || !exists || seq != 2 {
		t.Fatalf("expected cursor=2, got seq=%d exists=%v err=%v", seq, exists, err)
	}
	if err := st.RollbackGuildChangelogSeen(ctx, "g1", 2, 0, false, base.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	_, exists, err = st.GetGuildChangelogSeen(ctx, "g1")
	if err != nil || exists {
		t.Fatalf("expected cursor rolled back to absent, got exists=%v err=%v", exists, err)
	}

	// 9. OfficialServerSettings CRUD.
	defOS, err := st.GetOfficialServerSettings(ctx)
	if err != nil || defOS.Configured() || !defOS.AutoCrosspost {
		t.Fatalf("expected unconfigured default official server settings, got %+v err=%v", defOS, err)
	}
	autoFalse := false
	savedOS, err := st.UpsertOfficialServerSettings(ctx, OfficialServerSettingsInput{
		GuildID:           "111111111111111111",
		ReviewChannelID:   "222222222222222222",
		AnnounceChannelID: "333333333333333333",
		AutoCrosspost:     &autoFalse,
	}, base)
	if err != nil || !savedOS.Configured() || savedOS.AutoCrosspost || savedOS.ReviewChannelID != "222222222222222222" {
		t.Fatalf("UpsertOfficialServerSettings unexpected: %+v err=%v", savedOS, err)
	}
	loadedOS, err := st.GetOfficialServerSettings(ctx)
	if err != nil || loadedOS.GuildID != savedOS.GuildID || loadedOS.AnnounceChannelID != savedOS.AnnounceChannelID || loadedOS.AutoCrosspost {
		t.Fatalf("GetOfficialServerSettings reload mismatch: %+v err=%v", loadedOS, err)
	}
	if err := st.ClearOfficialServerSettings(ctx); err != nil {
		t.Fatal(err)
	}
	clearedOS, err := st.GetOfficialServerSettings(ctx)
	if err != nil || clearedOS.Configured() {
		t.Fatalf("expected cleared official server settings, got %+v err=%v", clearedOS, err)
	}

	// 10. GuildSettings.Locale persistence.
	gs, err := st.GetGuildSettings(ctx, "g-loc")
	if err != nil || gs.Locale != "" {
		t.Fatalf("expected default empty locale, got %+v err=%v", gs, err)
	}
	gs.Locale = "en"
	if err := st.UpsertGuildSettings(ctx, gs); err != nil {
		t.Fatal(err)
	}
	gsReloaded, err := st.GetGuildSettings(ctx, "g-loc")
	if err != nil || gsReloaded.Locale != "en" {
		t.Fatalf("expected persisted locale=en, got %+v err=%v", gsReloaded, err)
	}
}

func TestChangelogListingCountsLookupAndLeadEN(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)
	base := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)

	draft, err := st.CreateChangelog(ctx, ChangelogUpsertInput{
		Version: "v2.0.0", Status: ChangelogStatusDraft, TitleJA: "下書き", BodyJA: "下書き本文", TitleEN: "Draft", BodyEN: "Draft lead paragraph.\n\n## More\n- detail",
	}, base)
	if err != nil {
		t.Fatalf("create draft: %v", err)
	}
	if draft.LeadEN() != "Draft lead paragraph." {
		t.Fatalf("LeadEN = %q, want %q", draft.LeadEN(), "Draft lead paragraph.")
	}
	pub, err := st.CreateChangelog(ctx, ChangelogUpsertInput{
		Version: "v1.9.0", Status: ChangelogStatusPublished, TitleJA: "公開", BodyJA: "公開本文", TitleEN: "Published", BodyEN: "Published lead.",
	}, base.Add(time.Minute))
	if err != nil {
		t.Fatalf("create published: %v", err)
	}
	arch, err := st.CreateChangelog(ctx, ChangelogUpsertInput{
		Version: "v1.8.0", Status: ChangelogStatusArchived, TitleJA: "アーカイブ", BodyJA: "アーカイブ本文",
	}, base.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("create archived: %v", err)
	}

	// CountChangelog & ListChangelog with each status filter and "all" ordering (draft -> published -> archived).
	counts, err := st.CountChangelog(ctx)
	if err != nil || counts.Draft != 1 || counts.Published != 1 || counts.Archived != 1 || counts.Total != 3 {
		t.Fatalf("CountChangelog unexpected: %+v err=%v", counts, err)
	}
	allItems, allCounts, err := st.ListChangelog(ctx, "", 0)
	if err != nil || allCounts.Total != 3 || len(allItems) != 3 ||
		allItems[0].Status != ChangelogStatusDraft || allItems[1].Status != ChangelogStatusPublished || allItems[2].Status != ChangelogStatusArchived {
		t.Fatalf("ListChangelog(all) unexpected order/counts: items=%+v counts=%+v err=%v", allItems, allCounts, err)
	}
	for _, wantStatus := range []string{ChangelogStatusDraft, ChangelogStatusPublished, ChangelogStatusArchived} {
		filtered, _, err := st.ListChangelog(ctx, wantStatus, 500)
		if err != nil || len(filtered) != 1 || filtered[0].Status != wantStatus {
			t.Fatalf("ListChangelog(%q) unexpected: %+v err=%v", wantStatus, filtered, err)
		}
	}

	// GetChangelogByID & GetChangelogBySlug (case-insensitive normalization + missing + invalid).
	if got, err := st.GetChangelogByID(ctx, pub.ID); err != nil || got == nil || got.Slug != "v1.9.0" {
		t.Fatalf("GetChangelogByID(%d): %+v err=%v", pub.ID, got, err)
	}
	if got, err := st.GetChangelogByID(ctx, 999999); err != nil || got != nil {
		t.Fatalf("GetChangelogByID(missing) expected nil, got %+v err=%v", got, err)
	}
	if got, err := st.GetChangelogBySlug(ctx, "V1.8.0"); err != nil || got == nil || got.ID != arch.ID {
		t.Fatalf("GetChangelogBySlug(V1.8.0): %+v err=%v", got, err)
	}
	if got, err := st.GetChangelogBySlug(ctx, "v9.9.9"); err != nil || got != nil {
		t.Fatalf("GetChangelogBySlug(missing) expected nil, got %+v err=%v", got, err)
	}
	if got, err := st.GetChangelogBySlug(ctx, "not-semver"); err != nil || got != nil {
		t.Fatalf("GetChangelogBySlug(invalid) expected nil, got %+v err=%v", got, err)
	}
}
