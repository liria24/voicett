package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"time"
)

const (
	// AudioCacheSegmentWindow holds newly inserted entries (20% budget, LRU).
	AudioCacheSegmentWindow = "window"
	// AudioCacheSegmentMain holds admitted frequently accessed entries (80% budget, time-decaying LFU).
	AudioCacheSegmentMain = "main"
	// AudioCacheDecayHalfLife halves an entry's frequency score every 24 hours without hits.
	AudioCacheDecayHalfLife = 24 * time.Hour
	// MaxAudioCacheEntries caps the number of rows in audio_cache so the in-memory 16-byte prefix
	// existence filter stays strictly bounded (~10-12 MiB with map bucket overhead) while letting the
	// 256 MiB cache hold short phrases.
	MaxAudioCacheEntries = 262144

	audioCacheTouchThrottle    = 5 * time.Minute
	pendingTouchFlushThreshold = 1024
	maxPendingTouchEntries     = 2048
	evictScanBatchSize         = 64
	evictMainRefillBatches     = 4
	evictDeleteBatchSize       = 500
	evictHysteresisMinBytes    = 1 << 20 // enable 5% low-water target at >= 1 MiB
	evictHysteresisMinEntries  = 256     // enable 5% low-water target at >= 256 entries
)

// AudioCacheEntry represents a cached TTS Opus utterance in audio_cache.db.
// OpusBlob stores 4-byte little-endian length-prefixed Opus frames compatible with voice.NewOpusReader.
type AudioCacheEntry struct {
	CacheKey       string
	Provider       string
	VoiceID        string
	StyleID        int
	SpeedScale     float64
	TextHash       string
	OpusBlob       []byte
	ByteSize       int64
	Segment        string
	HitScore       float64
	ScoreUpdatedAt time.Time
	LastAccessedAt time.Time
	CreatedAt      time.Time
}

func cacheKeyPrefix(cacheKey string) [16]byte {
	var prefix [16]byte
	if len(cacheKey) >= 32 {
		if n, err := hex.Decode(prefix[:], []byte(cacheKey[:32])); err == nil && n == 16 {
			return prefix
		}
	}
	sum := sha256.Sum256([]byte(cacheKey))
	copy(prefix[:], sum[:16])
	return prefix
}

func (s *Store) loadKnownCacheKeys(ctx context.Context) error {
	var capHint int
	_ = s.cache.reader.QueryRowContext(ctx, `SELECT total_entries FROM cache_meta WHERE id = 1;`).Scan(&capHint)
	if capHint < 0 {
		capHint = 0
	} else if capHint > MaxAudioCacheEntries {
		capHint = MaxAudioCacheEntries
	}

	rows, err := s.cache.reader.QueryContext(ctx, `SELECT cache_key FROM audio_cache;`)
	if err != nil {
		return err
	}
	defer rows.Close()

	keys := make(map[[16]byte]uint16, capHint)
	total := 0
	var k string
	for rows.Next() {
		if err := rows.Scan(&k); err != nil {
			return err
		}
		p := cacheKeyPrefix(k)
		if keys[p] < math.MaxUint16 {
			keys[p]++
		}
		total++
	}
	if err := rows.Err(); err != nil {
		return err
	}

	s.cacheKeysMu.Lock()
	s.knownCacheKeys = keys
	s.knownCacheEntries = total
	s.cacheKeysMu.Unlock()
	return nil
}

func (s *Store) hasKnownCacheKey(cacheKey string) bool {
	p := cacheKeyPrefix(cacheKey)
	s.cacheKeysMu.RLock()
	ok := s.knownCacheKeys[p] > 0
	s.cacheKeysMu.RUnlock()
	return ok
}

// HasKnownCacheKey reports in O(1) without SQLite I/O whether cacheKey's 16-byte prefix is
// currently present in the in-memory L1 audio cache index (H6). Returns false without blocking
// while async audio_cache.db initialization is still in progress (Sleep-Safe).
func (s *Store) HasKnownCacheKey(cacheKey string) bool {
	if s == nil || cacheKey == "" {
		return false
	}
	select {
	case <-s.cacheReady:
		if s.cacheErr != nil {
			return false
		}
	default:
		return false
	}
	return s.hasKnownCacheKey(cacheKey)
}

// KnownAudioCacheEntries returns the current in-memory tracked L1 entry count without SQLite I/O.
func (s *Store) KnownAudioCacheEntries() int {
	if s == nil {
		return 0
	}
	s.cacheKeysMu.RLock()
	n := s.knownCacheEntries
	s.cacheKeysMu.RUnlock()
	return n
}

// AudioCacheEvictions returns the cumulative count of L1 entries evicted since process boot (C8).
func (s *Store) AudioCacheEvictions() int64 {
	if s == nil {
		return 0
	}
	return s.audioCacheEvictions.Load()
}

func (s *Store) addKnownCacheKeyLocked(cacheKey string) {
	if s.knownCacheKeys == nil {
		s.knownCacheKeys = make(map[[16]byte]uint16)
	}
	p := cacheKeyPrefix(cacheKey)
	if s.knownCacheKeys[p] < math.MaxUint16 {
		s.knownCacheKeys[p]++
	}
	s.knownCacheEntries++
}

func (s *Store) removeKnownCacheKeyLocked(cacheKey string) {
	if s.knownCacheKeys == nil {
		return
	}
	p := cacheKeyPrefix(cacheKey)
	if cur := s.knownCacheKeys[p]; cur <= 1 {
		delete(s.knownCacheKeys, p)
	} else {
		s.knownCacheKeys[p] = cur - 1
	}
	if s.knownCacheEntries > 0 {
		s.knownCacheEntries--
	}
}

func decayedLFUScore(score float64, updatedAtUnix, nowUnix int64) float64 {
	if score <= 0 {
		return 0
	}
	if updatedAtUnix <= 0 || nowUnix <= updatedAtUnix {
		return score
	}
	dt := float64(nowUnix - updatedAtUnix)
	halfLife := AudioCacheDecayHalfLife.Seconds()
	if halfLife <= 0 {
		return score
	}
	return score * math.Pow(0.5, dt/halfLife)
}

// GetAudioCache looks up a cached Opus blob by cacheKey and records a throttled hit/LRU update.
// Segment promotion (Window -> Main) is performed strictly during Window eviction via TinyLFU admission,
// never unconditionally on hit. Misses short-circuit via the bounded in-memory prefix set without
// issuing any SQLite query.
func (s *Store) GetAudioCache(ctx context.Context, cacheKey string, now time.Time) (*AudioCacheEntry, error) {
	if err := s.waitCacheReady(ctx); err != nil {
		return nil, err
	}
	if !s.hasKnownCacheKey(cacheKey) {
		return nil, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var entry AudioCacheEntry
	var scoreUpdatedAt, lastAccessed, createdAt int64
	err := s.cache.reader.QueryRowContext(ctx,
		`SELECT cache_key, provider, voice_id, style_id, speed_scale, text_hash, opus_blob, byte_size,
		        segment, hit_score, score_updated_at, last_accessed_at, created_at
		 FROM audio_cache
		 WHERE cache_key = ?;`,
		cacheKey,
	).Scan(
		&entry.CacheKey, &entry.Provider, &entry.VoiceID, &entry.StyleID, &entry.SpeedScale, &entry.TextHash,
		&entry.OpusBlob, &entry.ByteSize, &entry.Segment, &entry.HitScore, &scoreUpdatedAt,
		&lastAccessed, &createdAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get audio cache: %w", err)
	}
	if entry.Segment != AudioCacheSegmentMain {
		entry.Segment = AudioCacheSegmentWindow
	}
	entry.LastAccessedAt = time.Unix(lastAccessed, 0).UTC()
	entry.CreatedAt = time.Unix(createdAt, 0).UTC()
	if scoreUpdatedAt == 0 {
		scoreUpdatedAt = lastAccessed
	}
	entry.ScoreUpdatedAt = time.Unix(scoreUpdatedAt, 0).UTC()

	s.recordPendingCacheTouch(cacheKey, entry.LastAccessedAt, now)
	entry.LastAccessedAt = now
	return &entry, nil
}

// PutAudioCache stores an Opus blob, maintains total_bytes and window_bytes in O(1) via cache_meta,
// and evicts lazily using indexed LIMIT batches + a min-heap (Window-LRU 20% + TinyLFU admission + Main LFU 80%),
// enforcing both maxBytes and MaxAudioCacheEntries.
func (s *Store) PutAudioCache(ctx context.Context, entry AudioCacheEntry, maxBytes int64) error {
	maxEntries := s.maxAudioCacheEntries
	if maxEntries <= 0 {
		maxEntries = MaxAudioCacheEntries
	}
	return s.putAudioCache(ctx, entry, maxBytes, maxEntries)
}

// PutAudioCacheBatch stores a batch of Opus blobs in a single SQLite IMMEDIATE transaction
// and runs at most one eviction pass at the end of the batch, amortizing WAL fsyncs and eviction scans.
func (s *Store) PutAudioCacheBatch(ctx context.Context, entries []AudioCacheEntry, maxBytes int64) error {
	if len(entries) == 0 {
		return nil
	}
	maxEntries := s.maxAudioCacheEntries
	if maxEntries <= 0 {
		maxEntries = MaxAudioCacheEntries
	}
	if len(entries) == 1 {
		return s.putAudioCache(ctx, entries[0], maxBytes, maxEntries)
	}
	return s.putAudioCacheBatch(ctx, entries, maxBytes, maxEntries)
}

type normalizedCacheWrite struct {
	entry            AudioCacheEntry
	segment          string
	now              time.Time
	lastAccessed     time.Time
	scoreUpdatedUnix int64
	lastUnix         int64
}

func normalizeCacheWrite(entry AudioCacheEntry) normalizedCacheWrite {
	now := entry.CreatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	lastAccessed := entry.LastAccessedAt
	if lastAccessed.IsZero() {
		lastAccessed = now
	}
	if entry.ByteSize <= 0 {
		entry.ByteSize = int64(len(entry.OpusBlob))
	}
	entry.Provider = cmp.Or(entry.Provider, "voicevox")
	segment := entry.Segment
	if segment != AudioCacheSegmentMain {
		segment = AudioCacheSegmentWindow
	}
	scoreUpdatedUnix := lastAccessed.Unix()
	if !entry.ScoreUpdatedAt.IsZero() {
		scoreUpdatedUnix = entry.ScoreUpdatedAt.Unix()
	}
	return normalizedCacheWrite{
		entry:            entry,
		segment:          segment,
		now:              now,
		lastAccessed:     lastAccessed,
		scoreUpdatedUnix: scoreUpdatedUnix,
		lastUnix:         lastAccessed.Unix(),
	}
}

func (s *Store) putAudioCache(ctx context.Context, entry AudioCacheEntry, maxBytes int64, maxEntries int) error {
	if err := s.waitCacheReady(ctx); err != nil {
		return err
	}
	nw := normalizeCacheWrite(entry)

	var touches map[string]pendingCacheTouch
	var evictedKeys []string
	var insertedNew bool

	// Lock order invariant: flushMu -> withImmediateTx -> leaf locks (cacheKeysMu, touchMu) post-commit.
	s.flushMu.Lock()
	defer s.flushMu.Unlock()

	err := withImmediateTx(ctx, s.cache.writer, func(tx *sql.Tx) error {
		var total, windowBytes int64
		var totalEntries, windowEntries int
		var err error
		_, insertedNew, total, windowBytes, totalEntries, windowEntries, err = s.upsertAudioCacheRowTx(ctx, tx, nw.entry, nw.segment, nw.scoreUpdatedUnix, nw.lastUnix, nw.now.Unix())
		if err != nil {
			return err
		}

		needByteEvict := maxBytes > 0 && total > maxBytes
		needEntryEvict := maxEntries > 0 && totalEntries > maxEntries
		if !needByteEvict && !needEntryEvict {
			return nil
		}

		// Flush buffered hits so LFU scores and recency timestamps are exact prior to eviction.
		touches = s.takePendingTouches()
		delete(touches, nw.entry.CacheKey)
		if err := s.flushCacheTouchesTx(ctx, tx, touches); err != nil {
			return fmt.Errorf("flush pending cache touches: %w", err)
		}

		evalNowUnix := nw.lastUnix
		for _, pt := range touches {
			if u := pt.lastAccessed.Unix(); u > evalNowUnix {
				evalNowUnix = u
			}
		}

		st := newCacheEvictionState(nw.entry.CacheKey, maxBytes, maxEntries, total, windowBytes, totalEntries, windowEntries, evalNowUnix)
		if err := s.trimWindowAndAdmitTx(ctx, tx, st); err != nil {
			return err
		}
		if err := s.evictMainToCapTx(ctx, tx, st); err != nil {
			return err
		}
		if err := s.evictWindowFallbackTx(ctx, tx, st); err != nil {
			return err
		}
		if err := s.applyEvictionBatchesTx(ctx, tx, st); err != nil {
			return err
		}
		evictedKeys = st.evictedKeys
		return nil
	})
	if err != nil {
		s.restorePendingTouches(touches)
		return err
	}

	s.updateInMemoryCacheState(nw.entry.CacheKey, insertedNew, nw.lastAccessed, touches, evictedKeys)
	return nil
}

func (s *Store) putAudioCacheBatch(ctx context.Context, entries []AudioCacheEntry, maxBytes int64, maxEntries int) error {
	if err := s.waitCacheReady(ctx); err != nil {
		return err
	}
	writes := make([]normalizedCacheWrite, len(entries))
	excludeSet := make(map[string]struct{}, len(entries))
	var maxLastUnix int64
	var maxLastTime time.Time
	for i, e := range entries {
		nw := normalizeCacheWrite(e)
		writes[i] = nw
		excludeSet[nw.entry.CacheKey] = struct{}{}
		if nw.lastUnix > maxLastUnix {
			maxLastUnix = nw.lastUnix
		}
		if nw.lastAccessed.After(maxLastTime) {
			maxLastTime = nw.lastAccessed
		}
	}

	var touches map[string]pendingCacheTouch
	var evictedKeys []string
	insertedKeys := make([]string, 0, len(writes))

	s.flushMu.Lock()
	defer s.flushMu.Unlock()

	err := withImmediateTx(ctx, s.cache.writer, func(tx *sql.Tx) error {
		var total, windowBytes int64
		var totalEntries, windowEntries int
		for i := range writes {
			nw := writes[i]
			_, insertedNew, t, wb, te, we, err := s.upsertAudioCacheRowTx(ctx, tx, nw.entry, nw.segment, nw.scoreUpdatedUnix, nw.lastUnix, nw.now.Unix())
			if err != nil {
				return err
			}
			if insertedNew {
				insertedKeys = append(insertedKeys, nw.entry.CacheKey)
			}
			total, windowBytes, totalEntries, windowEntries = t, wb, te, we
		}

		needByteEvict := maxBytes > 0 && total > maxBytes
		needEntryEvict := maxEntries > 0 && totalEntries > maxEntries
		if !needByteEvict && !needEntryEvict {
			return nil
		}

		touches = s.takePendingTouches()
		for k := range excludeSet {
			delete(touches, k)
		}
		if err := s.flushCacheTouchesTx(ctx, tx, touches); err != nil {
			return fmt.Errorf("flush pending cache touches: %w", err)
		}

		evalNowUnix := maxLastUnix
		for _, pt := range touches {
			if u := pt.lastAccessed.Unix(); u > evalNowUnix {
				evalNowUnix = u
			}
		}

		st := newCacheEvictionState(writes[len(writes)-1].entry.CacheKey, maxBytes, maxEntries, total, windowBytes, totalEntries, windowEntries, evalNowUnix)
		st.excludeSet = excludeSet
		if err := s.trimWindowAndAdmitTx(ctx, tx, st); err != nil {
			return err
		}
		if err := s.evictMainToCapTx(ctx, tx, st); err != nil {
			return err
		}
		if err := s.evictWindowFallbackTx(ctx, tx, st); err != nil {
			return err
		}
		if err := s.applyEvictionBatchesTx(ctx, tx, st); err != nil {
			return err
		}
		evictedKeys = st.evictedKeys
		return nil
	})
	if err != nil {
		s.restorePendingTouches(touches)
		return err
	}

	if len(evictedKeys) > 0 {
		s.audioCacheEvictions.Add(int64(len(evictedKeys)))
	}
	s.cacheKeysMu.Lock()
	for _, k := range insertedKeys {
		s.addKnownCacheKeyLocked(k)
	}
	for _, k := range evictedKeys {
		s.removeKnownCacheKeyLocked(k)
	}
	s.cacheKeysMu.Unlock()

	s.touchMu.Lock()
	pruneRef := maxLastTime
	for k, pt := range touches {
		s.lastTouchSync[cacheKeyPrefix(k)] = pt.lastAccessed
		if pt.lastAccessed.After(pruneRef) {
			pruneRef = pt.lastAccessed
		}
	}
	for i := range writes {
		k := writes[i].entry.CacheKey
		s.lastTouchSync[cacheKeyPrefix(k)] = writes[i].lastAccessed
		delete(s.pendingTouch, k)
	}
	for _, k := range evictedKeys {
		delete(s.pendingTouch, k)
		delete(s.lastTouchSync, cacheKeyPrefix(k))
	}
	s.pruneTouchSyncLocked(pruneRef)
	s.touchMu.Unlock()
	return nil
}

func (s *Store) upsertAudioCacheRowTx(
	ctx context.Context,
	tx *sql.Tx,
	entry AudioCacheEntry,
	segment string,
	scoreUpdatedUnix, lastUnix, nowUnix int64,
) (existed, insertedNew bool, total, windowBytes int64, totalEntries, windowEntries int, err error) {
	initScore := entry.HitScore
	if initScore <= 0 {
		initScore = 1.0
	}
	var (
		oldSize          int64
		oldSeg           string
		oldScore         float64
		oldScoreUpd      int64
		oldLastAccess    int64
		windowDelta      int64
		totalEntryDelta  int
		windowEntryDelta int
	)
	qErr := tx.QueryRowContext(ctx,
		`SELECT byte_size, segment, hit_score, score_updated_at, last_accessed_at
		 FROM audio_cache WHERE cache_key = ?;`,
		entry.CacheKey,
	).Scan(&oldSize, &oldSeg, &oldScore, &oldScoreUpd, &oldLastAccess)
	switch {
	case qErr == nil:
		existed = true
		if oldSeg != AudioCacheSegmentMain {
			oldSeg = AudioCacheSegmentWindow
		}
		if oldScoreUpd == 0 {
			oldScoreUpd = oldLastAccess
		}
		bumped := decayedLFUScore(oldScore, oldScoreUpd, scoreUpdatedUnix) + 1.0
		if _, err = tx.ExecContext(ctx,
			`UPDATE audio_cache
			 SET provider = ?, voice_id = ?, style_id = ?, speed_scale = ?, text_hash = ?,
			     opus_blob = ?, byte_size = ?, hit_score = ?, score_updated_at = ?, last_accessed_at = ?
			 WHERE cache_key = ?;`,
			entry.Provider, entry.VoiceID, entry.StyleID, entry.SpeedScale, entry.TextHash,
			entry.OpusBlob, entry.ByteSize, bumped, scoreUpdatedUnix, lastUnix, entry.CacheKey,
		); err != nil {
			return false, false, 0, 0, 0, 0, fmt.Errorf("update audio cache: %w", err)
		}
		if oldSeg == AudioCacheSegmentWindow {
			windowDelta = entry.ByteSize - oldSize
		}
	case errors.Is(qErr, sql.ErrNoRows):
		insertedNew = true
		totalEntryDelta = 1
		if _, err = tx.ExecContext(ctx,
			`INSERT INTO audio_cache
			   (cache_key, provider, voice_id, style_id, speed_scale, text_hash, opus_blob, byte_size,
			    segment, hit_score, score_updated_at, last_accessed_at, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`,
			entry.CacheKey, entry.Provider, entry.VoiceID, entry.StyleID, entry.SpeedScale, entry.TextHash,
			entry.OpusBlob, entry.ByteSize, segment, initScore, scoreUpdatedUnix, lastUnix, nowUnix,
		); err != nil {
			return false, false, 0, 0, 0, 0, fmt.Errorf("insert audio cache: %w", err)
		}
		if segment == AudioCacheSegmentWindow {
			windowDelta = entry.ByteSize
			windowEntryDelta = 1
		}
	default:
		return false, false, 0, 0, 0, 0, fmt.Errorf("query existing audio cache: %w", qErr)
	}

	totalDelta := entry.ByteSize - oldSize
	if !existed {
		totalDelta = entry.ByteSize
	}
	if _, err = tx.ExecContext(ctx,
		`INSERT INTO cache_meta (id, total_bytes, window_bytes, total_entries, window_entries)
		 VALUES (1, MAX(0, ?), MAX(0, ?), MAX(0, ?), MAX(0, ?))
		 ON CONFLICT(id) DO UPDATE SET
		   total_bytes = MAX(0, cache_meta.total_bytes + ?),
		   window_bytes = MAX(0, cache_meta.window_bytes + ?),
		   total_entries = MAX(0, cache_meta.total_entries + ?),
		   window_entries = MAX(0, cache_meta.window_entries + ?);`,
		totalDelta, windowDelta, totalEntryDelta, windowEntryDelta,
		totalDelta, windowDelta, totalEntryDelta, windowEntryDelta,
	); err != nil {
		return false, false, 0, 0, 0, 0, fmt.Errorf("update audio cache meta: %w", err)
	}
	if err = tx.QueryRowContext(ctx,
		`SELECT total_bytes, window_bytes, total_entries, window_entries FROM cache_meta WHERE id = 1;`,
	).Scan(&total, &windowBytes, &totalEntries, &windowEntries); err != nil {
		return false, false, 0, 0, 0, 0, fmt.Errorf("read audio cache meta: %w", err)
	}
	return existed, insertedNew, total, windowBytes, totalEntries, windowEntries, nil
}

func (s *Store) updateInMemoryCacheState(
	cacheKey string,
	insertedNew bool,
	lastAccessed time.Time,
	touches map[string]pendingCacheTouch,
	evictedKeys []string,
) {
	if len(evictedKeys) > 0 {
		s.audioCacheEvictions.Add(int64(len(evictedKeys)))
	}
	s.cacheKeysMu.Lock()
	if insertedNew {
		s.addKnownCacheKeyLocked(cacheKey)
	}
	for _, k := range evictedKeys {
		s.removeKnownCacheKeyLocked(k)
	}
	s.cacheKeysMu.Unlock()

	s.touchMu.Lock()
	pruneRef := lastAccessed
	for k, pt := range touches {
		s.lastTouchSync[cacheKeyPrefix(k)] = pt.lastAccessed
		if pt.lastAccessed.After(pruneRef) {
			pruneRef = pt.lastAccessed
		}
	}
	s.lastTouchSync[cacheKeyPrefix(cacheKey)] = lastAccessed
	delete(s.pendingTouch, cacheKey)
	for _, k := range evictedKeys {
		delete(s.pendingTouch, k)
		delete(s.lastTouchSync, cacheKeyPrefix(k))
	}
	s.pruneTouchSyncLocked(pruneRef)
	s.touchMu.Unlock()
}
