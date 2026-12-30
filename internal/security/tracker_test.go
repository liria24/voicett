package security

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func TestTrackerCountersAndRingBufferOrder(t *testing.T) {
	base := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	var step int64
	tr := NewTracker(func() time.Time {
		step++
		return base.Add(time.Duration(step) * time.Second)
	})
	tr.SetBootID("boot-123")

	tr.RecordDMRejected("u1", "slash")
	tr.RecordPermissionDenied("g1", "u2", "settings")
	tr.RecordFeedbackCooldownHit("g1", "u3")
	tr.RecordDictInvalidRegex("g2", "u4")
	tr.RecordDictMutation("g2", "u4", "add")
	tr.RecordGuildJoin("g3")
	tr.RecordGuildLeave("g3")
	tr.RecordTTSEnqueueError("g1", "queue_full")
	tr.RecordHTTPAuthFailure("/v1/admin/overview?secret=1", "invalid_token")
	tr.RecordHTTPStaticBearerUse("/v1/telemetry")
	tr.RecordHTTPNotFoundProbe("/.env?foo=bar")
	tr.RecordFeedbackSubmitted(42)
	tr.RecordFeedbackSubmitted(17) // monotonic max

	snap := tr.Snapshot()
	if snap.BootID != "boot-123" {
		t.Fatalf("boot_id = %q, want boot-123", snap.BootID)
	}
	if snap.LatestFeedbackID != 42 {
		t.Fatalf("latest_feedback_id = %d, want 42", snap.LatestFeedbackID)
	}
	if snap.Counters.DMRejected != 1 ||
		snap.Counters.PermissionDenied != 1 ||
		snap.Counters.FeedbackCooldownHits != 1 ||
		snap.Counters.DictInvalidRegex != 1 ||
		snap.Counters.DictMutations != 1 ||
		snap.Counters.GuildJoins != 1 ||
		snap.Counters.GuildLeaves != 1 ||
		snap.Counters.TTSEnqueueErrors != 1 ||
		snap.Counters.HTTPAuthFailures != 1 ||
		snap.Counters.HTTPStaticBearerUses != 1 ||
		snap.Counters.HTTPNotFoundProbes != 1 {
		t.Fatalf("unexpected counters: %+v", snap.Counters)
	}
	if len(snap.RecentEvents) != 11 {
		t.Fatalf("recent events len = %d, want 11", len(snap.RecentEvents))
	}
	if snap.RecentEvents[0].Kind != "http_not_found" || snap.RecentEvents[0].Target != "/.env" {
		t.Fatalf("unexpected newest event: %+v", snap.RecentEvents[0])
	}
	if snap.RecentEvents[2].Target != "/v1/admin/overview" {
		t.Fatalf("expected query string stripped from auth failure path, got %q", snap.RecentEvents[2].Target)
	}
}

func TestTrackerProbeFloodCannotEvictHighSignalEvents(t *testing.T) {
	now := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	tr := NewTracker(func() time.Time { return now })
	tr.SetHTTPPushCooldown(0)

	tr.RecordPermissionDenied("g1", "u1", "settings")
	tr.RecordHTTPStaticBearerUse("/v1/telemetry")

	for i := 0; i < 100; i++ {
		now = now.Add(time.Millisecond)
		tr.RecordHTTPNotFoundProbe(fmt.Sprintf("/scan-%d", i))
	}

	snap := tr.Snapshot()
	if snap.Counters.HTTPNotFoundProbes != 100 {
		t.Fatalf("probes = %d, want 100", snap.Counters.HTTPNotFoundProbes)
	}
	var hasPermDenied, hasStaticBearer bool
	probeCount := 0
	for _, ev := range snap.RecentEvents {
		switch ev.Kind {
		case "permission_denied":
			hasPermDenied = true
		case "http_static_bearer":
			hasStaticBearer = true
		case "http_not_found":
			probeCount++
		}
	}
	if !hasPermDenied || !hasStaticBearer {
		t.Fatalf("404 probe flood evicted high-signal events: perm=%v static=%v", hasPermDenied, hasStaticBearer)
	}
	if probeCount != maxProbeEvents {
		t.Fatalf("probeCount = %d, want %d", probeCount, maxProbeEvents)
	}
}

func TestTrackerHTTPPushThrottlingPreservesExactCounters(t *testing.T) {
	now := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	tr := NewTracker(func() time.Time { return now })

	for i := 0; i < 25; i++ {
		tr.RecordHTTPAuthFailure("/v1/admin/overview", "invalid_token")
		tr.RecordHTTPNotFoundProbe("/.env")
		tr.RecordTTSEnqueueError("g1", "queue_full")
		tr.RecordDMRejected("u1", "slash")
	}
	snap := tr.Snapshot()
	if snap.Counters.HTTPAuthFailures != 25 ||
		snap.Counters.HTTPNotFoundProbes != 25 ||
		snap.Counters.TTSEnqueueErrors != 25 ||
		snap.Counters.DMRejected != 25 {
		t.Fatalf("counters must stay exact under throttling: %+v", snap.Counters)
	}
	if len(snap.RecentEvents) != 4 {
		t.Fatalf("expected 4 throttled ring entries within cooldown, got %d", len(snap.RecentEvents))
	}
}

func TestTrackerRingBufferBoundsAndConcurrency(t *testing.T) {
	tr := NewTracker(nil)
	tr.SetHTTPPushCooldown(0)

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				tr.RecordDMRejected(fmt.Sprintf("u-%d", id), "slash")
				tr.RecordHTTPNotFoundProbe(fmt.Sprintf("/probe-%d-%d", id, i))
			}
		}(g)
	}
	for r := 0; r < 2; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				_ = tr.Snapshot()
			}
		}()
	}
	wg.Wait()

	snap := tr.Snapshot()
	if snap.Counters.HTTPNotFoundProbes != 150 || snap.Counters.DMRejected != 150 {
		t.Fatalf("unexpected concurrent counters: %+v", snap.Counters)
	}
	if len(snap.RecentEvents) != maxRecentEvents {
		t.Fatalf("recent events len = %d, want %d", len(snap.RecentEvents), maxRecentEvents)
	}
}

func TestNilTrackerIsSafe(t *testing.T) {
	var tr *Tracker
	tr.SetBootID("ignored")
	tr.SetHTTPPushCooldown(0)
	tr.RecordDMRejected("u1", "slash")
	tr.RecordHTTPAuthFailure("/v1/admin/overview", "invalid_token")
	snap := tr.Snapshot()
	if snap.Counters.DMRejected != 0 || len(snap.RecentEvents) != 0 {
		t.Fatalf("unexpected nil snapshot: %+v", snap)
	}
}

func TestTrackerThrottlingSurvivesBackwardClockJump(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	tr := NewTracker(func() time.Time { return now })
	tr.SetHTTPPushCooldown(time.Second)

	// First push succeeds; duplicate within cooldown is throttled.
	tr.RecordHTTPAuthFailure("/v1/admin/overview", "invalid_token")
	now = now.Add(200 * time.Millisecond)
	tr.RecordHTTPAuthFailure("/v1/admin/overview", "invalid_token")
	if got := len(tr.Snapshot().RecentEvents); got != 1 {
		t.Fatalf("expected 1 event within cooldown, got %d", got)
	}

	// Simulate an NTP backward wall-clock jump of 10 minutes: throttling must NOT lock out events.
	now = now.Add(-10 * time.Minute)
	tr.RecordHTTPAuthFailure("/v1/admin/overview", "invalid_token")
	if got := len(tr.Snapshot().RecentEvents); got != 2 {
		t.Fatalf("expected event accepted after backward clock jump, got %d", got)
	}

	// Subsequent cooldown still applies after the jump.
	now = now.Add(200 * time.Millisecond)
	tr.RecordHTTPAuthFailure("/v1/admin/overview", "invalid_token")
	if got := len(tr.Snapshot().RecentEvents); got != 2 {
		t.Fatalf("expected throttling re-engaged after jump, got %d", got)
	}

	now = now.Add(time.Second)
	tr.RecordHTTPAuthFailure("/v1/admin/overview", "invalid_token")
	if got := len(tr.Snapshot().RecentEvents); got != 3 {
		t.Fatalf("expected event accepted after cooldown elapsed, got %d", got)
	}
}

func TestClampFieldControlCharsAndRuneBounds(t *testing.T) {
	t.Parallel()
	// Control characters (\r, \n, \t, \x00, \x1b, \x7f) must be stripped/replaced cleanly.
	cleaned := clampField("  /v1/admin\r\n\x00\x1b[31m\x7ftest  ", maxFieldRunes, true)
	if strings.ContainsAny(cleaned, "\r\n\x00\x1b\x7f") {
		t.Fatalf("clampField retained control characters: %q", cleaned)
	}
	if !strings.Contains(cleaned, "/v1/admin") || !strings.Contains(cleaned, "test") {
		t.Fatalf("clampField corrupted valid content: %q", cleaned)
	}

	// Multi-byte UTF-8 input exceeding maxFieldRunes must truncate cleanly at rune boundary.
	longJP := strings.Repeat("あ", maxFieldRunes+40)
	clamped := clampField(longJP, maxFieldRunes, true)
	if !utf8.ValidString(clamped) {
		t.Fatalf("clampField produced invalid UTF-8: %q", clamped)
	}
	if got := utf8.RuneCountInString(clamped); got != maxFieldRunes {
		t.Fatalf("clampField rune count = %d, want %d", got, maxFieldRunes)
	}
}
