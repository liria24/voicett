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

	recs, err := st.ListGuildAdminRecords(ctx)
	if err != nil {
		t.Fatalf("ListGuildAdminRecords: %v", err)
	}
	if recs["100"].DictCount != 1 || recs["100"].UserPrefCount != 2 || recs["200"].DefaultProvider != "chibi" {
		t.Fatalf("unexpected guild admin records: %+v", recs)
	}
}
