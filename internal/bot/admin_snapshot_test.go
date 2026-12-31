package bot

import (
	"context"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/authz"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/session"
	"github.com/liria24/voicett/internal/store"
)

func TestAdminSnapshotsAndOwnerSync(t *testing.T) {
	t.Parallel()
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
	b.appID.Store(uint64(snowflake.ID(111111111111111111)))
	b.appSynced.Store(true)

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
	audibleKey := session.StreamSessionKey("ws-1", "sess-audible")
	silentKey := session.StreamSessionKey("ws-2", "sess-silent")
	b.coordinator.SetStreamSession(audibleKey, session.StreamDemand{WorkspaceID: "ws-1", Audible: true})
	b.coordinator.SetStreamSession(silentKey, session.StreamDemand{WorkspaceID: "ws-2", Audible: false})

	ov, err := b.AdminOverviewSnapshot(ctx)
	if err != nil {
		t.Fatalf("AdminOverviewSnapshot: %v", err)
	}
	if ov.TotalGuilds != 1 || ov.ActiveGuilds24h != 1 || ov.ActiveLiveSessions != 1 || ov.AudioCacheMaxBytes <= 0 || ov.Usage30d == nil || ov.Usage30d.Requests != 1 {
		t.Fatalf("unexpected overview snapshot: %+v", ov)
	}
	b.coordinator.RemoveStreamSession(audibleKey)
	b.coordinator.RemoveStreamSession(silentKey)
	ovIdle, err := b.AdminOverviewSnapshot(ctx)
	if err != nil {
		t.Fatalf("AdminOverviewSnapshot after live stream end: %v", err)
	}
	if ovIdle.ActiveLiveSessions != 0 {
		t.Fatalf("expected active_live_sessions=0 after removal, got %d", ovIdle.ActiveLiveSessions)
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
	expectedGuildKey := b.pseudonymizeDiscordGuild("12345")
	if guilds.TotalGuilds != 1 || len(guilds.Guilds) != 1 || guilds.Guilds[0].GuildKey != expectedGuildKey || guilds.Guilds[0].Requests != 1 {
		t.Fatalf("unexpected guilds snapshot: %+v", guilds)
	}
	if guilds.Guilds[0].LastActiveDay != time.Now().UTC().Format("2006-01-02") {
		t.Fatalf("unexpected last active day: %q", guilds.Guilds[0].LastActiveDay)
	}

	act, err := b.AdminDailyActivitySnapshot(ctx, 90)
	if err != nil {
		t.Fatalf("AdminDailyActivitySnapshot: %v", err)
	}
	if act.Days != 90 || act.TotalRequests < 1 || act.ActiveDays < 1 {
		t.Fatalf("unexpected daily activity snapshot: %+v", act)
	}

	b.SecurityTracker().SetBootID("test-boot")
	b.recordDMRejected(ownerID, "slash")
	if _, err := b.saveDictEntry(ctx, i18n.LocaleJA, "12345", ownerID.String(), "[", "bad", true, 100); err == nil {
		t.Fatalf("expected invalid regex error")
	}
	if _, err := b.saveDictEntry(ctx, i18n.LocaleJA, "12345", ownerID.String(), "test", "テスト", false, 100); err != nil {
		t.Fatalf("saveDictEntry valid: %v", err)
	}
	secSnap, err := b.AdminSecuritySnapshot(ctx)
	if err != nil {
		t.Fatalf("AdminSecuritySnapshot: %v", err)
	}
	if secSnap.BootID != "test-boot" || secSnap.Counters.DMRejected != 1 || secSnap.Counters.DictInvalidRegex != 1 || secSnap.Counters.DictMutations != 1 {
		t.Fatalf("unexpected security snapshot: %+v", secSnap)
	}
	// Verify zero raw guild/user IDs leak into security ring events and dict_mutation omits actor.
	for _, ev := range secSnap.RecentEvents {
		if ev.Target == "12345" || ev.Actor == ownerID.String() {
			t.Fatalf("security event leaked raw ID: %+v", ev)
		}
		if ev.Kind == "dict_mutation" && ev.Actor != "" {
			t.Fatalf("dict_mutation should not record actor: %+v", ev)
		}
	}
}
