package store

import (
	"context"
	"testing"
	"time"
)

func TestTelemetryRollupUpsertQueryAndPrune(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()
	now := time.Unix(1750003200, 0).UTC()
	old := now.Add(-100 * 24 * time.Hour)

	if err := s.InsertTelemetryRollup(ctx, []TelemetryRollupRow{
		{
			WindowStart:     old.Unix(),
			WindowSeconds:   3600,
			Provider:        "openjtalk",
			Requests:        5,
			PeakActiveVCs:   1,
			PeakParentRSSMB: 50.5,
		},
		{
			WindowStart:       now.Unix(),
			WindowSeconds:     1800,
			Provider:          "voicevox",
			Requests:          10,
			CacheHits:         4,
			Errors:            1,
			SynthMsSum:        1200,
			AudioMsSum:        2400,
			LoadMsSum:         300,
			VVMLoads:          1,
			VVMEvictions:      2,
			P50Ms:             150,
			P95Ms:             400,
			PeakActiveVCs:     2,
			PeakParentRSSMB:   64.0,
			PeakVoicevoxRSSMB: 310.0,
		},
	}); err != nil {
		t.Fatalf("InsertTelemetryRollup initial: %v", err)
	}

	if err := s.InsertTelemetryRollup(ctx, []TelemetryRollupRow{
		{
			WindowStart:       now.Unix(),
			WindowSeconds:     3600,
			Provider:          "voicevox",
			Requests:          6,
			CacheHits:         2,
			SynthMsSum:        800,
			AudioMsSum:        1600,
			VVMEvictions:      1,
			P50Ms:             120,
			P95Ms:             600,
			PeakActiveVCs:     3,
			PeakParentRSSMB:   72.5,
			PeakVoicevoxRSSMB: 280.0,
		},
	}); err != nil {
		t.Fatalf("InsertTelemetryRollup upsert: %v", err)
	}

	rows, err := s.QueryTelemetryRollup(ctx, now.Add(-time.Hour))
	if err != nil {
		t.Fatalf("QueryTelemetryRollup: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected 1 recent row, got %+v", rows)
	}
	r := rows[0]
	if r.Requests != 16 || r.CacheHits != 6 || r.Errors != 1 || r.VVMEvictions != 3 ||
		r.WindowSeconds != 3600 || r.P50Ms != 150 || r.P95Ms != 600 ||
		r.PeakActiveVCs != 3 || r.PeakParentRSSMB != 72.5 || r.PeakVoicevoxRSSMB != 310.0 {
		t.Fatalf("unexpected accumulated row: %+v", r)
	}

	deleted, err := s.PruneTelemetryRollup(ctx, now.Add(-90*24*time.Hour))
	if err != nil || deleted != 1 {
		t.Fatalf("PruneTelemetryRollup = (%d, %v), want (1, nil)", deleted, err)
	}
}

func TestDailyActivityQueries(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()

	if err := s.UpsertGuildUsageDaily(ctx, []GuildUsageDailyRow{
		{DayUTC: "2026-12-22", GuildID: "g1", Requests: 12, CacheHits: 4, AudioMsSum: 2000, ActiveVCSeconds: 600},
		{DayUTC: "2026-12-22", GuildID: "g2", Requests: 8, CacheHits: 2, AudioMsSum: 1000, ActiveVCSeconds: 300},
		{DayUTC: "2026-12-23", GuildID: "g1", Requests: 5, CacheHits: 1, AudioMsSum: 500, ActiveVCSeconds: 120},
	}); err != nil {
		t.Fatalf("UpsertGuildUsageDaily: %v", err)
	}
	activity, err := s.QueryDailyActivitySince(ctx, "2026-12-20")
	if err != nil {
		t.Fatalf("QueryDailyActivitySince: %v", err)
	}
	if len(activity) != 2 || activity[0].DayUTC != "2026-12-22" || activity[0].Requests != 20 || activity[0].ActiveGuilds != 2 || activity[1].Requests != 5 {
		t.Fatalf("unexpected daily activity: %+v", activity)
	}
}
