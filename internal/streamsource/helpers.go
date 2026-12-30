package streamsource

import (
	"context"
	"math/rand/v2"
	"time"
)

// tokenInvalidator is optionally implemented by TokenProvider (e.g. *TokenClient) so stream
// sources can evict a cached access token immediately when an upstream API rejects it with 401.
type tokenInvalidator interface {
	Invalidate(provider, providerAccountID, expectedUserID string)
}

// seenIDRing tracks a bounded FIFO set of recently processed platform message IDs to deduplicate
// redelivered WebSocket notifications or overlapping live chat poll pages.
type seenIDRing struct {
	ring []string
	head int
	set  map[string]struct{}
}

func newSeenIDRing(capacity int) seenIDRing {
	if capacity <= 0 {
		capacity = 1
	}
	return seenIDRing{
		ring: make([]string, capacity),
		set:  make(map[string]struct{}, capacity),
	}
}

func (r *seenIDRing) Seen(id string) bool {
	if id == "" || len(r.ring) == 0 {
		return false
	}
	if _, exists := r.set[id]; exists {
		return true
	}
	if prev := r.ring[r.head]; prev != "" {
		delete(r.set, prev)
	}
	r.ring[r.head] = id
	r.head = (r.head + 1) % len(r.ring)
	r.set[id] = struct{}{}
	return false
}

func sleepWithContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func sleepWithJitter(ctx context.Context, base time.Duration) bool {
	if base <= 0 {
		base = time.Second
	}
	jitter := time.Duration(rand.Int64N(int64(base/2) + 1))
	return sleepWithContext(ctx, base+jitter)
}

func jitterBackoff(cur, maxBackoff, fallback time.Duration) time.Duration {
	if cur <= 0 {
		cur = fallback
	}
	if maxBackoff > 0 && cur > maxBackoff {
		cur = maxBackoff
	}
	jitterRange := max(int64(cur/4), int64(time.Millisecond))
	return cur + time.Duration(rand.Int64N(jitterRange))
}
