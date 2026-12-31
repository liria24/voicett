package bot

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

func TestFeedbackSubmissionValidationCooldownAndAdminAPI(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close(ctx)

	now := time.Unix(1750000000, 0).UTC()
	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote}}, st, nil, nil)
	b.nowFn = func() time.Time { return now }
	defer func() { _ = b.Shutdown(ctx) }()

	guildID := snowflake.ID(123456)
	userID := snowflake.ID(789012)
	b.guildMeta.UpsertCacheGuild(discord.CacheGuild{
		Guild: discord.Guild{ID: guildID, Name: "Voice Guild"},
	})

	// Too short rejected without setting cooldown.
	if _, msg, err := b.submitFeedback(ctx, i18n.LocaleJA, guildID, userID, "alice", store.FeedbackCategoryBug, "abc"); err != nil || !strings.Contains(msg, "5 文字以上") {
		t.Fatalf("expected short feedback rejected, got msg=%q err=%v", msg, err)
	}

	// Too long (> 2000 runes) rejected without setting cooldown.
	if _, msg, err := b.submitFeedback(ctx, i18n.LocaleJA, guildID, userID, "alice", store.FeedbackCategoryBug, strings.Repeat("あ", store.MaxFeedbackMessageRunes+1)); err != nil || !strings.Contains(msg, "2000 文字以内") {
		t.Fatalf("expected oversized feedback rejected, got msg=%q err=%v", msg, err)
	}

	// Valid Markdown submission with CRLF newlines succeeds and normalizes line endings.
	saved, msg, err := b.submitFeedback(ctx, i18n.LocaleJA, guildID, userID, "Alice (@alice)", store.FeedbackCategoryBug, "## 再現手順\r\n- VC 切断後に再接続ができません\r\n`err`")
	if err != nil || saved.ID <= 0 || !strings.Contains(msg, "送信しました") {
		t.Fatalf("expected feedback saved, got saved=%+v msg=%q err=%v", saved, msg, err)
	}
	if strings.Contains(saved.Message, "\r") || saved.Message != "## 再現手順\n- VC 切断後に再接続ができません\n`err`" {
		t.Fatalf("expected CRLF normalized to LF in saved markdown feedback, got %q", saved.Message)
	}

	// Immediate second submission hits 30s cooldown.
	if _, msg2, err := b.submitFeedback(ctx, i18n.LocaleJA, guildID, userID, "Alice (@alice)", store.FeedbackCategoryFeature, "別のフィードバック本文です"); err != nil || !strings.Contains(msg2, "お待ちください") {
		t.Fatalf("expected cooldown message, got msg=%q err=%v", msg2, err)
	}

	// After 31 seconds cooldown expires.
	now = now.Add(31 * time.Second)
	saved2, _, err := b.submitFeedback(ctx, i18n.LocaleJA, guildID, userID, "Alice (@alice)", store.FeedbackCategoryFeature, "別のフィードバック本文です")
	if err != nil || saved2.ID <= saved.ID {
		t.Fatalf("expected second feedback saved after cooldown, got %+v err=%v", saved2, err)
	}

	list, err := b.AdminListFeedback(ctx, "open", 50)
	if err != nil || list.Counts.Open != 2 || len(list.Items) != 2 || list.Items[0].GuildKey != b.pseudonymizeDiscordGuildID(guildID) {
		t.Fatalf("unexpected AdminListFeedback: %+v err=%v", list, err)
	}

	upd, err := b.AdminUpdateFeedbackStatus(ctx, saved.ID, store.FeedbackStatusResolved)
	if err != nil || upd.Item.Status != store.FeedbackStatusResolved || upd.Counts.Open != 1 || upd.Counts.Resolved != 1 {
		t.Fatalf("unexpected AdminUpdateFeedbackStatus: %+v err=%v", upd, err)
	}

	if _, err := b.AdminUpdateFeedbackStatus(ctx, 999999, store.FeedbackStatusResolved); !errors.Is(err, ErrFeedbackNotFound) {
		t.Fatalf("expected ErrFeedbackNotFound, got %v", err)
	}
	if _, err := b.AdminUpdateFeedbackStatus(ctx, saved.ID, "bogus"); !errors.Is(err, ErrInvalidFeedbackStatus) {
		t.Fatalf("expected ErrInvalidFeedbackStatus, got %v", err)
	}
}

func TestFeedbackCooldownAtomicReservationAndRollback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b := NewBot(Config{}, st, nil, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	// Concurrent submissions from the same user: at most ONE may succeed (atomic reserve under feedbackLimiter.mu).
	var succeeded atomic.Int32
	var throttled atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, msg, subErr := b.submitFeedback(ctx, i18n.LocaleJA, 100, 42, "tester", store.FeedbackCategoryBug, "同時送信クールダウンテスト")
			if subErr != nil {
				t.Errorf("unexpected submit error: %v", subErr)
				return
			}
			if strings.Contains(msg, "送信しました") {
				succeeded.Add(1)
			} else if strings.Contains(msg, "連続送信はできません") {
				throttled.Add(1)
			}
		})
	}
	wg.Wait()
	if succeeded.Load() != 1 || throttled.Load() != 7 {
		t.Fatalf("expected exactly 1 success and 7 throttled, got success=%d throttled=%d", succeeded.Load(), throttled.Load())
	}

	// DB failure rolls back reserved cooldown so the user is not locked out after an error.
	_ = st.Close(ctx)
	if _, _, subErr := b.submitFeedback(ctx, i18n.LocaleJA, 100, 99, "tester2", store.FeedbackCategoryBug, "DBエラー時のロールバック確認"); subErr == nil {
		t.Fatal("expected error against closed store")
	}
	if b.feedbackLimiter.HasActive(99) {
		t.Fatal("expected failed InsertFeedback to roll back reserved cooldown")
	}
}

func TestFeedbackSubmissionInvalidatesAdminCache(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b := NewBot(Config{}, st, nil, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	var (
		invMu       sync.Mutex
		invalidated []string
	)
	b.SetAdminCacheInvalidator(func(prefix string) {
		invMu.Lock()
		invalidated = append(invalidated, prefix)
		invMu.Unlock()
	})

	if _, _, err := b.submitFeedback(ctx, i18n.LocaleJA, snowflake.ID(100), snowflake.ID(200), "tester", store.FeedbackCategoryBug, "test feedback"); err != nil {
		t.Fatalf("submitFeedback: %v", err)
	}
	invMu.Lock()
	got := append([]string(nil), invalidated...)
	invMu.Unlock()
	if len(got) != 1 || got[0] != "feedback:" {
		t.Fatalf("expected submitFeedback to invalidate admin feedback: cache, got %v", got)
	}
}
