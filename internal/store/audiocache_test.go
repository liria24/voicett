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
	t.Parallel()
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
	t.Parallel()
	if MaxAudioCacheEntries <= 0 {
		t.Fatalf("expected positive MaxAudioCacheEntries, got %d", MaxAudioCacheEntries)
	}

	dir := t.TempDir()
	ctx := t.Context()
	s, err := Open(ctx, dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = s.Close(context.Background()) }()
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
	t.Parallel()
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
	t.Parallel()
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

func TestAudioCacheCoveringIndexesForEvictionQueries(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()

	queries := []struct {
		name      string
		sql       string
		wantIndex string
	}{
		{
			name: "main_lfu_eviction",
			sql: `EXPLAIN QUERY PLAN
				  SELECT cache_key, byte_size, segment, hit_score, score_updated_at, last_accessed_at, created_at
				  FROM audio_cache
				  WHERE segment = 'main' AND cache_key != 'x'
				  ORDER BY hit_score ASC, last_accessed_at ASC, cache_key ASC
				  LIMIT 64;`,
			wantIndex: "COVERING INDEX idx_audio_cache_seg_lfu",
		},
		{
			name: "segment_lru_eviction",
			sql: `EXPLAIN QUERY PLAN
				  SELECT cache_key, byte_size, segment, hit_score, score_updated_at, last_accessed_at, created_at
				  FROM audio_cache
				  WHERE segment = 'main' AND cache_key != 'x'
				  ORDER BY last_accessed_at ASC, created_at ASC, cache_key ASC
				  LIMIT 64;`,
			wantIndex: "COVERING INDEX idx_audio_cache_seg_lru",
		},
	}

	for _, tc := range queries {
		rows, err := s.CacheReader().QueryContext(ctx, tc.sql)
		if err != nil {
			t.Fatalf("%s explain: %v", tc.name, err)
		}
		var details []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				_ = rows.Close()
				t.Fatalf("%s scan plan: %v", tc.name, err)
			}
			details = append(details, detail)
		}
		_ = rows.Close()
		found := false
		for _, d := range details {
			if len(d) >= len(tc.wantIndex) {
				for i := 0; i+len(tc.wantIndex) <= len(d); i++ {
					if d[i:i+len(tc.wantIndex)] == tc.wantIndex {
						found = true
						break
					}
				}
			}
		}
		if !found {
			t.Fatalf("%s expected %q in query plan, got %v", tc.name, tc.wantIndex, details)
		}
	}
}

func TestAudioCacheWSS07EvictsDecayedAncientMainAndBoundsScan(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()
	now := time.Unix(1750000000, 0).UTC()

	insertMain := func(key string, size int, score float64, ts time.Time) {
		blob := make([]byte, size)
		u := ts.Unix()
		if _, err := s.cache.writer.ExecContext(ctx,
			`INSERT INTO audio_cache
			 (cache_key, provider, voice_id, style_id, speed_scale, text_hash, opus_blob, byte_size, segment, hit_score, score_updated_at, last_accessed_at, created_at)
			 VALUES (?, 'openjtalk', 'mei_normal', 3, 1.0, ?, ?, ?, 'main', ?, ?, ?, ?);`,
			key, key, blob, size, score, u, u, u,
		); err != nil {
			t.Fatalf("insert main %s: %v", key, err)
		}
		if _, err := s.cache.writer.ExecContext(ctx,
			`UPDATE cache_meta SET total_bytes = total_bytes + ?, total_entries = total_entries + 1 WHERE id = 1;`,
			size,
		); err != nil {
			t.Fatalf("update meta %s: %v", key, err)
		}
		s.cacheKeysMu.Lock()
		s.addKnownCacheKeyLocked(key)
		s.cacheKeysMu.Unlock()
	}

	// Insert 150 fresh Main entries (more than 2 batches of 64) with low raw hit_score = 2.0,
	// plus 1 ancient Main entry with high raw hit_score = 50.0 from 14 days ago (decayed ~= 0.003).
	for i := range 150 {
		insertMain(sha256HexKey(fmt.Sprintf("fresh-%03d", i)), 10, 2.0, now.Add(-time.Duration(i)*time.Second))
	}
	ancientKey := sha256HexKey("ancient-high-raw-score")
	insertMain(ancientKey, 10, 50.0, now.Add(-14*24*time.Hour))

	// Trigger Main eviction by inserting a 10-byte entry under cap = 1510 bytes (total becomes 1520 > 1510).
	newKey := sha256HexKey("trigger-evict")
	if err := s.PutAudioCache(ctx, AudioCacheEntry{
		CacheKey:       newKey,
		Provider:       "openjtalk",
		VoiceID:        "mei_normal",
		StyleID:        3,
		SpeedScale:     1.0,
		TextHash:       newKey,
		OpusBlob:       make([]byte, 10),
		LastAccessedAt: now,
		CreatedAt:      now,
	}, 1510); err != nil {
		t.Fatalf("PutAudioCache: %v", err)
	}

	if got, err := s.GetAudioCache(ctx, ancientKey, now.Add(time.Second)); err != nil || got != nil {
		t.Fatalf("expected ancient decayed Main entry evicted ahead of fresh low-score entries, got hit=%v err=%v", got != nil, err)
	}

	// Verify bounded scan when a promoted Window entry sits at top of mainHeap below all DB Main rows.
	s2 := openTestStore(t)
	totalMain := 400
	for i := range totalMain {
		k := sha256HexKey(fmt.Sprintf("high-%04d", i))
		u := now.Add(time.Duration(i) * time.Second).Unix()
		if _, err := s2.cache.writer.ExecContext(ctx,
			`INSERT INTO audio_cache
			 (cache_key, provider, voice_id, style_id, speed_scale, text_hash, opus_blob, byte_size, segment, hit_score, score_updated_at, last_accessed_at, created_at)
			 VALUES (?, 'openjtalk', 'mei_normal', 3, 1.0, ?, ?, 10, 'main', 10.0, ?, ?, ?);`,
			k, k, make([]byte, 10), u, u, u,
		); err != nil {
			t.Fatalf("insert high %d: %v", i, err)
		}
	}
	tx, err := s2.cache.writer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	st := newCacheEvictionState("exclude", 1000, 100, int64(totalMain*10), 10, totalMain+1, 1, now.Unix())
	// Promote a low-score window item (decayedScore=1.5 < 10.0) so it stays at mainHeap[0].
	st.promoteWindow(cacheCandidate{
		key:          "promoted-low",
		byteSize:     10,
		segment:      AudioCacheSegmentWindow,
		hitScore:     1.5,
		decayedScore: 1.5,
	})

	if err := s2.ensureColdMainCandidate(ctx, tx, st); err != nil {
		t.Fatalf("ensureColdMainCandidate: %v", err)
	}
	maxExpectedHeap := (evictMainRefillBatches+1)*evictScanBatchSize + 1
	if st.mainHeap.Len() > maxExpectedHeap {
		t.Fatalf("expected bounded mainHeap <= %d entries, got %d (full table expansion!)", maxExpectedHeap, st.mainHeap.Len())
	}
	if st.mainExhausted {
		t.Fatalf("expected scan stopped before exhausting all %d Main rows", totalMain)
	}
	// Repeat call while DB candidates remain in heap must not scan more rows.
	heapBefore := st.mainHeap.Len()
	if err := s2.ensureColdMainCandidate(ctx, tx, st); err != nil {
		t.Fatalf("second ensureColdMainCandidate: %v", err)
	}
	if st.mainHeap.Len() != heapBefore {
		t.Fatalf("expected second ensureColdMainCandidate to reuse loaded DB candidates (%d -> %d)", heapBefore, st.mainHeap.Len())
	}
}

func TestAudioCachePendingTouchBoundAndEarlyFlush(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()
	t0 := time.Unix(1750000000, 0).UTC()

	targetKey := sha256HexKey("bound-target")
	if err := s.PutAudioCache(ctx, AudioCacheEntry{
		CacheKey: targetKey, Provider: "openjtalk", VoiceID: "mei_normal", TextHash: targetKey,
		OpusBlob: []byte{1, 2, 3}, LastAccessedAt: t0, CreatedAt: t0,
	}, 1024*1024); err != nil {
		t.Fatalf("PutAudioCache: %v", err)
	}

	// 1. Hold flushMu to pause the background touch flusher cleanly (race-free) while testing hard cap.
	s.flushMu.Lock()
	s.touchMu.Lock()
	for i := range maxPendingTouchEntries {
		s.pendingTouch[fmt.Sprintf("synthetic-%d", i)] = pendingCacheTouch{hits: 1, lastAccessed: t0}
	}
	s.touchMu.Unlock()

	// Reading a new key at maxPendingTouchEntries must NOT grow pendingTouch past maxPendingTouchEntries.
	if hit, err := s.GetAudioCache(ctx, targetKey, t0.Add(time.Second)); err != nil || hit == nil {
		s.flushMu.Unlock()
		t.Fatalf("GetAudioCache at cap: hit=%v err=%v", hit != nil, err)
	}
	s.touchMu.Lock()
	gotLen := len(s.pendingTouch)
	_, targetAdded := s.pendingTouch[targetKey]
	s.touchMu.Unlock()
	if gotLen != maxPendingTouchEntries || targetAdded {
		s.flushMu.Unlock()
		t.Fatalf("expected pendingTouch capped at %d without adding new key, len=%d targetAdded=%v", maxPendingTouchEntries, gotLen, targetAdded)
	}

	// Verify restorePendingTouches also enforces maxPendingTouchEntries.
	s.restorePendingTouches(map[string]pendingCacheTouch{
		"overflow-key": {hits: 3, lastAccessed: t0},
	})
	s.touchMu.Lock()
	gotLenAfterRestore := len(s.pendingTouch)
	s.touchMu.Unlock()
	s.flushMu.Unlock()
	if gotLenAfterRestore > maxPendingTouchEntries {
		t.Fatalf("restorePendingTouches exceeded cap: %d > %d", gotLenAfterRestore, maxPendingTouchEntries)
	}

	// Because GetAudioCache signaled touchFlushCh at the cap, releasing flushMu must drain pendingTouch.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		s.touchMu.Lock()
		rem := len(s.pendingTouch)
		s.touchMu.Unlock()
		if rem == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.touchMu.Lock()
	remAfterCap := len(s.pendingTouch)
	s.touchMu.Unlock()
	if remAfterCap != 0 {
		t.Fatalf("expected background flusher to drain pendingTouch after cap signal, remaining=%d", remAfterCap)
	}

	// 2. Reaching pendingTouchFlushThreshold triggers early async flush even within the 5-minute throttle window.
	s.touchMu.Lock()
	for i := range pendingTouchFlushThreshold - 1 {
		s.pendingTouch[fmt.Sprintf("early-%d", i)] = pendingCacheTouch{hits: 1, lastAccessed: t0}
	}
	s.touchMu.Unlock()

	if hit, err := s.GetAudioCache(ctx, targetKey, t0.Add(2*time.Second)); err != nil || hit == nil {
		t.Fatalf("GetAudioCache at early flush threshold: hit=%v err=%v", hit != nil, err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		s.touchMu.Lock()
		rem := len(s.pendingTouch)
		s.touchMu.Unlock()
		if rem == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.touchMu.Lock()
	remAfterThreshold := len(s.pendingTouch)
	s.touchMu.Unlock()
	if remAfterThreshold != 0 {
		t.Fatalf("expected early async flush at threshold %d to drain pendingTouch, remaining=%d", pendingTouchFlushThreshold, remAfterThreshold)
	}
}

func TestPutAudioCacheBatchEvictsOnceAndPreservesBatchKeys(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()
	base := time.Unix(1750005000, 0).UTC()

	// Seed 24 old entries (8 KiB each = 192 KiB) under a 256 KiB cap.
	blob := make([]byte, 8*1024)
	for i := range blob {
		blob[i] = byte(i)
	}
	seed := make([]AudioCacheEntry, 0, 24)
	for i := 0; i < 24; i++ {
		k := sha256HexKey(fmt.Sprintf("batch-old-%d", i))
		ts := base.Add(time.Duration(i) * time.Second)
		seed = append(seed, AudioCacheEntry{
			CacheKey: k, Provider: "voicevox", StyleID: 3, TextHash: k,
			OpusBlob: blob, ByteSize: int64(len(blob)), LastAccessedAt: ts, CreatedAt: ts,
		})
	}
	if err := s.PutAudioCacheBatch(ctx, seed, 256*1024); err != nil {
		t.Fatalf("PutAudioCacheBatch seed: %v", err)
	}

	// Insert a burst batch of 16 new entries (128 KiB -> total 320 KiB > 256 KiB cap).
	// All 16 freshly inserted keys must survive eviction, and cache_meta must match exact DB counts.
	burst := make([]AudioCacheEntry, 0, 16)
	for i := 0; i < 16; i++ {
		k := sha256HexKey(fmt.Sprintf("batch-new-%d", i))
		ts := base.Add(time.Duration(100+i) * time.Second)
		burst = append(burst, AudioCacheEntry{
			CacheKey: k, Provider: "voicevox", StyleID: 3, TextHash: k,
			OpusBlob: blob, ByteSize: int64(len(blob)), LastAccessedAt: ts, CreatedAt: ts,
		})
	}
	if err := s.PutAudioCacheBatch(ctx, burst, 256*1024); err != nil {
		t.Fatalf("PutAudioCacheBatch burst: %v", err)
	}

	var actualCount, actualBytes, metaCount, metaBytes int64
	if err := s.CacheReader().QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(byte_size), 0) FROM audio_cache;`).Scan(&actualCount, &actualBytes); err != nil {
		t.Fatalf("count audio_cache: %v", err)
	}
	if err := s.CacheReader().QueryRowContext(ctx, `SELECT total_entries, total_bytes FROM cache_meta WHERE id=1;`).Scan(&metaCount, &metaBytes); err != nil {
		t.Fatalf("read cache_meta: %v", err)
	}
	if actualCount != metaCount || actualBytes != metaBytes {
		t.Fatalf("cache_meta drift after batch: actual=(%d,%d) meta=(%d,%d)", actualCount, actualBytes, metaCount, metaBytes)
	}
	if actualBytes > 256*1024 {
		t.Fatalf("expected total bytes <= 256 KiB after batch eviction, got %d", actualBytes)
	}
	for _, e := range burst {
		got, err := s.GetAudioCache(ctx, e.CacheKey, base.Add(200*time.Second))
		if err != nil || got == nil {
			t.Fatalf("expected freshly inserted batch key %s preserved, got=%v err=%v", e.CacheKey, got != nil, err)
		}
	}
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
