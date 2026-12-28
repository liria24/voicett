package store

import (
	"container/heap"
	"context"
	"database/sql"
	"fmt"
	"math"
)

type cacheCandidate struct {
	key            string
	byteSize       int64
	segment        string
	hitScore       float64
	scoreUpdatedAt int64
	lastAccessedAt int64
	createdAt      int64
	decayedScore   float64
}

type mainCandidateHeap []cacheCandidate

func (h mainCandidateHeap) Len() int { return len(h) }
func (h mainCandidateHeap) Less(i, j int) bool {
	if math.Abs(h[i].decayedScore-h[j].decayedScore) > 1e-9 {
		return h[i].decayedScore < h[j].decayedScore
	}
	if h[i].lastAccessedAt != h[j].lastAccessedAt {
		return h[i].lastAccessedAt < h[j].lastAccessedAt
	}
	if h[i].createdAt != h[j].createdAt {
		return h[i].createdAt < h[j].createdAt
	}
	return h[i].key < h[j].key
}
func (h mainCandidateHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *mainCandidateHeap) Push(x any)   { *h = append(*h, x.(cacheCandidate)) }
func (h *mainCandidateHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	*h = old[:n-1]
	return item
}

func scanCacheCandidate(rows *sql.Rows) (cacheCandidate, error) {
	var c cacheCandidate
	if err := rows.Scan(&c.key, &c.byteSize, &c.segment, &c.hitScore, &c.scoreUpdatedAt, &c.lastAccessedAt, &c.createdAt); err != nil {
		return cacheCandidate{}, err
	}
	if c.scoreUpdatedAt == 0 {
		c.scoreUpdatedAt = c.lastAccessedAt
	}
	return c, nil
}

func (s *Store) queryWindowBatch(
	ctx context.Context,
	tx *sql.Tx,
	excludeKey string,
	hasCursor bool,
	cursorLast, cursorCreated int64,
	cursorKey string,
) ([]cacheCandidate, error) {
	return s.querySegmentLRUBatch(ctx, tx, AudioCacheSegmentWindow, excludeKey, hasCursor, cursorLast, cursorCreated, cursorKey)
}

func (s *Store) querySegmentLRUBatch(
	ctx context.Context,
	tx *sql.Tx,
	segment string,
	excludeKey string,
	hasCursor bool,
	cursorLast, cursorCreated int64,
	cursorKey string,
) ([]cacheCandidate, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if !hasCursor {
		rows, err = tx.QueryContext(ctx,
			`SELECT cache_key, byte_size, segment, hit_score, score_updated_at, last_accessed_at, created_at
			 FROM audio_cache
			 WHERE segment = ? AND cache_key != ?
			 ORDER BY last_accessed_at ASC, created_at ASC, cache_key ASC
			 LIMIT ?;`,
			segment, excludeKey, evictScanBatchSize,
		)
	} else {
		rows, err = tx.QueryContext(ctx,
			`SELECT cache_key, byte_size, segment, hit_score, score_updated_at, last_accessed_at, created_at
			 FROM audio_cache
			 WHERE segment = ? AND cache_key != ?
			   AND (last_accessed_at > ?
			        OR (last_accessed_at = ? AND created_at > ?)
			        OR (last_accessed_at = ? AND created_at = ? AND cache_key > ?))
			 ORDER BY last_accessed_at ASC, created_at ASC, cache_key ASC
			 LIMIT ?;`,
			segment, excludeKey,
			cursorLast, cursorLast, cursorCreated, cursorLast, cursorCreated, cursorKey,
			evictScanBatchSize,
		)
	}
	if err != nil {
		return nil, err
	}
	return collectRows(rows, scanCacheCandidate)
}

func (s *Store) queryMainBatch(
	ctx context.Context,
	tx *sql.Tx,
	excludeKey string,
	hasCursor bool,
	cursorScore float64,
	cursorLast int64,
	cursorKey string,
) ([]cacheCandidate, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if !hasCursor {
		rows, err = tx.QueryContext(ctx,
			`SELECT cache_key, byte_size, segment, hit_score, score_updated_at, last_accessed_at, created_at
			 FROM audio_cache
			 WHERE segment = ? AND cache_key != ?
			 ORDER BY hit_score ASC, last_accessed_at ASC, cache_key ASC
			 LIMIT ?;`,
			AudioCacheSegmentMain, excludeKey, evictScanBatchSize,
		)
	} else {
		rows, err = tx.QueryContext(ctx,
			`SELECT cache_key, byte_size, segment, hit_score, score_updated_at, last_accessed_at, created_at
			 FROM audio_cache
			 WHERE segment = ? AND cache_key != ?
			   AND (hit_score > ?
			        OR (hit_score = ? AND last_accessed_at > ?)
			        OR (hit_score = ? AND last_accessed_at = ? AND cache_key > ?))
			 ORDER BY hit_score ASC, last_accessed_at ASC, cache_key ASC
			 LIMIT ?;`,
			AudioCacheSegmentMain, excludeKey,
			cursorScore, cursorScore, cursorLast, cursorScore, cursorLast, cursorKey,
			evictScanBatchSize,
		)
	}
	if err != nil {
		return nil, err
	}
	return collectRows(rows, scanCacheCandidate)
}

type cacheEvictionState struct {
	excludeKey        string
	excludeSet        map[string]struct{}
	maxBytes          int64
	maxEntries        int
	targetBytes       int64
	targetEntries     int
	windowBudget      int64
	mainBudget        int64
	windowEntryBudget int
	mainEntryBudget   int
	evalNowUnix       int64

	total         int64
	windowBytes   int64
	mainBytes     int64
	totalEntries  int
	windowEntries int
	mainEntries   int

	mainHeap          mainCandidateHeap
	mainHasCursor     bool
	mainCurScore      float64
	mainCurLast       int64
	mainCurKey        string
	mainExhausted     bool
	mainOldestCursor  bool
	mainOldestLast    int64
	mainOldestCreate  int64
	mainOldestKey     string
	mainOldestExhaust bool
	mainSeenKeys      map[string]struct{}
	mainDBCandidates  int

	winHasCursor bool
	winCurLast   int64
	winCurCreate int64
	winCurKey    string
	winExhausted bool

	promotedSizes map[string]int64
	deferredWin   []cacheCandidate
	evictedKeys   []string
}

func newCacheEvictionState(
	excludeKey string,
	maxBytes int64,
	maxEntries int,
	total, windowBytes int64,
	totalEntries, windowEntries int,
	evalNowUnix int64,
) *cacheEvictionState {
	targetBytes := maxBytes
	if maxBytes >= evictHysteresisMinBytes {
		targetBytes = max(int64(1), (maxBytes*95)/100)
	}
	targetEntries := maxEntries
	if maxEntries >= evictHysteresisMinEntries {
		targetEntries = max(1, (maxEntries*95)/100)
	}
	windowBudget := max(int64(1), targetBytes/5)
	windowEntryBudget := max(1, targetEntries/5)
	st := &cacheEvictionState{
		excludeKey:        excludeKey,
		maxBytes:          maxBytes,
		maxEntries:        maxEntries,
		targetBytes:       targetBytes,
		targetEntries:     targetEntries,
		windowBudget:      windowBudget,
		mainBudget:        targetBytes - windowBudget,
		windowEntryBudget: windowEntryBudget,
		mainEntryBudget:   targetEntries - windowEntryBudget,
		evalNowUnix:       evalNowUnix,
		total:             total,
		windowBytes:       windowBytes,
		mainBytes:         max(int64(0), total-windowBytes),
		totalEntries:      totalEntries,
		windowEntries:     windowEntries,
		mainEntries:       max(0, totalEntries-windowEntries),
		mainSeenKeys:      make(map[string]struct{}),
		promotedSizes:     make(map[string]int64),
	}
	heap.Init(&st.mainHeap)
	return st
}

func (st *cacheEvictionState) isExcluded(key string) bool {
	if key == st.excludeKey {
		return true
	}
	if len(st.excludeSet) == 0 {
		return false
	}
	_, ok := st.excludeSet[key]
	return ok
}

func (st *cacheEvictionState) overCap() bool {
	return (st.targetBytes > 0 && st.total > st.targetBytes) || (st.targetEntries > 0 && st.totalEntries > st.targetEntries)
}

func (st *cacheEvictionState) overWindowCap() bool {
	return (st.targetBytes > 0 && st.windowBytes > st.windowBudget) || (st.targetEntries > 0 && st.windowEntries > st.windowEntryBudget)
}

func (st *cacheEvictionState) canFitMain(sz int64) bool {
	byteOK := st.targetBytes <= 0 || st.mainBytes+sz <= st.mainBudget
	entryOK := st.targetEntries <= 0 || st.mainEntries+1 <= st.mainEntryBudget
	return byteOK && entryOK
}

func (st *cacheEvictionState) markDeletedMain(v cacheCandidate) {
	if sz, wasPromoted := st.promotedSizes[v.key]; wasPromoted {
		delete(st.promotedSizes, v.key)
		st.evictedKeys = append(st.evictedKeys, v.key)
		st.mainBytes -= sz
		st.total -= sz
		st.mainEntries--
		st.totalEntries--
		return
	}
	if st.mainDBCandidates > 0 {
		st.mainDBCandidates--
	}
	st.evictedKeys = append(st.evictedKeys, v.key)
	st.mainBytes -= v.byteSize
	st.total -= v.byteSize
	st.mainEntries--
	st.totalEntries--
}

func (st *cacheEvictionState) markDeletedWindow(wc cacheCandidate) {
	st.evictedKeys = append(st.evictedKeys, wc.key)
	st.windowBytes -= wc.byteSize
	st.total -= wc.byteSize
	st.windowEntries--
	st.totalEntries--
}

func (st *cacheEvictionState) promoteWindow(wc cacheCandidate) {
	st.promotedSizes[wc.key] = wc.byteSize
	wc.segment = AudioCacheSegmentMain
	st.windowBytes -= wc.byteSize
	st.mainBytes += wc.byteSize
	st.windowEntries--
	st.mainEntries++
	heap.Push(&st.mainHeap, wc)
}

func (st *cacheEvictionState) pushMainDBCandidate(mc cacheCandidate) bool {
	if st.isExcluded(mc.key) {
		return false
	}
	if _, seen := st.mainSeenKeys[mc.key]; seen {
		return false
	}
	if _, promoted := st.promotedSizes[mc.key]; promoted {
		return false
	}
	st.mainSeenKeys[mc.key] = struct{}{}
	mc.decayedScore = decayedLFUScore(mc.hitScore, mc.scoreUpdatedAt, st.evalNowUnix)
	heap.Push(&st.mainHeap, mc)
	st.mainDBCandidates++
	return true
}

func (s *Store) ensureColdMainCandidate(ctx context.Context, tx *sql.Tx, st *cacheEvictionState) error {
	if st.mainDBCandidates > 0 {
		return nil
	}
	// Load up to evictMainRefillBatches of lowest raw hit_score rows plus one batch of
	// oldest last_accessed_at rows so strongly time-decayed entries are considered accurately
	// while keeping mainHeap memory strictly bounded even when promoted rows have lower scores.
	for batches := 0; batches < evictMainRefillBatches && !st.mainExhausted; batches++ {
		batch, err := s.queryMainBatch(ctx, tx, st.excludeKey, st.mainHasCursor, st.mainCurScore, st.mainCurLast, st.mainCurKey)
		if err != nil {
			return fmt.Errorf("query main cache batch: %w", err)
		}
		if len(batch) < evictScanBatchSize {
			st.mainExhausted = true
		}
		for _, mc := range batch {
			st.mainHasCursor = true
			st.mainCurScore = mc.hitScore
			st.mainCurLast = mc.lastAccessedAt
			st.mainCurKey = mc.key
			st.pushMainDBCandidate(mc)
		}
	}
	if !st.mainOldestExhaust {
		batch, err := s.querySegmentLRUBatch(ctx, tx, AudioCacheSegmentMain, st.excludeKey, st.mainOldestCursor, st.mainOldestLast, st.mainOldestCreate, st.mainOldestKey)
		if err != nil {
			return fmt.Errorf("query oldest main cache batch: %w", err)
		}
		if len(batch) < evictScanBatchSize {
			st.mainOldestExhaust = true
		}
		for _, mc := range batch {
			st.mainOldestCursor = true
			st.mainOldestLast = mc.lastAccessedAt
			st.mainOldestCreate = mc.createdAt
			st.mainOldestKey = mc.key
			st.pushMainDBCandidate(mc)
		}
	}
	// If every row in the refill window was already seen via the other cursor, advance until
	// at least one unseen DB candidate is loaded or both cursors are exhausted.
	for st.mainDBCandidates == 0 && (!st.mainExhausted || !st.mainOldestExhaust) {
		if !st.mainExhausted {
			batch, err := s.queryMainBatch(ctx, tx, st.excludeKey, st.mainHasCursor, st.mainCurScore, st.mainCurLast, st.mainCurKey)
			if err != nil {
				return fmt.Errorf("query main cache batch: %w", err)
			}
			if len(batch) < evictScanBatchSize {
				st.mainExhausted = true
			}
			for _, mc := range batch {
				st.mainHasCursor = true
				st.mainCurScore = mc.hitScore
				st.mainCurLast = mc.lastAccessedAt
				st.mainCurKey = mc.key
				st.pushMainDBCandidate(mc)
			}
		}
		if st.mainDBCandidates == 0 && !st.mainOldestExhaust {
			batch, err := s.querySegmentLRUBatch(ctx, tx, AudioCacheSegmentMain, st.excludeKey, st.mainOldestCursor, st.mainOldestLast, st.mainOldestCreate, st.mainOldestKey)
			if err != nil {
				return fmt.Errorf("query oldest main cache batch: %w", err)
			}
			if len(batch) < evictScanBatchSize {
				st.mainOldestExhaust = true
			}
			for _, mc := range batch {
				st.mainOldestCursor = true
				st.mainOldestLast = mc.lastAccessedAt
				st.mainOldestCreate = mc.createdAt
				st.mainOldestKey = mc.key
				st.pushMainDBCandidate(mc)
			}
		}
	}
	return nil
}

// trimWindowAndAdmitTx trims Window (20%) using LRU order and TinyLFU admission against Main (80%).
func (s *Store) trimWindowAndAdmitTx(ctx context.Context, tx *sql.Tx, st *cacheEvictionState) error {
	for st.overCap() && st.overWindowCap() && !st.winExhausted {
		batch, err := s.queryWindowBatch(ctx, tx, st.excludeKey, st.winHasCursor, st.winCurLast, st.winCurCreate, st.winCurKey)
		if err != nil {
			return fmt.Errorf("query window cache batch: %w", err)
		}
		if len(batch) < evictScanBatchSize {
			st.winExhausted = true
		}
		if len(batch) == 0 {
			break
		}
		for _, wc := range batch {
			st.winHasCursor = true
			st.winCurLast = wc.lastAccessedAt
			st.winCurCreate = wc.createdAt
			st.winCurKey = wc.key
			if st.isExcluded(wc.key) {
				continue
			}
			if !st.overCap() || !st.overWindowCap() {
				st.deferredWin = append(st.deferredWin, wc)
				continue
			}
			wc.decayedScore = decayedLFUScore(wc.hitScore, wc.scoreUpdatedAt, st.evalNowUnix)
			if st.maxBytes <= 0 || wc.byteSize <= st.mainBudget {
				if wc.decayedScore > 1.0 && st.canFitMain(wc.byteSize) {
					st.promoteWindow(wc)
					continue
				}
				if err := s.ensureColdMainCandidate(ctx, tx, st); err != nil {
					return err
				}
				if st.mainHeap.Len() > 0 && wc.decayedScore > st.mainHeap[0].decayedScore+1e-9 {
					victim := heap.Pop(&st.mainHeap).(cacheCandidate)
					st.markDeletedMain(victim)
					st.promoteWindow(wc)
					continue
				}
			}
			st.markDeletedWindow(wc)
		}
	}
	return nil
}

// evictMainToCapTx evicts lowest time-decayed LFU entries from Main (80%) while still over capacity.
func (s *Store) evictMainToCapTx(ctx context.Context, tx *sql.Tx, st *cacheEvictionState) error {
	for st.overCap() {
		if err := s.ensureColdMainCandidate(ctx, tx, st); err != nil {
			return err
		}
		if st.mainHeap.Len() == 0 {
			break
		}
		victim := heap.Pop(&st.mainHeap).(cacheCandidate)
		st.markDeletedMain(victim)
	}
	return nil
}

// evictWindowFallbackTx enforces the hard cap by evicting remaining Window entries (LRU).
func (s *Store) evictWindowFallbackTx(ctx context.Context, tx *sql.Tx, st *cacheEvictionState) error {
	for _, wc := range st.deferredWin {
		if !st.overCap() {
			break
		}
		if st.isExcluded(wc.key) {
			continue
		}
		st.markDeletedWindow(wc)
	}
	for st.overCap() && !st.winExhausted {
		batch, err := s.queryWindowBatch(ctx, tx, st.excludeKey, st.winHasCursor, st.winCurLast, st.winCurCreate, st.winCurKey)
		if err != nil {
			return fmt.Errorf("query fallback window batch: %w", err)
		}
		if len(batch) < evictScanBatchSize {
			st.winExhausted = true
		}
		if len(batch) == 0 {
			break
		}
		for _, wc := range batch {
			st.winHasCursor = true
			st.winCurLast = wc.lastAccessedAt
			st.winCurCreate = wc.createdAt
			st.winCurKey = wc.key
			if st.isExcluded(wc.key) {
				continue
			}
			if !st.overCap() {
				break
			}
			st.markDeletedWindow(wc)
		}
	}
	return nil
}

func (s *Store) applyEvictionBatchesTx(ctx context.Context, tx *sql.Tx, st *cacheEvictionState) error {
	if len(st.promotedSizes) > 0 {
		promotedKeys := make([]string, 0, len(st.promotedSizes))
		for k := range st.promotedSizes {
			promotedKeys = append(promotedKeys, k)
		}
		if err := execBatchIN(
			ctx, tx,
			`UPDATE audio_cache SET segment = ? WHERE cache_key IN (`,
			`);`,
			[]any{AudioCacheSegmentMain},
			promotedKeys,
			evictDeleteBatchSize,
		); err != nil {
			return fmt.Errorf("batch promote audio cache: %w", err)
		}
	}
	if err := execBatchIN(
		ctx, tx,
		`DELETE FROM audio_cache WHERE cache_key IN (`,
		`);`,
		nil,
		st.evictedKeys,
		evictDeleteBatchSize,
	); err != nil {
		return fmt.Errorf("batch evict audio cache: %w", err)
	}
	total := max(int64(0), st.total)
	windowBytes := max(int64(0), st.windowBytes)
	totalEntries := max(0, st.totalEntries)
	windowEntries := max(0, st.windowEntries)
	if _, err := tx.ExecContext(ctx,
		`UPDATE cache_meta SET total_bytes = ?, window_bytes = ?, total_entries = ?, window_entries = ? WHERE id = 1;`,
		total, windowBytes, totalEntries, windowEntries,
	); err != nil {
		return fmt.Errorf("finalize audio cache meta: %w", err)
	}
	return nil
}
