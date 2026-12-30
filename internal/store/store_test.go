package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.Close(ctx)
	})
	return s
}

func TestAudioCacheLRUEviction(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()
	t0 := time.Unix(1700000000, 0).UTC()

	for i, key := range []string{"k1", "k2", "k3"} {
		if err := s.PutAudioCache(ctx, AudioCacheEntry{
			CacheKey:       key,
			StyleID:        3,
			SpeedScale:     1.0,
			TextHash:       key,
			OpusBlob:       make([]byte, 30),
			LastAccessedAt: t0.Add(time.Duration(i) * time.Second),
			CreatedAt:      t0.Add(time.Duration(i) * time.Second),
		}, 100); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}

	if hit, err := s.GetAudioCache(ctx, "k1", t0.Add(10*time.Second)); err != nil || hit == nil {
		t.Fatalf("expected hit for k1, got %+v err=%v", hit, err)
	}

	if err := s.PutAudioCache(ctx, AudioCacheEntry{
		CacheKey:       "k4",
		StyleID:        3,
		SpeedScale:     1.0,
		TextHash:       "k4",
		OpusBlob:       make([]byte, 30),
		LastAccessedAt: t0.Add(20 * time.Second),
		CreatedAt:      t0.Add(20 * time.Second),
	}, 100); err != nil {
		t.Fatalf("put k4: %v", err)
	}

	if hit, err := s.GetAudioCache(ctx, "k2", t0.Add(21*time.Second)); err != nil || hit != nil {
		t.Fatalf("expected k2 evicted, got %+v err=%v", hit, err)
	}
	for _, k := range []string{"k1", "k3", "k4"} {
		if hit, err := s.GetAudioCache(ctx, k, t0.Add(21*time.Second)); err != nil || hit == nil {
			t.Fatalf("expected %s retained, got %+v err=%v", k, hit, err)
		}
	}
}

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
	gotMeta, err := s.GetCatalogMeta(ctx)
	if err != nil || gotMeta == nil || gotMeta.VVMTier != "commercial" || gotMeta.BinFingerprint != meta.BinFingerprint {
		t.Fatalf("GetCatalogMeta: got %+v err=%v", gotMeta, err)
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

func TestAudioCacheNoPrematurePromotionAndMetaAccuracy(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()
	t0 := time.Unix(1700000000, 0).UTC()

	if err := s.PutAudioCache(ctx, AudioCacheEntry{
		CacheKey: "win-1", Provider: "openjtalk", VoiceID: "mei_normal", TextHash: "w1",
		OpusBlob: make([]byte, 30), LastAccessedAt: t0, CreatedAt: t0,
	}, 200); err != nil {
		t.Fatalf("put win-1: %v", err)
	}

	for i := 1; i <= 4; i++ {
		hit, err := s.GetAudioCache(ctx, "win-1", t0.Add(time.Duration(i)*time.Second))
		if err != nil || hit == nil {
			t.Fatalf("hit %d failed: %v", i, err)
		}
		if hit.Segment != AudioCacheSegmentWindow {
			t.Fatalf("GetAudioCache must not promote Window -> Main directly, got segment=%s", hit.Segment)
		}
	}

	var totalBytes, windowBytes int64
	if err := s.CacheReader().QueryRowContext(ctx, `SELECT total_bytes, window_bytes FROM cache_meta WHERE id = 1;`).Scan(&totalBytes, &windowBytes); err != nil {
		t.Fatalf("query meta: %v", err)
	}
	if totalBytes != 30 || windowBytes != 30 {
		t.Fatalf("expected meta total=30 window=30, got total=%d window=%d", totalBytes, windowBytes)
	}
}

func TestAudioCacheWindowLRUBurstProtectsMainLFU(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()
	t0 := time.Unix(1700000000, 0).UTC()

	if err := s.PutAudioCache(ctx, AudioCacheEntry{
		CacheKey: "greeting", Provider: "openjtalk", VoiceID: "mei_normal", TextHash: "greeting",
		OpusBlob: make([]byte, 20), LastAccessedAt: t0, CreatedAt: t0,
	}, 100); err != nil {
		t.Fatalf("put greeting: %v", err)
	}
	for i := 1; i <= 3; i++ {
		if hit, err := s.GetAudioCache(ctx, "greeting", t0.Add(time.Duration(i)*time.Second)); err != nil || hit == nil {
			t.Fatalf("hit greeting %d failed: %v", i, err)
		}
	}

	for i := 0; i < 10; i++ {
		key := fmt.Sprintf("burst-%d", i)
		ts := t0.Add(time.Duration(10+i) * time.Second)
		if err := s.PutAudioCache(ctx, AudioCacheEntry{
			CacheKey: key, Provider: "openjtalk", VoiceID: "mei_normal", TextHash: key,
			OpusBlob: make([]byte, 20), LastAccessedAt: ts, CreatedAt: ts,
		}, 100); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}

	hit, err := s.GetAudioCache(ctx, "greeting", t0.Add(30*time.Second))
	if err != nil || hit == nil || hit.Segment != AudioCacheSegmentMain {
		t.Fatalf("expected greeting promoted and preserved in Main after burst, got %+v err=%v", hit, err)
	}
	if evicted, err := s.GetAudioCache(ctx, "burst-0", t0.Add(30*time.Second)); err != nil || evicted != nil {
		t.Fatalf("expected burst-0 evicted, got %+v err=%v", evicted, err)
	}

	var metaTotal, metaWindow, actualTotal, actualWindow int64
	_ = s.CacheReader().QueryRowContext(ctx, `SELECT total_bytes, window_bytes FROM cache_meta WHERE id = 1;`).Scan(&metaTotal, &metaWindow)
	_ = s.CacheReader().QueryRowContext(ctx, `SELECT COALESCE(SUM(byte_size), 0) FROM audio_cache;`).Scan(&actualTotal)
	_ = s.CacheReader().QueryRowContext(ctx, `SELECT COALESCE(SUM(byte_size), 0) FROM audio_cache WHERE segment = 'window';`).Scan(&actualWindow)
	if metaTotal != actualTotal || metaWindow != actualWindow {
		t.Fatalf("meta drift: meta=(%d,%d) actual=(%d,%d)", metaTotal, metaWindow, actualTotal, actualWindow)
	}
}

func TestAudioCacheTimeDecayingLFU(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()
	t0 := time.Unix(1700000000, 0).UTC()

	if err := s.PutAudioCache(ctx, AudioCacheEntry{
		CacheKey: "old-hot", Provider: "voicevox", StyleID: 3, TextHash: "old-hot",
		OpusBlob: make([]byte, 40), Segment: AudioCacheSegmentMain, HitScore: 4.0,
		ScoreUpdatedAt: t0, LastAccessedAt: t0, CreatedAt: t0,
	}, 100); err != nil {
		t.Fatalf("put old-hot: %v", err)
	}

	tLater := t0.Add(10 * 24 * time.Hour)
	if err := s.PutAudioCache(ctx, AudioCacheEntry{
		CacheKey: "fresh-warm", Provider: "voicevox", StyleID: 3, TextHash: "fresh-warm",
		OpusBlob: make([]byte, 40), Segment: AudioCacheSegmentMain, HitScore: 2.5,
		ScoreUpdatedAt: tLater, LastAccessedAt: tLater, CreatedAt: tLater,
	}, 100); err != nil {
		t.Fatalf("put fresh-warm: %v", err)
	}

	if err := s.PutAudioCache(ctx, AudioCacheEntry{
		CacheKey: "new-window", Provider: "voicevox", StyleID: 3, TextHash: "new-window",
		OpusBlob: make([]byte, 40), LastAccessedAt: tLater.Add(time.Second), CreatedAt: tLater.Add(time.Second),
	}, 100); err != nil {
		t.Fatalf("put new-window: %v", err)
	}

	if oldHit, err := s.GetAudioCache(ctx, "old-hot", tLater.Add(2*time.Second)); err != nil || oldHit != nil {
		t.Fatalf("expected decayed old-hot evicted, got %+v err=%v", oldHit, err)
	}
	if freshHit, err := s.GetAudioCache(ctx, "fresh-warm", tLater.Add(2*time.Second)); err != nil || freshHit == nil {
		t.Fatalf("expected fresh-warm retained, got %+v err=%v", freshHit, err)
	}
}

func TestBuildSQLiteDSNBusyTimeoutBeforeWAL(t *testing.T) {
	t.Parallel()
	dsn := buildSQLiteDSNWithOptions("/tmp/voicett.db", true, mainCacheSizeKB, 0)
	busyIdx := strings.Index(dsn, "busy_timeout")
	walIdx := strings.Index(dsn, "journal_mode")
	if busyIdx < 0 || walIdx < 0 || busyIdx >= walIdx {
		t.Fatalf("expected busy_timeout pragma before journal_mode(WAL), got dsn=%s", dsn)
	}
}

func TestStoreRestrictivePermissions(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file permissions are verified on Linux/Unix")
	}
	dir := filepath.Join(t.TempDir(), "data")
	s, err := Open(context.Background(), dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = s.Close(context.Background()) }()

	di, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat dataDir: %v", err)
	}
	if perm := di.Mode().Perm(); perm != 0o710 {
		t.Fatalf("expected dataDir mode 0710, got %#o", perm)
	}
	for _, name := range []string{"voicett.db", "audio_cache.db"} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		if perm := fi.Mode().Perm(); perm != 0o600 {
			t.Fatalf("expected %s mode 0600, got %#o", name, perm)
		}
		for _, suffix := range []string{"-wal", "-shm"} {
			if sfi, err := os.Stat(filepath.Join(dir, name+suffix)); err == nil {
				if perm := sfi.Mode().Perm(); perm != 0o600 {
					t.Fatalf("expected %s%s mode 0600, got %#o", name, suffix, perm)
				}
			}
		}
	}
}

func TestSQLiteIndexPragmasResolveAndAsyncTouchPower(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()

	var idxName string
	if err := s.MainReader().QueryRowContext(ctx,
		`SELECT name FROM sqlite_master WHERE type = 'index' AND name = 'idx_user_prefs_user_guild';`,
	).Scan(&idxName); err != nil || idxName != "idx_user_prefs_user_guild" {
		t.Fatalf("expected idx_user_prefs_user_guild index, got %q err=%v", idxName, err)
	}

	dsn := buildSQLiteDSNWithOptions("/tmp/audio_cache.db", false, -8000, 0)
	if !strings.Contains(dsn, "temp_store%28MEMORY%29") && !strings.Contains(dsn, "temp_store(MEMORY)") {
		t.Fatalf("expected temp_store(MEMORY) pragma in dsn=%s", dsn)
	}
	if !strings.Contains(dsn, "cache_size%28-8000%29") && !strings.Contains(dsn, "cache_size(-8000)") {
		t.Fatalf("expected cache_size(-8000) pragma in dsn=%s", dsn)
	}

	t0 := time.Unix(1750000000, 0).UTC()
	if err := s.PutAudioCache(ctx, AudioCacheEntry{
		CacheKey:       "decay-key",
		StyleID:        1,
		SpeedScale:     1.0,
		TextHash:       "h",
		OpusBlob:       []byte{1, 2, 3, 4},
		LastAccessedAt: t0,
		CreatedAt:      t0,
		ScoreUpdatedAt: t0,
	}, 1024); err != nil {
		t.Fatal(err)
	}
	oldPrefix := cacheKeyPrefix("stale-sync-key")
	s.touchMu.Lock()
	s.lastTouchSync[oldPrefix] = t0.Add(-time.Hour)
	s.touchMu.Unlock()

	t24h := t0.Add(24 * time.Hour)
	if hit, err := s.GetAudioCache(ctx, "decay-key", t24h); err != nil || hit == nil {
		t.Fatalf("GetAudioCache decay-key: %+v err=%v", hit, err)
	}
	if err := s.flushPendingCacheTouches(ctx); err != nil {
		t.Fatalf("flushPendingCacheTouches: %v", err)
	}

	var score float64
	if err := s.CacheReader().QueryRowContext(ctx,
		`SELECT hit_score FROM audio_cache WHERE cache_key = 'decay-key';`,
	).Scan(&score); err != nil {
		t.Fatal(err)
	}
	if score < 1.49 || score > 1.51 {
		t.Fatalf("expected decayed hit_score ~1.5 from SQLite POWER(), got %f", score)
	}

	s.touchMu.Lock()
	_, staleStillPresent := s.lastTouchSync[oldPrefix]
	s.touchMu.Unlock()
	if staleStillPresent {
		t.Fatal("expected stale lastTouchSync entry pruned after flush")
	}
}

func TestSQLitePageCacheAndReaderPoolLimits(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()

	pools := []struct {
		name          string
		wantMax       int
		wantCacheSize int
		db            interface {
			QueryRowContext(context.Context, string, ...any) *sql.Row
			Stats() sql.DBStats
		}
	}{
		{"voicett writer", 1, mainCacheSizeKB, s.MainWriter()},
		{"voicett reader", mainReaderMaxConns, mainCacheSizeKB, s.MainReader()},
		{"audio_cache writer", 1, audioCacheSizeKB, s.CacheWriter()},
		{"audio_cache reader", audioReaderMaxConns, audioCacheSizeKB, s.CacheReader()},
	}
	for _, p := range pools {
		var cacheSize int
		if err := p.db.QueryRowContext(ctx, `PRAGMA cache_size;`).Scan(&cacheSize); err != nil {
			t.Fatalf("%s PRAGMA cache_size: %v", p.name, err)
		}
		if cacheSize != p.wantCacheSize {
			t.Fatalf("%s cache_size = %d, want %d", p.name, cacheSize, p.wantCacheSize)
		}
		if got := p.db.Stats().MaxOpenConnections; got != p.wantMax {
			t.Fatalf("%s MaxOpenConnections = %d, want %d", p.name, got, p.wantMax)
		}
	}

	var mmapSize int
	if err := s.MainWriter().QueryRowContext(ctx, `PRAGMA mmap_size;`).Scan(&mmapSize); err != nil {
		t.Fatalf("PRAGMA mmap_size: %v", err)
	}
	if mmapSize != 0 {
		t.Fatalf("voicett mmap_size = %d, want 0", mmapSize)
	}

	var autoVacuum int
	if err := s.CacheWriter().QueryRowContext(ctx, `PRAGMA auto_vacuum;`).Scan(&autoVacuum); err != nil {
		t.Fatalf("PRAGMA auto_vacuum: %v", err)
	}
	if autoVacuum != 2 {
		t.Fatalf("audio_cache auto_vacuum = %d, want 2 (INCREMENTAL)", autoVacuum)
	}
}

func TestStoreIdleMaintenanceFlushesTouchesAndKeepsDBHealthy(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()
	t0 := time.Unix(1750000000, 0).UTC()

	if err := s.PutAudioCache(ctx, AudioCacheEntry{
		CacheKey:       "maint-key",
		Provider:       "voicevox",
		StyleID:        3,
		SpeedScale:     1.0,
		TextHash:       "h",
		OpusBlob:       []byte{1, 2, 3, 4},
		LastAccessedAt: t0,
		CreatedAt:      t0,
		ScoreUpdatedAt: t0,
	}, 1024); err != nil {
		t.Fatal(err)
	}
	if hit, err := s.GetAudioCache(ctx, "maint-key", t0.Add(time.Minute)); err != nil || hit == nil {
		t.Fatalf("GetAudioCache before IdleMaintenance: hit=%+v err=%v", hit, err)
	}

	s.IdleMaintenance(ctx)

	var score float64
	if err := s.CacheReader().QueryRowContext(ctx, `SELECT hit_score FROM audio_cache WHERE cache_key = 'maint-key';`).Scan(&score); err != nil {
		t.Fatalf("query hit_score after IdleMaintenance: %v", err)
	}
	if score <= 1.0 {
		t.Fatalf("expected IdleMaintenance to flush buffered hit touch (hit_score > 1.0), got %f", score)
	}
}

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

func TestOpenWithAsyncAudioCache(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	now := time.Unix(1750000000, 0).UTC()

	// Seed an audio cache entry first with standard synchronous Open.
	s1, err := Open(ctx, dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := s1.PutAudioCache(ctx, AudioCacheEntry{
		CacheKey:       "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff",
		Provider:       "openjtalk",
		VoiceID:        "mei_normal",
		SpeedScale:     1.0,
		TextHash:       "abc",
		OpusBlob:       []byte{1, 2, 3, 4},
		LastAccessedAt: now,
		CreatedAt:      now,
	}, 1024*1024); err != nil {
		t.Fatalf("PutAudioCache: %v", err)
	}
	if err := s1.Close(ctx); err != nil {
		t.Fatalf("Close s1: %v", err)
	}

	// Re-open with WithAsyncAudioCache: voicett.db is immediately usable and audio_cache.db awaits readiness cleanly.
	s2, err := OpenWithOptions(ctx, dir, WithAsyncAudioCache())
	if err != nil {
		t.Fatalf("OpenWithOptions async: %v", err)
	}
	if _, err := s2.GetGuildSettings(ctx, "g-async"); err != nil {
		t.Fatalf("GetGuildSettings immediately after async open: %v", err)
	}
	hit, err := s2.GetAudioCache(ctx, "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff", now.Add(time.Minute))
	if err != nil || hit == nil || len(hit.OpusBlob) != 4 {
		t.Fatalf("expected seeded cache hit via async open, got hit=%+v err=%v", hit, err)
	}
	stats, err := s2.QueryAudioCacheStats(ctx)
	if err != nil || stats.TotalEntries != 1 {
		t.Fatalf("expected 1 audio cache entry in stats, got %+v err=%v", stats, err)
	}
	s2.IdleMaintenance(ctx)
	if err := s2.Close(ctx); err != nil {
		t.Fatalf("Close s2: %v", err)
	}
}
