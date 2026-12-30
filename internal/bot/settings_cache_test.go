package bot

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

func TestTTSSettingsCacheWarmAndInvalidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	guildID := snowflake.ID(600)
	userID := snowflake.ID(603)

	_ = st.UpsertGuildSettings(ctx, store.GuildSettings{
		GuildID: guildID.String(), DefaultProvider: speech.ProviderOpenJTalk, DefaultVoiceID: "mei_normal",
		SpeedScale: 1.0, VolumePercent: 100, MaxChars: 90, AutoReadTextInVoice: true,
	})
	_ = st.UpsertUserPref(ctx, store.UserPref{
		GuildID: guildID.String(), UserID: userID.String(), Provider: speech.ProviderVoicevox, StyleID: 21, SpeedScale: 1.1,
	})

	now := time.Unix(1750000000, 0).UTC()
	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: "http://127.0.0.1:1"}}, st, nil, nil)
	b.nowFn = func() time.Time { return now }
	b.pipeline.SetVoiceManager(fakeVoiceMgr{}, snowflake.ID(999))
	defer func() { _ = b.Shutdown(ctx) }()

	// Warm settings cache (including a negative lookup user).
	req, _, src, err := b.resolveUserSynthesisRequest(ctx, guildID.String(), userID.String())
	if err != nil || src != "guild_override" || req.StyleID != 21 {
		t.Fatalf("warm lookup: req=%+v src=%s err=%v", req, src, err)
	}
	if _, _, src2, err := b.resolveUserSynthesisRequest(ctx, guildID.String(), "9999"); err != nil || src2 != "guild_default" {
		t.Fatalf("warm negative lookup: src=%s err=%v", src2, err)
	}

	// Close DB reader: warm cache must still serve with 0 DB queries!
	_ = st.MainReader().Close()
	reqWarm, _, srcWarm, err := b.resolveUserSynthesisRequest(ctx, guildID.String(), userID.String())
	if err != nil || srcWarm != "guild_override" || reqWarm.StyleID != 21 {
		t.Fatalf("expected warm cache hit with closed reader, got req=%+v src=%s err=%v", reqWarm, srcWarm, err)
	}
	if _, _, srcNeg, err := b.resolveUserSynthesisRequest(ctx, guildID.String(), "9999"); err != nil || srcNeg != "guild_default" {
		t.Fatalf("expected negative cache hit with closed reader, got src=%s err=%v", srcNeg, err)
	}

	// Global user invalidation clears cached entries for userID.
	b.invalidateUserPref("", userID.String())
	if _, _, _, err := b.resolveUserSynthesisRequest(ctx, guildID.String(), userID.String()); err == nil {
		t.Fatal("expected DB error after global user invalidation with closed reader")
	}
	_ = st.Close(ctx)
}

func TestTTSSettingsCacheKeyScopedInvalidationAndLRU(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close(ctx)

	cache := newTTSSettingsCacheWithLimits(2, 2)

	// 1. Seed guilds A and B; invalidating A leaves B cached.
	defA, err := st.GetGuildSettings(ctx, "guild-a")
	if err != nil {
		t.Fatal(err)
	}
	defA.MaxChars = 60
	if err := st.UpsertGuildSettings(ctx, defA); err != nil {
		t.Fatal(err)
	}
	defB, err := st.GetGuildSettings(ctx, "guild-b")
	if err != nil {
		t.Fatal(err)
	}
	defB.MaxChars = 70
	if err := st.UpsertGuildSettings(ctx, defB); err != nil {
		t.Fatal(err)
	}

	gotA, err := cache.GetGuildSettings(ctx, st, "guild-a")
	if err != nil || gotA.MaxChars != 60 {
		t.Fatalf("guild-a got %+v err=%v", gotA, err)
	}
	gotB, err := cache.GetGuildSettings(ctx, st, "guild-b")
	if err != nil || gotB.MaxChars != 70 {
		t.Fatalf("guild-b got %+v err=%v", gotB, err)
	}

	// Update A and B in DB, invalidate ONLY A -> A refreshes, B stays cached at 70.
	defA.MaxChars = 80
	_ = st.UpsertGuildSettings(ctx, defA)
	defB.MaxChars = 90
	_ = st.UpsertGuildSettings(ctx, defB)
	cache.InvalidateGuild("guild-a")

	gotA2, _ := cache.GetGuildSettings(ctx, st, "guild-a")
	gotB2, _ := cache.GetGuildSettings(ctx, st, "guild-b")
	if gotA2.MaxChars != 80 {
		t.Fatalf("expected guild-a refreshed to 80, got %d", gotA2.MaxChars)
	}
	if gotB2.MaxChars != 70 {
		t.Fatalf("expected guild-b to remain cached at 70, got %d", gotB2.MaxChars)
	}

	// 2. LRU cap=2: accessing guild-a keeps guild-a, so inserting guild-c evicts guild-b (oldest).
	_, _ = cache.GetGuildSettings(ctx, st, "guild-a")
	_, _ = cache.GetGuildSettings(ctx, st, "guild-c")
	cache.mu.Lock()
	_, hasA := cache.guildMap["guild-a"]
	_, hasB := cache.guildMap["guild-b"]
	_, hasC := cache.guildMap["guild-c"]
	guildLen := cache.guildLRU.Len()
	guildInFlightLen := len(cache.guildInFlight)
	guildGenLen := len(cache.guildGen)
	cache.mu.Unlock()
	if guildLen != 2 || !hasA || hasB || !hasC {
		t.Fatalf("unexpected guild LRU state len=%d hasA=%v hasB=%v hasC=%v", guildLen, hasA, hasB, hasC)
	}
	if guildInFlightLen != 0 || guildGenLen != 0 {
		t.Fatalf("expected epoch maps cleaned up, inFlight=%d gen=%d", guildInFlightLen, guildGenLen)
	}

	// 3. Key-scoped and global user pref invalidation.
	_ = st.UpsertUserPref(ctx, store.UserPref{GuildID: "g1", UserID: "u1", Provider: speech.ProviderOpenJTalk, VoiceID: "mei_normal", SpeedScale: 1.0})
	_ = st.UpsertUserPref(ctx, store.UserPref{GuildID: "g2", UserID: "u2", Provider: speech.ProviderOpenJTalk, VoiceID: "takumi_normal", SpeedScale: 1.0})

	p1, err := cache.ResolveUserPref(ctx, st, "g1", "u1")
	if err != nil || p1 == nil || p1.VoiceID != "mei_normal" {
		t.Fatalf("u1 initial got %+v err=%v", p1, err)
	}
	p2, err := cache.ResolveUserPref(ctx, st, "g2", "u2")
	if err != nil || p2 == nil || p2.VoiceID != "takumi_normal" {
		t.Fatalf("u2 initial got %+v err=%v", p2, err)
	}

	_ = st.UpsertUserPref(ctx, store.UserPref{GuildID: "g1", UserID: "u1", Provider: speech.ProviderOpenJTalk, VoiceID: "mei_happy", SpeedScale: 1.0})
	_ = st.UpsertUserPref(ctx, store.UserPref{GuildID: "g2", UserID: "u2", Provider: speech.ProviderOpenJTalk, VoiceID: "takumi_happy", SpeedScale: 1.0})
	cache.InvalidateUser("g1", "u1")

	p1After, _ := cache.ResolveUserPref(ctx, st, "g1", "u1")
	p2After, _ := cache.ResolveUserPref(ctx, st, "g2", "u2")
	if p1After == nil || p1After.VoiceID != "mei_happy" {
		t.Fatalf("expected u1 refreshed to mei_happy, got %+v", p1After)
	}
	if p2After == nil || p2After.VoiceID != "takumi_normal" {
		t.Fatalf("expected u2 to stay cached at takumi_normal, got %+v", p2After)
	}

	// Global invalidation for u2 refreshes u2 across all guilds.
	cache.InvalidateUser("", "u2")
	p2Global, _ := cache.ResolveUserPref(ctx, st, "g2", "u2")
	if p2Global == nil || p2Global.VoiceID != "takumi_happy" {
		t.Fatalf("expected u2 refreshed globally to takumi_happy, got %+v", p2Global)
	}

	// 4. Concurrent reads/invalidations leave epoch maps empty and stay race-free.
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Go(func() {
			for j := 0; j < 20; j++ {
				if j%3 == 0 {
					cache.InvalidateGuild("guild-a")
					cache.InvalidateUser("g1", "u1")
				} else if j%5 == 0 {
					cache.InvalidateUser("", "u2")
				}
				_, _ = cache.GetGuildSettings(ctx, st, "guild-a")
				_, _ = cache.GetGuildSettings(ctx, st, "guild-b")
				_, _ = cache.ResolveUserPref(ctx, st, "g1", "u1")
				_, _ = cache.ResolveUserPref(ctx, st, "g2", "u2")
			}
		})
	}
	wg.Wait()

	cache.mu.Lock()
	leaks := len(cache.guildInFlight) + len(cache.guildGen) + len(cache.userKeyInFlight) + len(cache.userKeyGen) + len(cache.userGlobalInFlight) + len(cache.userGlobalGen)
	cache.mu.Unlock()
	if leaks != 0 {
		t.Fatalf("expected zero leaked epoch map entries, got %d", leaks)
	}
}

func TestOnGuildLeaveInvalidatesCachesAndPrewarms(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	b := NewBot(Config{}, st, nil, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	gid := snowflake.ID(777)
	gStr := gid.String()
	b.guildMeta.UpsertCacheGuild(discord.CacheGuild{Guild: discord.Guild{ID: gid, Name: "Leaving Guild"}})
	b.lastSeen.Record(gid, 10, 500)
	_, _ = b.loadGuildSettings(ctx, gStr)
	_ = b.dictCache.Get(ctx, gStr)

	b.onGuildLeave(&events.GuildLeave{GenericGuild: &events.GenericGuild{GuildID: gid}})

	if _, ok := b.guildMeta.Get(gid); ok {
		t.Fatal("expected guildMeta deleted on guild leave")
	}
	if snap := b.lastSeen.GuildSnapshot(gid); snap != nil {
		t.Fatalf("expected lastSeen deleted on guild leave, got %+v", snap)
	}
	// Verify settingsCache invalidated by mutating DB directly and checking cache misses & reloads.
	updated := b.defaultGuildSettings(gStr)
	updated.VolumePercent = 150
	if err := st.UpsertGuildSettings(ctx, updated); err != nil {
		t.Fatal(err)
	}
	reloaded, err := b.loadGuildSettings(ctx, gStr)
	if err != nil || reloaded.VolumePercent != 150 {
		t.Fatalf("expected settingsCache invalidated on guild leave (want vol=150), got %+v err=%v", reloaded, err)
	}
}
