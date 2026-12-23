package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"
	"time"
)

func sha256HexKey(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestAudioCacheExistenceFilterSkipsReaderOnMiss(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	now := time.Unix(1750000000, 0).UTC()

	hitKey := sha256HexKey("present")
	missKey := sha256HexKey("absent")
	if err := s.PutAudioCache(ctx, AudioCacheEntry{
		CacheKey: hitKey, Provider: "voicevox", StyleID: 3, TextHash: hitKey,
		OpusBlob: []byte{1, 2, 3}, LastAccessedAt: now, CreatedAt: now,
	}, 1024); err != nil {
		t.Fatalf("PutAudioCache: %v", err)
	}

	if err := s.cache.reader.Close(); err != nil {
		t.Fatalf("close reader: %v", err)
	}

	got, err := s.GetAudioCache(ctx, missKey, now)
	if err != nil || got != nil {
		t.Fatalf("expected zero-query miss (nil, nil), got entry=%+v err=%v", got, err)
	}
	if _, err := s.GetAudioCache(ctx, hitKey, now); err == nil {
		t.Fatal("expected present key to query reader pool and fail after reader close")
	}
}

func TestAudioCacheMaxEntriesEvictionAndFilterSync(t *testing.T) {
	if MaxAudioCacheEntries != 65536 {
		t.Fatalf("expected MaxAudioCacheEntries=65536, got %d", MaxAudioCacheEntries)
	}

	dir := t.TempDir()
	ctx := context.Background()
	s, err := Open(ctx, dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	s.maxAudioCacheEntries = 10
	t0 := time.Unix(1750000000, 0).UTC()

	keys := make([]string, 20)
	for i := range keys {
		keys[i] = sha256HexKey(fmt.Sprintf("tiny-%d", i))
		ts := t0.Add(time.Duration(i) * time.Second)
		if err := s.PutAudioCache(ctx, AudioCacheEntry{
			CacheKey: keys[i], Provider: "openjtalk", VoiceID: "mei_normal", TextHash: keys[i],
			OpusBlob: []byte{byte(i)}, LastAccessedAt: ts, CreatedAt: ts,
		}, 128*1024*1024); err != nil {
			t.Fatalf("PutAudioCache %d: %v", i, err)
		}
	}

	var dbCount int
	if err := s.CacheReader().QueryRowContext(ctx, `SELECT COUNT(*) FROM audio_cache;`).Scan(&dbCount); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if dbCount != 10 {
		t.Fatalf("expected 10 rows retained under entry cap 10, got %d", dbCount)
	}

	s.cacheKeysMu.RLock()
	filterEntries := s.knownCacheEntries
	filterMapLen := len(s.knownCacheKeys)
	s.cacheKeysMu.RUnlock()
	if filterEntries != 10 || filterMapLen != 10 {
		t.Fatalf("expected filter in exact sync (10, 10), got (%d, %d)", filterEntries, filterMapLen)
	}

	var surviving []string
	rows, err := s.CacheReader().QueryContext(ctx, `SELECT cache_key FROM audio_cache;`)
	if err != nil {
		t.Fatalf("list surviving: %v", err)
	}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatalf("scan surviving: %v", err)
		}
		surviving = append(surviving, k)
	}
	_ = rows.Close()

	survSet := make(map[string]bool, len(surviving))
	for _, k := range surviving {
		survSet[k] = true
	}
	for _, k := range keys {
		if survSet[k] {
			if !s.hasKnownCacheKey(k) {
				t.Fatalf("surviving key missing from filter: %s", k)
			}
		} else if s.hasKnownCacheKey(k) {
			t.Fatalf("evicted key leaked in filter: %s", k)
		}
	}

	if err := s.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	s2, err := Open(ctx, dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close(ctx)

	for _, k := range surviving {
		hit, err := s2.GetAudioCache(ctx, k, t0.Add(time.Minute))
		if err != nil || hit == nil {
			t.Fatalf("expected reloaded key %s to hit, got hit=%+v err=%v", k, hit, err)
		}
	}
}

func TestAudioCacheTinyLFULoadsColdMainBeforeEvictingPromotedWindow(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	t0 := time.Unix(1750000000, 0).UTC()
	coldMainKey := sha256HexKey("cold-main")
	coldMainKey2 := sha256HexKey("cold-main-2")
	hotWinKey1 := sha256HexKey("hot-win-1")
	hotWinKey2 := sha256HexKey("hot-win-2")
	newKey := sha256HexKey("new-insert")

	insertRaw := func(key, seg string, size int, score float64, last int64) {
		blob := make([]byte, size)
		ts := t0.Add(time.Duration(last) * time.Second).Unix()
		if _, err := s.cache.writer.ExecContext(ctx,
			`INSERT INTO audio_cache
			 (cache_key, provider, voice_id, style_id, speed_scale, text_hash, opus_blob, byte_size, segment, hit_score, score_updated_at, last_accessed_at, created_at)
			 VALUES (?, 'openjtalk', 'mei_normal', 3, 1.0, ?, ?, ?, ?, ?, ?, ?, ?);`,
			key, key, blob, size, seg, score, t0.Add(20*time.Second).Unix(), ts, ts,
		); err != nil {
			t.Fatalf("insert raw %s: %v", key, err)
		}
		winDelta := 0
		winCountDelta := 0
		if seg == AudioCacheSegmentWindow {
			winDelta = size
			winCountDelta = 1
		}
		if _, err := s.cache.writer.ExecContext(ctx,
			`INSERT INTO cache_meta (id, total_bytes, window_bytes, total_entries, window_entries)
			 VALUES (1, ?, ?, 1, ?)
			 ON CONFLICT(id) DO UPDATE SET
			   total_bytes = cache_meta.total_bytes + ?,
			   window_bytes = cache_meta.window_bytes + ?,
			   total_entries = cache_meta.total_entries + 1,
			   window_entries = cache_meta.window_entries + ?;`,
			size, winDelta, winCountDelta, size, winDelta, winCountDelta,
		); err != nil {
			t.Fatalf("update meta for %s: %v", key, err)
		}
		s.cacheKeysMu.Lock()
		s.addKnownCacheKeyLocked(key)
		s.cacheKeysMu.Unlock()
	}

	insertRaw(coldMainKey, AudioCacheSegmentMain, 30, 1.0, 1)
	insertRaw(coldMainKey2, AudioCacheSegmentMain, 30, 1.0, 2)
	insertRaw(hotWinKey1, AudioCacheSegmentWindow, 15, 5.0, 3)
	insertRaw(hotWinKey2, AudioCacheSegmentWindow, 15, 5.0, 4)

	if err := s.PutAudioCache(ctx, AudioCacheEntry{
		CacheKey:       newKey,
		Provider:       "openjtalk",
		VoiceID:        "mei_normal",
		StyleID:        3,
		SpeedScale:     1.0,
		TextHash:       newKey,
		OpusBlob:       make([]byte, 25),
		LastAccessedAt: t0.Add(20 * time.Second),
		CreatedAt:      t0.Add(20 * time.Second),
	}, 100); err != nil {
		t.Fatalf("PutAudioCache newKey: %v", err)
	}

	if hit, err := s.GetAudioCache(ctx, hotWinKey1, t0.Add(21*time.Second)); err != nil || hit == nil {
		t.Fatalf("expected hot-win-1 retained, got hit=%v err=%v", hit != nil, err)
	}
	if hit, err := s.GetAudioCache(ctx, hotWinKey2, t0.Add(21*time.Second)); err != nil || hit == nil {
		t.Fatalf("expected hot-win-2 admitted over cold Main, got hit=%v err=%v", hit != nil, err)
	}
	c1, _ := s.GetAudioCache(ctx, coldMainKey, t0.Add(21*time.Second))
	c2, _ := s.GetAudioCache(ctx, coldMainKey2, t0.Add(21*time.Second))
	if c1 != nil && c2 != nil {
		t.Fatal("expected cold Main entry to be evicted to admit hotter Window entry")
	}
}

func TestAudioCacheJournalLimitAndHysteresis(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	var journalLimit int64
	if err := s.cache.writer.QueryRowContext(ctx, `PRAGMA journal_size_limit;`).Scan(&journalLimit); err != nil {
		t.Fatalf("PRAGMA journal_size_limit: %v", err)
	}
	if journalLimit != 16777216 {
		t.Fatalf("expected journal_size_limit=16777216, got %d", journalLimit)
	}

	// Verify 2% low-water eviction hysteresis when maxEntries >= 256.
	s.maxAudioCacheEntries = 256
	base := time.Unix(1750001000, 0).UTC()
	for i := 0; i < 257; i++ {
		k := sha256HexKey(fmt.Sprintf("hyst-%d", i))
		ts := base.Add(time.Duration(i) * time.Second)
		if err := s.PutAudioCache(ctx, AudioCacheEntry{
			CacheKey: k, Provider: "voicevox", StyleID: 3, TextHash: k,
			OpusBlob: []byte{1, 2, 3, 4}, LastAccessedAt: ts, CreatedAt: ts,
		}, 128*1024*1024); err != nil {
			t.Fatalf("PutAudioCache %d: %v", i, err)
		}
	}
	var actualCount, metaCount int64
	if err := s.CacheReader().QueryRowContext(ctx, `SELECT COUNT(*) FROM audio_cache;`).Scan(&actualCount); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if err := s.CacheReader().QueryRowContext(ctx, `SELECT total_entries FROM cache_meta WHERE id=1;`).Scan(&metaCount); err != nil {
		t.Fatalf("read meta total_entries: %v", err)
	}
	if actualCount > 251 || actualCount != metaCount {
		t.Fatalf("expected hysteresis trim to <=251 entries and exact meta sync, actual=%d meta=%d", actualCount, metaCount)
	}
}
