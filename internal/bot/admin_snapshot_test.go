package bot

import (
	"context"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/authz"
	"github.com/liria24/voicett/internal/store"
)

func TestAdminSnapshotsAndOwnerSync(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close(ctx)

	ownerID := snowflake.ID(777777777777777777)
	az := authz.NewAuthorizer([]snowflake.ID{ownerID})
	b := NewBot(Config{}, st, az, nil)
	defer func() {
		_ = b.Shutdown(ctx)
	}()

	// Simulate Application sync adding a Team Admin.
	teamAdminID := snowflake.ID(888888888888888888)
	az.SyncApplication(&discord.Application{
		ID: snowflake.ID(111111111111111111),
		Team: &discord.Team{
			OwnerID: ownerID,
			Members: []discord.TeamMember{
				{
					MembershipState: discord.MembershipStateAccepted,
					Role:            discord.TeamRoleAdmin,
					User:            discord.User{ID: teamAdminID},
				},
			},
		},
	})
	b.mu.Lock()
	b.appID = snowflake.ID(111111111111111111)
	b.appSynced = true
	b.mu.Unlock()

	owners, err := b.AdminOwnersSnapshot(ctx)
	if err != nil {
		t.Fatalf("AdminOwnersSnapshot: %v", err)
	}
	if !owners.Synced || owners.ApplicationID != "111111111111111111" || len(owners.OwnerIDs) != 2 {
		t.Fatalf("unexpected owners snapshot: %+v", owners)
	}

	b.guildMeta.UpsertCacheGuild(discord.CacheGuild{
		Guild:       discord.Guild{ID: snowflake.ID(12345), Name: "Test Guild"},
		MemberCount: 42,
	})
	b.telemetry.RecordForGuild("12345", "voicevox", false, nil, 150, nil, nil)
	b.telemetry.ObserveGuildSessionJoined("12345")

	ov, err := b.AdminOverviewSnapshot(ctx)
	if err != nil {
		t.Fatalf("AdminOverviewSnapshot: %v", err)
	}
	if ov.TotalGuilds != 1 || ov.ActiveGuilds24h != 1 || ov.AudioCacheMaxBytes <= 0 {
		t.Fatalf("unexpected overview snapshot: %+v", ov)
	}

	ts, err := b.AdminTimeSeriesSnapshot(ctx, "7d")
	if err != nil {
		t.Fatalf("AdminTimeSeriesSnapshot: %v", err)
	}
	if ts.Range != "7d" || len(ts.Buckets) != 1 || ts.Buckets[0].Requests != 1 {
		t.Fatalf("unexpected timeseries snapshot: %+v", ts)
	}

	guilds, err := b.AdminGuildsSnapshot(ctx, "24h", 10)
	if err != nil {
		t.Fatalf("AdminGuildsSnapshot: %v", err)
	}
	if guilds.TotalGuilds != 1 || len(guilds.Guilds) != 1 || guilds.Guilds[0].Name != "Test Guild" || guilds.Guilds[0].Requests != 1 {
		t.Fatalf("unexpected guilds snapshot: %+v", guilds)
	}
	if guilds.Guilds[0].LastActiveDay != time.Now().UTC().Format("2006-01-02") {
		t.Fatalf("unexpected last active day: %q", guilds.Guilds[0].LastActiveDay)
	}

	// Uptime snapshot: seed 2 hours (1 full operational, 1 with 30m downtime) and verify status classification.
	now := time.Date(2026, 12, 23, 12, 30, 0, 0, time.UTC)
	b.nowFn = func() time.Time { return now }
	hStart := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	if err := st.UpsertUptimeHourly(ctx, store.UptimeHourlyRow{
		HourStart:     hStart.Unix(),
		OnlineSamples: 60,
		FirstSampleAt: hStart.Unix(),
	}); err != nil {
		t.Fatalf("seed uptime h0: %v", err)
	}
	if err := st.UpsertUptimeHourly(ctx, store.UptimeHourlyRow{
		HourStart:     hStart.Add(time.Hour).Unix(),
		OnlineSamples: 30,
		FirstSampleAt: hStart.Add(time.Hour).Unix(),
	}); err != nil {
		t.Fatalf("seed uptime h1: %v", err)
	}
	if err := st.UpsertUptimeHourly(ctx, store.UptimeHourlyRow{
		HourStart:     hStart.Add(2 * time.Hour).Unix(),
		OnlineSamples: 30,
		FirstSampleAt: hStart.Add(2 * time.Hour).Unix(),
	}); err != nil {
		t.Fatalf("seed uptime h2: %v", err)
	}

	up, err := b.AdminUptimeSnapshot(ctx, "72h")
	if err != nil {
		t.Fatalf("AdminUptimeSnapshot: %v", err)
	}
	if !up.HasData || len(up.Buckets) != 72 || up.TotalDowntimeMinutes != 30 {
		t.Fatalf("unexpected uptime snapshot: hasData=%v buckets=%d down=%d", up.HasData, len(up.Buckets), up.TotalDowntimeMinutes)
	}
	if up.Buckets[69].Status != "operational" || up.Buckets[70].Status != "down" || up.Buckets[71].Status != "operational" || up.Buckets[0].Status != "no_data" {
		t.Fatalf("unexpected uptime statuses: [0]=%s [69]=%s [70]=%s [71]=%s",
			up.Buckets[0].Status, up.Buckets[69].Status, up.Buckets[70].Status, up.Buckets[71].Status)
	}

	act, err := b.AdminDailyActivitySnapshot(ctx, 90)
	if err != nil {
		t.Fatalf("AdminDailyActivitySnapshot: %v", err)
	}
	if act.Days != 90 || act.TotalRequests < 1 || act.ActiveDays < 1 {
		t.Fatalf("unexpected daily activity snapshot: %+v", act)
	}
}
