package store

import (
	"context"
	"testing"
	"time"
)

func TestGuildUsageDailyAndAdminStats(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close(ctx)

	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	if err := st.UpsertGuildSettings(ctx, GuildSettings{
		GuildID:             "100",
		DefaultProvider:     "voicevox",
		AutoAssignVoice:     true,
		ReadVCMembersOnly:   true,
		AllowMemberDict:     true,
		AutoReadTextInVoice: true,
		UpdatedAt:           now,
	}); err != nil {
		t.Fatalf("UpsertGuildSettings 100: %v", err)
	}
	if err := st.UpsertGuildSettings(ctx, GuildSettings{
		GuildID:             "200",
		DefaultProvider:     "chibi",
		AutoAssignVoice:     false,
		ReadVCMembersOnly:   false,
		AllowMemberDict:     false,
		AutoReadTextInVoice: true,
		UpdatedAt:           now,
	}); err != nil {
		t.Fatalf("UpsertGuildSettings 200: %v", err)
	}

	if err := st.ReplaceSpeakerCatalog(ctx, []SpeakerCatalogEntry{
		{StyleID: 3, SpeakerName: "ずんだもん", StyleName: "ノーマル"},
	}, now); err != nil {
		t.Fatalf("ReplaceSpeakerCatalog: %v", err)
	}
	if err := st.UpsertUserPref(ctx, UserPref{
		GuildID:    "100",
		UserID:     "u1",
		Provider:   "voicevox",
		StyleID:    3,
		SpeedScale: 1.0,
		UpdatedAt:  now,
	}); err != nil {
		t.Fatalf("UpsertUserPref u1: %v", err)
	}
	if err := st.UpsertUserPref(ctx, UserPref{
		GuildID:    "100",
		UserID:     "u2",
		Provider:   "voicevox",
		StyleID:    3,
		SpeedScale: 1.0,
		IsAuto:     true,
		UpdatedAt:  now,
	}); err != nil {
		t.Fatalf("UpsertUserPref u2: %v", err)
	}
	if _, err := st.UpsertDictEntry(ctx, DictEntry{
		GuildID:     "100",
		Pattern:     "w",
		Replacement: "わら",
		Priority:    100,
		UpdatedAt:   now,
	}); err != nil {
		t.Fatalf("UpsertDictEntry: %v", err)
	}

	if err := st.UpsertGuildUsageDaily(ctx, []GuildUsageDailyRow{
		{DayUTC: "2026-12-22", GuildID: "100", Requests: 10, CacheHits: 4, Errors: 1, AudioMsSum: 20000, ActiveVCSeconds: 600},
		{DayUTC: "2026-12-23", GuildID: "100", Requests: 5, CacheHits: 3, Errors: 0, AudioMsSum: 9000, ActiveVCSeconds: 300},
		{DayUTC: "2026-12-23", GuildID: "200", Requests: 2, CacheHits: 1, Errors: 0, AudioMsSum: 4000, ActiveVCSeconds: 120},
	}); err != nil {
		t.Fatalf("UpsertGuildUsageDaily 1: %v", err)
	}
	// Upsert again on same (day_utc, guild_id) should accumulate.
	if err := st.UpsertGuildUsageDaily(ctx, []GuildUsageDailyRow{
		{DayUTC: "2026-12-23", GuildID: "100", Requests: 3, CacheHits: 1, Errors: 0, AudioMsSum: 3000, ActiveVCSeconds: 60},
	}); err != nil {
		t.Fatalf("UpsertGuildUsageDaily 2: %v", err)
	}

	aggs, err := st.QueryGuildUsageSince(ctx, "2026-12-22")
	if err != nil {
		t.Fatalf("QueryGuildUsageSince: %v", err)
	}
	if len(aggs) != 2 || aggs[0].GuildID != "100" || aggs[0].Requests != 18 || aggs[0].CacheHits != 8 || aggs[0].ActiveVCSeconds != 960 {
		t.Fatalf("unexpected guild usage aggregates: %+v", aggs)
	}

	pruned, err := st.PruneGuildUsageDaily(ctx, "2026-12-23")
	if err != nil || pruned != 1 {
		t.Fatalf("PruneGuildUsageDaily = (%d, %v), want (1, nil)", pruned, err)
	}

	stats, err := st.QueryAdminStoreStats(ctx)
	if err != nil {
		t.Fatalf("QueryAdminStoreStats: %v", err)
	}
	if stats.ConfiguredGuilds != 2 || stats.AutoAssignGuilds != 1 || stats.TotalUserPrefs != 2 ||
		stats.ManualUserPrefs != 1 || stats.AutoUserPrefs != 1 || stats.TotalDictEntries != 1 {
		t.Fatalf("unexpected admin store stats: %+v", stats)
	}
	if len(stats.PopularVoices) != 1 || stats.PopularVoices[0].Label != "ずんだもん（ノーマル）" || stats.PopularVoices[0].UserCount != 2 {
		t.Fatalf("unexpected popular voices: %+v", stats.PopularVoices)
	}

	knownIDs, err := st.ListKnownGuildIDs(ctx)
	if err != nil {
		t.Fatalf("ListKnownGuildIDs: %v", err)
	}
	if len(knownIDs) != 2 {
		t.Fatalf("expected 2 known guild IDs, got %v", knownIDs)
	}

	recs, err := st.ListGuildAdminRecordsForIDs(ctx, knownIDs)
	if err != nil {
		t.Fatalf("ListGuildAdminRecordsForIDs(all): %v", err)
	}
	if recs["100"].DictCount != 1 || recs["100"].UserPrefCount != 2 || recs["200"].DefaultProvider != "chibi" {
		t.Fatalf("unexpected guild admin records: %+v", recs)
	}

	subsetRecs, err := st.ListGuildAdminRecordsForIDs(ctx, []string{"100"})
	if err != nil {
		t.Fatalf("ListGuildAdminRecordsForIDs: %v", err)
	}
	if len(subsetRecs) != 1 || subsetRecs["100"].DictCount != 1 || subsetRecs["100"].UserPrefCount != 2 {
		t.Fatalf("unexpected subset guild admin records: %+v", subsetRecs)
	}

	// Add an older 15-day-ago row for guild 300 to test 24h / 7d / 30d window slicing in QueryGuildActivityOverview.
	if err := st.UpsertGuildUsageDaily(ctx, []GuildUsageDailyRow{
		{DayUTC: "2026-12-10", GuildID: "300", Requests: 40, CacheHits: 10, Errors: 0, AudioMsSum: 80000, ActiveVCSeconds: 1800},
		{DayUTC: "2026-12-19", GuildID: "200", Requests: 7, CacheHits: 2, Errors: 0, AudioMsSum: 14000, ActiveVCSeconds: 420},
	}); err != nil {
		t.Fatalf("UpsertGuildUsageDaily older rows: %v", err)
	}
	ov, err := st.QueryGuildActivityOverview(ctx, "2026-12-23", "2026-12-17", "2026-11-24")
	if err != nil {
		t.Fatalf("QueryGuildActivityOverview: %v", err)
	}
	if len(ov.ActiveGuilds24h) != 2 {
		t.Fatalf("expected 2 active guilds in 24h (100, 200), got %v", ov.ActiveGuilds24h)
	}
	if len(ov.ActiveGuilds7d) != 2 {
		t.Fatalf("expected 2 active guilds in 7d (100, 200), got %v", ov.ActiveGuilds7d)
	}
	// Remaining 2026-12-23 rows: 100 (8 req, 360s) + 200 (2 req, 120s) + 2026-12-19: 200 (7 req, 420s) + 2026-12-10: 300 (40 req, 1800s)
	if ov.Requests30d != 57 || ov.ActiveVCSeconds30 != 2700 {
		t.Fatalf("unexpected 30d totals: req=%d vc=%d want req=57 vc=2700", ov.Requests30d, ov.ActiveVCSeconds30)
	}
}
