package store

import (
	"context"
	"testing"
	"time"
)

func TestFeedbackCRUDCountsAndFiltering(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()
	t0 := time.Unix(1750000000, 0).UTC()

	first, err := s.InsertFeedback(ctx, FeedbackEntry{
		Category:  FeedbackCategoryBug,
		Message:   "読み上げが途中で止まります",
		GuildID:   "g1",
		GuildName: "Server A",
		UserID:    "u1",
		UserName:  "alice",
		CreatedAt: t0,
	})
	if err != nil || first.ID <= 0 || first.Status != FeedbackStatusOpen {
		t.Fatalf("insert first feedback: %+v err=%v", first, err)
	}

	second, err := s.InsertFeedback(ctx, FeedbackEntry{
		Category:  "unknown-cat",
		Message:   "新しい声を追加してほしい",
		GuildID:   "g2",
		GuildName: "Server B",
		UserID:    "u2",
		UserName:  "bob",
		CreatedAt: t0.Add(time.Minute),
	})
	if err != nil || second.ID <= first.ID || second.Category != FeedbackCategoryOther {
		t.Fatalf("insert second feedback: %+v err=%v", second, err)
	}

	items, counts, err := s.ListFeedback(ctx, "all", 10)
	if err != nil {
		t.Fatalf("ListFeedback all: %v", err)
	}
	if counts.Open != 2 || counts.Resolved != 0 || counts.Total != 2 {
		t.Fatalf("unexpected counts: %+v", counts)
	}
	if len(items) != 2 || items[0].ID != second.ID || items[1].ID != first.ID {
		t.Fatalf("expected newest-first order, got %+v", items)
	}

	resolvedAt := t0.Add(2 * time.Minute)
	updated, err := s.UpdateFeedbackStatus(ctx, first.ID, FeedbackStatusResolved, resolvedAt)
	if err != nil || updated == nil || updated.Status != FeedbackStatusResolved || updated.ResolvedAt == nil || updated.ResolvedAt.Unix() != resolvedAt.Unix() {
		t.Fatalf("resolve feedback: %+v err=%v", updated, err)
	}

	openItems, counts2, err := s.ListFeedback(ctx, FeedbackStatusOpen, 10)
	if err != nil || len(openItems) != 1 || openItems[0].ID != second.ID || counts2.Open != 1 || counts2.Resolved != 1 || counts2.Total != 2 {
		t.Fatalf("ListFeedback open: items=%+v counts=%+v err=%v", openItems, counts2, err)
	}
	resItems, _, err := s.ListFeedback(ctx, FeedbackStatusResolved, 10)
	if err != nil || len(resItems) != 1 || resItems[0].ID != first.ID {
		t.Fatalf("ListFeedback resolved: items=%+v err=%v", resItems, err)
	}

	reopened, err := s.UpdateFeedbackStatus(ctx, first.ID, FeedbackStatusOpen, t0.Add(3*time.Minute))
	if err != nil || reopened == nil || reopened.Status != FeedbackStatusOpen || reopened.ResolvedAt != nil {
		t.Fatalf("reopen feedback: %+v err=%v", reopened, err)
	}

	missing, err := s.UpdateFeedbackStatus(ctx, 999999, FeedbackStatusResolved, t0)
	if err != nil || missing != nil {
		t.Fatalf("expected nil for missing feedback id, got %+v err=%v", missing, err)
	}
	if _, err := s.UpdateFeedbackStatus(ctx, first.ID, "invalid", t0); err == nil {
		t.Fatal("expected invalid status error")
	}
}
