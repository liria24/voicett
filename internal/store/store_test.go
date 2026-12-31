package store

import (
	"context"
	"database/sql"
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

func TestOpenWithAsyncAudioCache(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	now := time.Unix(1750000000, 0).UTC()

	s1, err := Open(ctx, dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = s1.Close(context.Background()) }()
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

	s2, err := OpenWithOptions(ctx, dir, WithAsyncAudioCache())
	if err != nil {
		t.Fatalf("OpenWithOptions async: %v", err)
	}
	defer func() { _ = s2.Close(context.Background()) }()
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
