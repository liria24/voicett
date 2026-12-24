package store

import (
	"context"
	"database/sql"
	"time"
)

// recordPendingCacheTouch buffers a hit in memory and triggers a non-blocking async flush at most
// once per 5-minute throttle window, or early once pendingTouch reaches pendingTouchFlushThreshold,
// with a hard cap at maxPendingTouchEntries.
func (s *Store) recordPendingCacheTouch(cacheKey string, prevLastAccessed, now time.Time) {
	keyPrefix := cacheKeyPrefix(cacheKey)
	s.touchMu.Lock()
	_, exists := s.pendingTouch[cacheKey]
	if !exists && len(s.pendingTouch) >= maxPendingTouchEntries {
		s.touchMu.Unlock()
		if s.touchFlushCh != nil {
			select {
			case s.touchFlushCh <- struct{}{}:
			default:
			}
		}
		return
	}
	pt := s.pendingTouch[cacheKey]
	pt.hits++
	if now.After(pt.lastAccessed) {
		pt.lastAccessed = now
	}
	s.pendingTouch[cacheKey] = pt
	lastSync := s.lastTouchSync[keyPrefix]
	shouldFlush := len(s.pendingTouch) >= pendingTouchFlushThreshold ||
		(!lastSync.IsZero() && now.Sub(lastSync) >= audioCacheTouchThrottle) ||
		(lastSync.IsZero() && now.Sub(prevLastAccessed) >= audioCacheTouchThrottle)
	s.touchMu.Unlock()

	if shouldFlush && s.touchFlushCh != nil {
		select {
		case s.touchFlushCh <- struct{}{}:
		default:
		}
	}
}

func (s *Store) takePendingTouches() map[string]pendingCacheTouch {
	s.touchMu.Lock()
	defer s.touchMu.Unlock()
	if len(s.pendingTouch) == 0 {
		return nil
	}
	out := s.pendingTouch
	s.pendingTouch = make(map[string]pendingCacheTouch)
	return out
}

func (s *Store) restorePendingTouches(touches map[string]pendingCacheTouch) {
	if len(touches) == 0 {
		return
	}
	s.touchMu.Lock()
	defer s.touchMu.Unlock()
	for k, v := range touches {
		cur, exists := s.pendingTouch[k]
		if !exists && len(s.pendingTouch) >= maxPendingTouchEntries {
			continue
		}
		cur.hits += v.hits
		if v.lastAccessed.After(cur.lastAccessed) {
			cur.lastAccessed = v.lastAccessed
		}
		s.pendingTouch[k] = cur
	}
}

func (s *Store) flushPendingCacheTouches(ctx context.Context) error {
	if err := s.waitCacheReady(ctx); err != nil {
		return err
	}
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	touches := s.takePendingTouches()
	if len(touches) == 0 {
		return nil
	}
	if err := withImmediateTx(ctx, s.cache.writer, func(tx *sql.Tx) error {
		return s.flushCacheTouchesTx(ctx, tx, touches)
	}); err != nil {
		s.restorePendingTouches(touches)
		return err
	}
	s.touchMu.Lock()
	var pruneRef time.Time
	for k, pt := range touches {
		s.lastTouchSync[cacheKeyPrefix(k)] = pt.lastAccessed
		if pt.lastAccessed.After(pruneRef) {
			pruneRef = pt.lastAccessed
		}
	}
	s.pruneTouchSyncLocked(pruneRef)
	s.touchMu.Unlock()
	return nil
}

func (s *Store) pruneTouchSyncLocked(ref time.Time) {
	if ref.IsZero() || len(s.lastTouchSync) == 0 {
		return
	}
	cutoff := ref.Add(-2 * audioCacheTouchThrottle)
	for p, ts := range s.lastTouchSync {
		if ts.Before(cutoff) {
			delete(s.lastTouchSync, p)
		}
	}
}

func (s *Store) flushCacheTouchesTx(ctx context.Context, tx *sql.Tx, touches map[string]pendingCacheTouch) error {
	if len(touches) == 0 {
		return nil
	}
	halfLife := AudioCacheDecayHalfLife.Seconds()
	updStmt, err := tx.PrepareContext(ctx,
		`UPDATE audio_cache
		 SET
		   hit_score = CASE
		     WHEN COALESCE(NULLIF(score_updated_at, 0), last_accessed_at) >= MAX(last_accessed_at, ?)
		       THEN hit_score + ?
		     ELSE hit_score * POWER(0.5, CAST((MAX(last_accessed_at, ?) - COALESCE(NULLIF(score_updated_at, 0), last_accessed_at)) AS REAL) / ?) + ?
		   END,
		   score_updated_at = MAX(last_accessed_at, ?),
		   last_accessed_at = MAX(last_accessed_at, ?)
		 WHERE cache_key = ?;`,
	)
	if err != nil {
		return err
	}
	defer updStmt.Close()

	for k, pt := range touches {
		if pt.hits <= 0 {
			continue
		}
		touchUnix := pt.lastAccessed.Unix()
		hits := float64(pt.hits)
		if _, err := updStmt.ExecContext(ctx, touchUnix, hits, touchUnix, halfLife, hits, touchUnix, touchUnix, k); err != nil {
			return err
		}
	}
	return nil
}
