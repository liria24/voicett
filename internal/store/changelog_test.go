package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestChangelogCRUDPublishSeqAndGuildState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	base := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	// 1. Draft created first (ID=1) has publish_seq=0.
	d1, err := st.CreateChangelog(ctx, ChangelogUpsertInput{
		Slug:      "draft-first",
		Category:  ChangelogCategoryFeature,
		Status:    ChangelogStatusDraft,
		TitleJA:   "先作り下書き",
		SummaryJA: "後で公開予定の新機能です。",
	}, base)
	if err != nil {
		t.Fatalf("CreateChangelog draft: %v", err)
	}
	if d1.PublishSeq != 0 || d1.PublishedAt != nil || !d1.NotifyOnJoin {
		t.Fatalf("unexpected draft state: %+v", d1)
	}

	// Duplicate slug fails CreateChangelog with ErrChangelogSlugConflict.
	if _, err := st.CreateChangelog(ctx, ChangelogUpsertInput{
		Slug:      "draft-first",
		TitleJA:   "重複",
		SummaryJA: "重複",
	}, base); !errors.Is(err, ErrChangelogSlugConflict) {
		t.Fatalf("expected ErrChangelogSlugConflict, got %v", err)
	}

	// 2. Second entry published immediately gets publish_seq=1.
	p1, err := st.CreateChangelog(ctx, ChangelogUpsertInput{
		Slug:      "release-1",
		Version:   "v1.0.0",
		Category:  ChangelogCategoryAnnouncement,
		Status:    ChangelogStatusPublished,
		TitleJA:   "一般提供開始",
		SummaryJA: "voicett の一般提供を開始しました。",
		TitleEN:   "General Availability",
		SummaryEN: "voicett is now generally available.",
	}, base.Add(time.Minute))
	if err != nil {
		t.Fatalf("CreateChangelog published: %v", err)
	}
	if p1.PublishSeq != 1 || p1.PublishedAt == nil {
		t.Fatalf("expected publish_seq=1 and published_at, got %+v", p1)
	}

	// 3. Publishing the earlier draft later assigns publish_seq=2 (monotonic > 1).
	pubStatus := ChangelogStatusPublished
	d1Pub, err := st.UpdateChangelog(ctx, d1.ID, ChangelogPatchInput{Status: &pubStatus}, base.Add(2*time.Minute))
	if err != nil || d1Pub == nil {
		t.Fatalf("UpdateChangelog publish draft: %v", err)
	}
	if d1Pub.PublishSeq != 2 || d1Pub.PublishedAt == nil {
		t.Fatalf("expected publish_seq=2 for later-published draft, got %+v", d1Pub)
	}

	// 4. Editing a published entry preserves publish_seq=2 (no duplicate notification).
	newTitle := "先作り下書き（修正版）"
	d1Edited, err := st.UpdateChangelog(ctx, d1.ID, ChangelogPatchInput{TitleJA: &newTitle}, base.Add(3*time.Minute))
	if err != nil || d1Edited == nil {
		t.Fatalf("UpdateChangelog edit: %v", err)
	}
	if d1Edited.PublishSeq != 2 || d1Edited.TitleJA != newTitle {
		t.Fatalf("expected publish_seq preserved at 2, got %+v", d1Edited)
	}

	// 5. Published entry cannot be hard-deleted until archived.
	if _, err := st.DeleteChangelog(ctx, d1.ID); !errors.Is(err, ErrChangelogPublishedDelete) {
		t.Fatalf("expected ErrChangelogPublishedDelete, got %v", err)
	}
	archStatus := ChangelogStatusArchived
	if _, err := st.UpdateChangelog(ctx, d1.ID, ChangelogPatchInput{Status: &archStatus}, base.Add(4*time.Minute)); err != nil {
		t.Fatalf("archive entry: %v", err)
	}
	deleted, err := st.DeleteChangelog(ctx, d1.ID)
	if err != nil || !deleted {
		t.Fatalf("expected archived entry deleted, got deleted=%v err=%v", deleted, err)
	}

	// 6. UpsertChangelogBySlug is idempotent, strictly monotonic across deletions, and preserves omitted fields on update.
	strPtr := func(s string) *string { return &s }
	notifyFalse := false
	u1, created, err := st.UpsertChangelogBySlug(ctx, "quiet-fix", ChangelogSlugUpsertInput{
		Version:      strPtr("v1.0.1"),
		Category:     strPtr(ChangelogCategoryFix),
		Status:       strPtr(ChangelogStatusDraft),
		NotifyOnJoin: &notifyFalse,
		TitleJA:      "細かい修正",
		SummaryJA:    "軽微な不具合を修正しました。",
		BodyJA:       strPtr("詳細な補足"),
		TitleEN:      strPtr("Minor Fix"),
		SummaryEN:    strPtr("Fixed minor issues."),
	}, base.Add(5*time.Minute))
	if err != nil || !created || u1.NotifyOnJoin || u1.Version != "v1.0.1" {
		t.Fatalf("first upsert failed: entry=%+v created=%v err=%v", u1, created, err)
	}
	// Partial update omitting Version, Category, BodyJA, TitleEN, SummaryEN preserves them,
	// and publishing assigns publish_seq=3 (never reusing deleted publish_seq=2!).
	u2, created2, err := st.UpsertChangelogBySlug(ctx, "quiet-fix", ChangelogSlugUpsertInput{
		Status:    strPtr(ChangelogStatusPublished),
		TitleJA:   "細かい修正 v2",
		SummaryJA: "軽微な不具合を修正しました（追記）。",
	}, base.Add(6*time.Minute))
	if err != nil || created2 || u2.ID != u1.ID || u2.PublishSeq != 3 {
		t.Fatalf("second upsert failed (expected publish_seq=3): entry=%+v created=%v err=%v", u2, created2, err)
	}
	if u2.Version != "v1.0.1" || u2.Category != ChangelogCategoryFix || u2.BodyJA != "詳細な補足" || u2.TitleEN != "Minor Fix" || u2.SummaryEN != "Fixed minor issues." || u2.NotifyOnJoin {
		t.Fatalf("partial slug upsert must preserve omitted optional fields, got %+v", u2)
	}

	// Empty patch is rejected with ErrChangelogInvalidInput.
	if _, err := st.UpdateChangelog(ctx, u2.ID, ChangelogPatchInput{}, base.Add(7*time.Minute)); !errors.Is(err, ErrChangelogInvalidInput) {
		t.Fatalf("expected ErrChangelogInvalidInput for empty patch, got %v", err)
	}

	published, err := st.ListPublishedChangelog(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(published) != 2 || published[0].Slug != "quiet-fix" || published[1].Slug != "release-1" {
		t.Fatalf("unexpected published ordering: %+v", published)
	}

	// 7. Guild changelog read cursor: absent -> monotonic upsert -> safe rollback.
	seq, exists, err := st.GetGuildChangelogSeen(ctx, "g1")
	if err != nil || exists || seq != 0 {
		t.Fatalf("expected absent cursor, got seq=%d exists=%v err=%v", seq, exists, err)
	}
	if err := st.UpsertGuildChangelogSeen(ctx, "g1", 2, base); err != nil {
		t.Fatal(err)
	}
	// Monotonic: trying to write 1 must NOT move cursor backward.
	if err := st.UpsertGuildChangelogSeen(ctx, "g1", 1, base.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	seq, exists, err = st.GetGuildChangelogSeen(ctx, "g1")
	if err != nil || !exists || seq != 2 {
		t.Fatalf("expected cursor=2, got seq=%d exists=%v err=%v", seq, exists, err)
	}
	// Rollback when expected matches deletes newly inserted row.
	if err := st.RollbackGuildChangelogSeen(ctx, "g1", 2, 0, false, base.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	_, exists, err = st.GetGuildChangelogSeen(ctx, "g1")
	if err != nil || exists {
		t.Fatalf("expected cursor rolled back to absent, got exists=%v err=%v", exists, err)
	}

	// 8. GuildSettings.Locale persistence.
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
