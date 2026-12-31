package store

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

func TestPrivacyHasherAndPersistentKey(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close(ctx) }()

	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	key1, err := st.GetOrCreatePrivacyHMACKey(ctx, now)
	if err != nil {
		t.Fatalf("GetOrCreatePrivacyHMACKey #1: %v", err)
	}
	if len(key1) < 32 {
		t.Fatalf("expected >= 32 byte key, got %d", len(key1))
	}
	key2, err := st.GetOrCreatePrivacyHMACKey(ctx, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("GetOrCreatePrivacyHMACKey #2: %v", err)
	}
	if !bytes.Equal(key1, key2) {
		t.Fatalf("expected persisted key to remain stable across calls")
	}

	h, err := NewPrivacyHasher(key1)
	if err != nil {
		t.Fatalf("NewPrivacyHasher: %v", err)
	}

	dg := h.Hash(SubjectTypeDiscordGuild, "123456789012345678")
	du := h.Hash(SubjectTypeDiscordUser, "123456789012345678")
	sa := h.Hash(SubjectTypeStreamAccount, "user_abc123")
	sc := h.HashStreamSubject(SubjectTypeStreamSource, "twitch", "998877")
	sv := h.HashStreamSubject(SubjectTypeStreamViewer, "youtube", "UC1234567890")

	if !IsPseudonymousKey(SubjectTypeDiscordGuild, dg) || !strings.HasPrefix(dg, "dg_") {
		t.Fatalf("unexpected guild key: %q", dg)
	}
	if !IsPseudonymousKey(SubjectTypeDiscordUser, du) || !strings.HasPrefix(du, "du_") {
		t.Fatalf("unexpected user key: %q", du)
	}
	if dg[3:] == du[3:] {
		t.Fatalf("expected domain separation between guild and user hashes")
	}
	if !IsPseudonymousKey(SubjectTypeStreamAccount, sa) || !strings.HasPrefix(sa, "sa_") {
		t.Fatalf("unexpected stream account key: %q", sa)
	}
	if !IsPseudonymousKey(SubjectTypeStreamSource, sc) || !strings.HasPrefix(sc, "sc_") {
		t.Fatalf("unexpected stream source key: %q", sc)
	}
	if !IsPseudonymousKey(SubjectTypeStreamViewer, sv) || !strings.HasPrefix(sv, "sv_") {
		t.Fatalf("unexpected stream viewer key: %q", sv)
	}
	if h.Hash(SubjectTypeDiscordGuild, "123456789012345678") != dg {
		t.Fatalf("expected deterministic hash output")
	}
	if strings.Contains(dg, "123456789012345678") {
		t.Fatalf("pseudonymous key must not contain raw ID")
	}

	// Double-prefix normalization and malformed prefix rejection.
	if norm, err := NormalizeStreamSubject("twitch", "twitch:998877"); err != nil || norm != "twitch:998877" {
		t.Fatalf("expected double-prefix to normalize cleanly, got (%q, %v)", norm, err)
	}
	if h.HashStreamSubject(SubjectTypeStreamSource, "twitch", "twitch:998877") != sc {
		t.Fatalf("expected double-prefixed raw_id to match single-prefixed hash")
	}
	if _, err := NormalizeStreamSubject("twitch", "youtube:998877"); err == nil {
		t.Fatalf("expected mismatched platform prefix to be rejected")
	}
	if _, err := NormalizeStreamSubject("twitch", "foo:bar"); err == nil {
		t.Fatalf("expected unexpected colon inside stream ID to be rejected")
	}
	if _, err := NormalizeStreamSubject("twitch", "twitch:"); err == nil {
		t.Fatalf("expected empty ID after platform prefix to be rejected")
	}
}

func TestModerationBansCRUDAndExpiry(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close(ctx) }()

	key, err := st.GetOrCreatePrivacyHMACKey(ctx, time.Now().UTC())
	if err != nil {
		t.Fatalf("GetOrCreatePrivacyHMACKey: %v", err)
	}
	h, err := NewPrivacyHasher(key)
	if err != nil {
		t.Fatalf("NewPrivacyHasher: %v", err)
	}

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	past := now.Add(-time.Hour)
	future := now.Add(24 * time.Hour)

	userKey := h.Hash(SubjectTypeDiscordUser, "42424242")
	guildKey := h.Hash(SubjectTypeDiscordGuild, "99999999")

	// Reject raw IDs directly in store.
	if _, err := st.UpsertModerationBan(ctx, ModerationBan{
		TargetType:  SubjectTypeDiscordUser,
		SubjectHash: "42424242",
		Scope:       BanScopeFeedback,
		CreatedAt:   now,
	}); err == nil {
		t.Fatalf("expected raw ID to be rejected by UpsertModerationBan")
	}

	b1, err := st.UpsertModerationBan(ctx, ModerationBan{
		TargetType:  SubjectTypeDiscordUser,
		SubjectHash: userKey,
		Scope:       BanScopeFeedback,
		Reason:      "spam",
		CreatedBy:   "owner1",
		CreatedAt:   now,
		ExpiresAt:   &past,
	})
	if err != nil {
		t.Fatalf("UpsertModerationBan b1: %v", err)
	}
	b2, err := st.UpsertModerationBan(ctx, ModerationBan{
		TargetType:  SubjectTypeDiscordGuild,
		SubjectHash: guildKey,
		Scope:       BanScopeAll,
		Reason:      "abuse",
		CreatedBy:   "owner1",
		CreatedAt:   now,
		ExpiresAt:   &future,
	})
	if err != nil {
		t.Fatalf("UpsertModerationBan b2: %v", err)
	}

	active, err := st.ListModerationBans(ctx, "", false, now)
	if err != nil {
		t.Fatalf("ListModerationBans active: %v", err)
	}
	if len(active) != 1 || active[0].ID != b2.ID {
		t.Fatalf("expected only active ban b2, got %+v", active)
	}

	all, err := st.ListModerationBans(ctx, "", true, now)
	if err != nil {
		t.Fatalf("ListModerationBans all: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("expected 2 bans including expired, got %d", len(all))
	}

	pruned, err := st.PruneExpiredModerationBans(ctx, now)
	if err != nil {
		t.Fatalf("PruneExpiredModerationBans: %v", err)
	}
	if pruned != 1 {
		t.Fatalf("expected 1 expired ban pruned, got %d", pruned)
	}

	deleted, err := st.DeleteModerationBan(ctx, b2.ID)
	if err != nil || !deleted {
		t.Fatalf("DeleteModerationBan b2: deleted=%v err=%v", deleted, err)
	}
	deletedAgain, err := st.DeleteModerationBan(ctx, b1.ID)
	if err != nil || deletedAgain {
		t.Fatalf("expected already-pruned b1 delete to return false, got deleted=%v err=%v", deletedAgain, err)
	}
}

func TestRetentionGuildDepartureAndFeedbackLifecycle(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close(ctx) }()

	key, err := st.GetOrCreatePrivacyHMACKey(ctx, time.Now().UTC())
	if err != nil {
		t.Fatalf("GetOrCreatePrivacyHMACKey: %v", err)
	}
	h, err := NewPrivacyHasher(key)
	if err != nil {
		t.Fatalf("NewPrivacyHasher: %v", err)
	}

	base := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)

	// Seed two guilds: g1 leaves and expires (>30d), g2 leaves then re-joins.
	for _, gid := range []string{"1001", "1002"} {
		cfg := GuildSettings{
			GuildID:             gid,
			DefaultProvider:     "voicevox",
			StyleID:             3,
			SpeedScale:          1.0,
			VolumePercent:       100,
			MaxChars:            60,
			AutoReadTextInVoice: true,
			AllowMemberDict:     true,
		}
		if err := st.UpsertGuildSettings(ctx, cfg); err != nil {
			t.Fatalf("UpsertGuildSettings(%s): %v", gid, err)
		}
		if _, err := st.UpsertDictEntry(ctx, DictEntry{GuildID: gid, Pattern: "w", Replacement: "わら", Priority: 100}); err != nil {
			t.Fatalf("UpsertDictEntry(%s): %v", gid, err)
		}
		if err := st.UpsertUserPref(ctx, UserPref{GuildID: gid, UserID: "u1", Provider: "voicevox", StyleID: 3, SpeedScale: 1.0}); err != nil {
			t.Fatalf("UpsertUserPref(%s): %v", gid, err)
		}
		if err := st.UpsertGuildUsageDaily(ctx, []GuildUsageDailyRow{{DayUTC: "2026-06-01", GuildID: gid, Requests: 5}}); err != nil {
			t.Fatalf("UpsertGuildUsageDaily(%s): %v", gid, err)
		}
	}
	// Seed global user pref (guild_id = '') that must NEVER be purged by guild departure.
	if err := st.UpsertUserPref(ctx, UserPref{GuildID: "", UserID: "u1", Provider: "voicevox", StyleID: 8, SpeedScale: 1.1}); err != nil {
		t.Fatalf("UpsertUserPref global: %v", err)
	}

	if err := st.RecordGuildDeparture(ctx, "1001", base); err != nil {
		t.Fatalf("RecordGuildDeparture 1001: %v", err)
	}
	if err := st.RecordGuildDeparture(ctx, "1002", base); err != nil {
		t.Fatalf("RecordGuildDeparture 1002: %v", err)
	}
	if err := st.ClearGuildDeparture(ctx, "1002"); err != nil {
		t.Fatalf("ClearGuildDeparture 1002: %v", err)
	}

	// Before 30d grace period elapses, nothing should be purged.
	if purged, err := st.PurgeDepartedGuilds(ctx, base.Add(29*24*time.Hour).Add(-GuildDepartureGracePeriod)); err != nil || purged != 0 {
		t.Fatalf("expected 0 purged before 30d, got purged=%d err=%v", purged, err)
	}

	// After 30d grace period, g1 is purged while g2 and global user pref remain intact.
	purged, err := st.PurgeDepartedGuilds(ctx, base.Add(31*24*time.Hour).Add(-GuildDepartureGracePeriod))
	if err != nil || purged != 1 {
		t.Fatalf("expected 1 guild purged, got purged=%d err=%v", purged, err)
	}

	known, err := st.ListKnownGuildIDs(ctx)
	if err != nil {
		t.Fatalf("ListKnownGuildIDs: %v", err)
	}
	for _, gid := range known {
		if gid == "1001" {
			t.Fatalf("expected departed guild 1001 to be purged from all guild tables")
		}
	}
	if pref, err := st.GetUserPref(ctx, "", "u1"); err != nil || pref == nil {
		t.Fatalf("expected global user pref to remain intact, pref=%v err=%v", pref, err)
	}
	if pref, err := st.GetUserPref(ctx, "1001", "u1"); err != nil || pref != nil {
		t.Fatalf("expected guild-scoped pref for 1001 to be deleted, pref=%v err=%v", pref, err)
	}
	if pref, err := st.GetUserPref(ctx, "1002", "u1"); err != nil || pref == nil {
		t.Fatalf("expected rejoined guild 1002 pref to remain intact, pref=%v err=%v", pref, err)
	}

	// Test legacy feedback backfill + 90d resolved auto-prune + manual delete.
	legacy, err := st.InsertFeedback(ctx, FeedbackEntry{
		Category:  FeedbackCategoryBug,
		Message:   "legacy raw entry",
		GuildID:   "1002",
		GuildName: "My Server",
		UserID:    "55555",
		UserName:  "Alice",
		CreatedAt: base,
	})
	if err != nil {
		t.Fatalf("InsertFeedback legacy: %v", err)
	}
	updatedCount, err := st.BackfillPseudonymizeFeedback(ctx, h)
	if err != nil || updatedCount != 1 {
		t.Fatalf("BackfillPseudonymizeFeedback: count=%d err=%v", updatedCount, err)
	}
	// Second run must be a no-op.
	if updatedCount2, err := st.BackfillPseudonymizeFeedback(ctx, h); err != nil || updatedCount2 != 0 {
		t.Fatalf("expected idempotent backfill, count=%d err=%v", updatedCount2, err)
	}
	items, _, err := st.ListFeedback(ctx, "all", 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("ListFeedback: len=%d err=%v", len(items), err)
	}
	if items[0].GuildName != "" || items[0].UserName != "" {
		t.Fatalf("expected cleared names, got guild=%q user=%q", items[0].GuildName, items[0].UserName)
	}
	if items[0].GuildID != h.Hash(SubjectTypeDiscordGuild, "1002") || items[0].UserID != h.Hash(SubjectTypeDiscordUser, "55555") {
		t.Fatalf("expected HMAC keys in feedback row, got guild=%q user=%q", items[0].GuildID, items[0].UserID)
	}

	// Resolve legacy entry and verify 90d prune.
	if _, err := st.UpdateFeedbackStatus(ctx, legacy.ID, FeedbackStatusResolved, base); err != nil {
		t.Fatalf("UpdateFeedbackStatus: %v", err)
	}
	openItem, err := st.InsertFeedback(ctx, FeedbackEntry{
		Category:  FeedbackCategoryFeature,
		Message:   "open item",
		GuildID:   h.Hash(SubjectTypeDiscordGuild, "1002"),
		UserID:    h.Hash(SubjectTypeDiscordUser, "55555"),
		CreatedAt: base,
	})
	if err != nil {
		t.Fatalf("InsertFeedback openItem: %v", err)
	}
	if n, err := st.PruneResolvedFeedback(ctx, base.Add(91*24*time.Hour).Add(-ResolvedFeedbackRetentionPeriod)); err != nil || n != 1 {
		t.Fatalf("expected 1 resolved feedback pruned, got n=%d err=%v", n, err)
	}
	if deleted, err := st.DeleteFeedback(ctx, openItem.ID); err != nil || !deleted {
		t.Fatalf("DeleteFeedback openItem: deleted=%v err=%v", deleted, err)
	}
	counts, err := st.CountFeedback(ctx)
	if err != nil || counts.Total != 0 {
		t.Fatalf("expected 0 remaining feedback rows, got %+v err=%v", counts, err)
	}
}
