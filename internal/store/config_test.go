package store

import (
	"context"
	"testing"
	"time"
)

func TestGuildSettingsDefaultAndPersistence(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()

	var version int
	if err := s.MainReader().QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations;`).Scan(&version); err != nil {
		t.Fatalf("query voicett.db schema_migrations: %v", err)
	}
	expectedVersion := mainMigrations[len(mainMigrations)-1].version
	if version != expectedVersion {
		t.Fatalf("expected voicett.db schema_migrations version %d, got %d", expectedVersion, version)
	}

	var cacheVersion int
	if err := s.CacheReader().QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations;`).Scan(&cacheVersion); err != nil {
		t.Fatalf("query audio_cache.db schema_migrations: %v", err)
	}
	if cacheVersion != 2 {
		t.Fatalf("expected audio_cache.db schema_migrations version 2, got %d", cacheVersion)
	}
	if got := s.MainReader().Stats().MaxOpenConnections; got != mainReaderMaxConns {
		t.Fatalf("expected MainReader MaxOpenConnections=%d, got %d", mainReaderMaxConns, got)
	}
	if got := s.CacheReader().Stats().MaxOpenConnections; got != audioReaderMaxConns {
		t.Fatalf("expected CacheReader MaxOpenConnections=%d, got %d", audioReaderMaxConns, got)
	}

	errCh := make(chan error, 8)
	for range 4 {
		go func() {
			var v int
			errCh <- s.MainReader().QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations;`).Scan(&v)
		}()
		go func() {
			var v int
			errCh <- s.CacheReader().QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations;`).Scan(&v)
		}()
	}
	for range 8 {
		if qErr := <-errCh; qErr != nil {
			t.Fatalf("concurrent reader query failed: %v", qErr)
		}
	}

	def, err := s.GetGuildSettings(ctx, "guild-new")
	if err != nil {
		t.Fatalf("GetGuildSettings default: %v", err)
	}
	if def.DefaultProvider != "voicevox" || def.DefaultVoiceID != "mei_normal" || def.AutoAssignVoice ||
		def.StyleID != 3 || def.SpeedScale != 1.0 || def.VolumePercent != 100 || def.MaxChars != 90 || !def.AutoReadTextInVoice ||
		def.ReadVCMembersOnly || !def.AllowMemberDict {
		t.Fatalf("unexpected defaults: %+v", def)
	}

	existing := def
	existing.GuildID = "guild-existing-ojt"
	existing.DefaultProvider = "openjtalk"
	if err := s.UpsertGuildSettings(ctx, existing); err != nil {
		t.Fatalf("UpsertGuildSettings existing openjtalk: %v", err)
	}
	gotExisting, err := s.GetGuildSettings(ctx, "guild-existing-ojt")
	if err != nil || gotExisting.DefaultProvider != "openjtalk" {
		t.Fatalf("expected existing openjtalk guild preserved, got %+v err=%v", gotExisting, err)
	}

	def.DefaultProvider = "voicevox"
	def.DefaultVoiceID = "takumi_happy"
	def.AutoAssignVoice = true
	def.AutoReadTextInVoice = false
	def.ReadVCMembersOnly = true
	def.AllowMemberDict = false
	def.VolumePercent = 125
	if err := s.UpsertGuildSettings(ctx, def); err != nil {
		t.Fatalf("UpsertGuildSettings: %v", err)
	}

	got, err := s.GetGuildSettings(ctx, "guild-new")
	if err != nil {
		t.Fatalf("GetGuildSettings saved: %v", err)
	}
	if got.VolumePercent != 125 || got.DefaultProvider != "voicevox" || got.DefaultVoiceID != "takumi_happy" ||
		!got.AutoAssignVoice || got.AutoReadTextInVoice || !got.ReadVCMembersOnly || got.AllowMemberDict {
		t.Fatalf("unexpected saved settings: %+v", got)
	}
}

func TestUserPrefsResolutionAndReset(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()

	alpha := 0.52
	if err := s.UpsertUserPref(ctx, UserPref{
		GuildID:    "",
		UserID:     "u1",
		Provider:   "openjtalk",
		VoiceID:    "takumi_normal",
		StyleID:    3,
		SpeedScale: 1.1,
		PitchScale: -1.5,
		AlphaScale: &alpha,
	}); err != nil {
		t.Fatalf("upsert global pref: %v", err)
	}

	resolved1, err := s.ResolveUserPref(ctx, "g1", "u1")
	if err != nil || resolved1 == nil || resolved1.VoiceID != "takumi_normal" || resolved1.AlphaScale == nil || *resolved1.AlphaScale != 0.52 {
		t.Fatalf("expected global fallback pref, got %+v err=%v", resolved1, err)
	}

	if err := s.UpsertUserPref(ctx, UserPref{
		GuildID:    "g1",
		UserID:     "u1",
		Provider:   "voicevox",
		StyleID:    8,
		SpeedScale: 1.25,
		PitchScale: 0.05,
	}); err != nil {
		t.Fatalf("upsert guild override: %v", err)
	}

	resolved2, err := s.ResolveUserPref(ctx, "g1", "u1")
	if err != nil || resolved2 == nil || resolved2.GuildID != "g1" || resolved2.Provider != "voicevox" || resolved2.StyleID != 8 {
		t.Fatalf("expected guild override, got %+v err=%v", resolved2, err)
	}

	if deleted, err := s.DeleteUserPref(ctx, "g1", "u1"); err != nil || !deleted {
		t.Fatalf("delete guild override failed: deleted=%v err=%v", deleted, err)
	}
	resolved3, err := s.ResolveUserPref(ctx, "g1", "u1")
	if err != nil || resolved3 == nil || resolved3.GuildID != "" {
		t.Fatalf("expected fallback to global after guild delete, got %+v err=%v", resolved3, err)
	}
	if n, err := s.DeleteAllUserPrefs(ctx, "g1", "u1"); err != nil || n != 1 {
		t.Fatalf("DeleteAllUserPrefs got n=%d err=%v", n, err)
	}

	inserted, err := s.InsertUserPrefIfAbsent(ctx, UserPref{
		GuildID: "g-auto", UserID: "u2", Provider: "openjtalk", VoiceID: "mei_happy", SpeedScale: 1.0, IsAuto: true,
	})
	if err != nil || !inserted {
		t.Fatalf("expected first InsertUserPrefIfAbsent to insert, got inserted=%v err=%v", inserted, err)
	}
	inserted2, err := s.InsertUserPrefIfAbsent(ctx, UserPref{
		GuildID: "g-auto", UserID: "u2", Provider: "openjtalk", VoiceID: "takumi_normal", SpeedScale: 1.0, IsAuto: true,
	})
	if err != nil || inserted2 {
		t.Fatalf("expected second InsertUserPrefIfAbsent ignored, got inserted=%v err=%v", inserted2, err)
	}
	resolvedAuto, err := s.ResolveUserPref(ctx, "g-auto", "u2")
	if err != nil || resolvedAuto == nil || !resolvedAuto.IsAuto || resolvedAuto.VoiceID != "mei_happy" {
		t.Fatalf("expected auto guild pref retained, got %+v err=%v", resolvedAuto, err)
	}
	if err := s.UpsertUserPref(ctx, UserPref{
		GuildID: "", UserID: "u2", Provider: "chibi", VoiceID: "mio", SpeedScale: 1.0, IsAuto: false,
	}); err != nil {
		t.Fatalf("upsert manual global pref for u2: %v", err)
	}
	resolvedManual, err := s.ResolveUserPref(ctx, "g-auto", "u2")
	if err != nil || resolvedManual == nil || resolvedManual.IsAuto || resolvedManual.GuildID != "" || resolvedManual.VoiceID != "mio" {
		t.Fatalf("expected manual global pref to beat auto guild pref, got %+v err=%v", resolvedManual, err)
	}
	guildPrefs, err := s.ListGuildUserPrefs(ctx, "g-auto")
	if err != nil || len(guildPrefs) != 1 || guildPrefs[0].UserID != "u2" || !guildPrefs[0].IsAuto {
		t.Fatalf("unexpected ListGuildUserPrefs: %+v err=%v", guildPrefs, err)
	}
}

func TestDictEntriesCRUDAndOrdering(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()

	e1, err := s.UpsertDictEntry(ctx, DictEntry{
		GuildID: "g1", Pattern: "VRChat", IsRegex: false, Replacement: "ブイアールチャット", Priority: 100, CreatedBy: "u1",
	})
	if err != nil || e1.EntryID <= 0 {
		t.Fatalf("upsert e1: %+v err=%v", e1, err)
	}
	e2, err := s.UpsertDictEntry(ctx, DictEntry{
		GuildID: "g1", Pattern: `w{2,}`, IsRegex: true, Replacement: "わらわら", Priority: 200, CreatedBy: "u1",
	})
	if err != nil || e2.EntryID <= 0 {
		t.Fatalf("upsert e2: %+v err=%v", e2, err)
	}
	list, err := s.ListDictEntries(ctx, "g1")
	if err != nil || len(list) != 2 || list[0].EntryID != e2.EntryID || list[1].EntryID != e1.EntryID {
		t.Fatalf("unexpected dict ordering: %+v err=%v", list, err)
	}
	if del, err := s.DeleteDictEntry(ctx, "g2", e2.EntryID); err != nil || del {
		t.Fatalf("cross-guild delete must fail: del=%v err=%v", del, err)
	}
	if del, err := s.DeleteDictEntry(ctx, "g1", e1.EntryID); err != nil || !del {
		t.Fatalf("delete e1 failed: del=%v err=%v", del, err)
	}
}

func TestSpeakerCatalogActiveSessionsAndMeta(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()
	now := time.Unix(1750000000, 0).UTC()

	err := s.ReplaceSpeakerCatalog(ctx, []SpeakerCatalogEntry{
		{StyleID: 14, SpeakerName: "冥鳴ひまり", StyleName: "ノーマル", SpeakerUUID: "uuid-himari"},
		{StyleID: 3, SpeakerName: "ずんだもん", StyleName: "ノーマル", SpeakerUUID: "uuid-zunda"},
	}, now)
	if err != nil {
		t.Fatalf("ReplaceSpeakerCatalog: %v", err)
	}
	list, err := s.ListSpeakerCatalog(ctx)
	if err != nil || len(list) != 2 || list[0].StyleID != 3 || list[1].StyleID != 14 {
		t.Fatalf("unexpected catalog list: %+v err=%v", list, err)
	}

	meta := CatalogMeta{VVMTier: "commercial", BinFingerprint: "12345:1750000000", SyncedAt: now}
	if err := s.ReplaceSpeakerCatalogWithMeta(ctx, []SpeakerCatalogEntry{
		{StyleID: 3, SpeakerName: "ずんだもん", StyleName: "ノーマル", SpeakerUUID: "z"},
	}, meta); err != nil {
		t.Fatalf("ReplaceSpeakerCatalogWithMeta: %v", err)
	}
	if gotMeta, err := s.GetCatalogMeta(ctx); err != nil || gotMeta == nil || gotMeta.VVMTier != "commercial" || gotMeta.BinFingerprint != meta.BinFingerprint {
		t.Fatalf("GetCatalogMeta: got %+v err=%v", gotMeta, err)
	}
	updatedMeta := CatalogMeta{VVMTier: "full", BinFingerprint: "99999:1750000100", SyncedAt: now.Add(time.Minute)}
	if err := s.UpsertCatalogMeta(ctx, updatedMeta); err != nil {
		t.Fatalf("UpsertCatalogMeta: %v", err)
	}
	if gotMeta, err := s.GetCatalogMeta(ctx); err != nil || gotMeta == nil || gotMeta.VVMTier != "full" || gotMeta.BinFingerprint != updatedMeta.BinFingerprint {
		t.Fatalf("GetCatalogMeta after UpsertCatalogMeta: got %+v err=%v", gotMeta, err)
	}
	if absent, err := s.GetUserPref(ctx, "g-missing", "u-missing"); err != nil || absent != nil {
		t.Fatalf("GetUserPref missing expected nil, got %+v err=%v", absent, err)
	}
	if err := s.UpsertUserPref(ctx, UserPref{GuildID: "g-exact", UserID: "u-exact", Provider: "chibi", VoiceID: "yamato", SpeedScale: 1.0}); err != nil {
		t.Fatalf("UpsertUserPref exact: %v", err)
	}
	if exact, err := s.GetUserPref(ctx, "g-exact", "u-exact"); err != nil || exact == nil || exact.VoiceID != "yamato" {
		t.Fatalf("GetUserPref exact: %+v err=%v", exact, err)
	}

	if err := s.SaveActiveSessions(ctx, []ActiveSession{
		{GuildID: "g1", VoiceChannelID: "vc1", TextChannelID: "tc1", SavedAt: now},
		{GuildID: "g2", VoiceChannelID: "vc2", TextChannelID: "tc2", SavedAt: now},
	}); err != nil {
		t.Fatalf("SaveActiveSessions: %v", err)
	}
	popped, err := s.PopActiveSession(ctx, "g1")
	if err != nil || popped == nil || popped.VoiceChannelID != "vc1" || popped.TextChannelID != "tc1" {
		t.Fatalf("PopActiveSession g1: got %+v err=%v", popped, err)
	}
	if poppedAgain, err := s.PopActiveSession(ctx, "g1"); err != nil || poppedAgain != nil {
		t.Fatalf("expected second PopActiveSession g1 nil, got %+v err=%v", poppedAgain, err)
	}
	if err := s.DeleteActiveSession(ctx, "g2"); err != nil {
		t.Fatalf("DeleteActiveSession g2: %v", err)
	}
	if rem, err := s.ListActiveSessions(ctx); err != nil || len(rem) != 0 {
		t.Fatalf("expected 0 remaining sessions, got %+v err=%v", rem, err)
	}
}
