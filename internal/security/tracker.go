package security

import (
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	maxRecentEvents         = 50
	maxProbeEvents          = 16
	maxFieldRunes           = 128
	defaultHTTPPushCooldown = time.Second
	throttleUnset           = math.MinInt64
)

// Counters holds cumulative process-lifetime security counters.
// All fields are monotonically increasing until process restart (boot_id change).
type Counters struct {
	DMRejected           int64 `json:"dm_rejected"`
	PermissionDenied     int64 `json:"permission_denied"`
	FeedbackCooldownHits int64 `json:"feedback_cooldown_hits"`
	DictInvalidRegex     int64 `json:"dict_invalid_regex"`
	DictMutations        int64 `json:"dict_mutations"`
	GuildJoins           int64 `json:"guild_joins"`
	GuildLeaves          int64 `json:"guild_leaves"`
	TTSEnqueueErrors     int64 `json:"tts_enqueue_errors"`
	HTTPAuthFailures     int64 `json:"http_auth_failures"`
	HTTPStaticBearerUses int64 `json:"http_static_bearer_uses"`
	HTTPNotFoundProbes   int64 `json:"http_not_found_probes"`
}

// Event represents one privacy-safe security signal stored in the bounded ring buffer.
// User message content, tokens, and secrets must never be stored in Event fields.
type Event struct {
	Timestamp string `json:"timestamp"`
	Kind      string `json:"kind"`
	Target    string `json:"target,omitempty"`
	Actor     string `json:"actor,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

// Snapshot is returned by OIDC-protected GET /v1/admin/security.
type Snapshot struct {
	Timestamp        string   `json:"timestamp"`
	BootID           string   `json:"boot_id,omitempty"`
	StartedAt        string   `json:"started_at"`
	LatestFeedbackID int64    `json:"latest_feedback_id,omitempty"`
	Counters         Counters `json:"counters"`
	RecentEvents     []Event  `json:"recent_events"`
}

type ringEvent struct {
	ts     time.Time
	kind   string
	target string
	actor  string
	detail string
}

// Tracker records lightweight, sleep-safe, bounded-memory security telemetry in process memory.
// High-signal events and noisy unauthenticated 404 probes use separate ring buffers so scanner
// floods cannot evict Discord or authenticated audit signals, and noisy HTTP ring pushes are
// rate-limited while keeping atomic counters exact.
type Tracker struct {
	startedAt        time.Time
	startedAtStr     string
	nowFn            func() time.Time
	httpPushCooldown atomic.Int64

	dmRejected           atomic.Int64
	permissionDenied     atomic.Int64
	feedbackCooldownHits atomic.Int64
	dictInvalidRegex     atomic.Int64
	dictMutations        atomic.Int64
	guildJoins           atomic.Int64
	guildLeaves          atomic.Int64
	ttsEnqueueErrors     atomic.Int64
	httpAuthFailures     atomic.Int64
	httpStaticBearerUses atomic.Int64
	httpNotFoundProbes   atomic.Int64
	latestFeedbackID     atomic.Int64

	lastAuthPushNs         atomic.Int64
	lastProbePushNs        atomic.Int64
	lastStaticBearerPushNs atomic.Int64
	lastTTSErrPushNs       atomic.Int64
	lastDMPushNs           atomic.Int64
	lastPermPushNs         atomic.Int64

	mu         sync.RWMutex
	bootID     string
	ring       [maxRecentEvents]ringEvent
	head       int
	count      int
	probeRing  [maxProbeEvents]ringEvent
	probeHead  int
	probeCount int
}

// NewTracker constructs a Tracker with separated fixed-size ring buffers.
func NewTracker(nowFn func() time.Time) *Tracker {
	if nowFn == nil {
		nowFn = time.Now
	}
	startedAt := nowFn()
	tr := &Tracker{
		startedAt:    startedAt,
		startedAtStr: startedAt.UTC().Format(time.RFC3339),
		nowFn:        nowFn,
	}
	tr.httpPushCooldown.Store(int64(defaultHTTPPushCooldown))
	tr.lastAuthPushNs.Store(throttleUnset)
	tr.lastProbePushNs.Store(throttleUnset)
	tr.lastStaticBearerPushNs.Store(throttleUnset)
	tr.lastTTSErrPushNs.Store(throttleUnset)
	tr.lastDMPushNs.Store(throttleUnset)
	tr.lastPermPushNs.Store(throttleUnset)
	return tr
}

// SetHTTPPushCooldown overrides the ring-buffer push cooldown for noisy HTTP 401/404 events.
// Setting d <= 0 disables throttling (useful in unit tests).
func (t *Tracker) SetHTTPPushCooldown(d time.Duration) {
	if t == nil {
		return
	}
	if d <= 0 {
		t.httpPushCooldown.Store(0)
		return
	}
	t.httpPushCooldown.Store(int64(d))
}

// SetBootID associates the HTTP server boot_id with security snapshots so external
// pollers can accurately reset counter deltas across process restarts.
func (t *Tracker) SetBootID(bootID string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.bootID = strings.TrimSpace(bootID)
	t.mu.Unlock()
}

// RecordFeedbackSubmitted updates the highest feedback ID recorded since boot
// in pure process memory so external pollers can skip SQLite /v1/admin/feedback
// queries during idle periods when no new feedback has arrived.
func (t *Tracker) RecordFeedbackSubmitted(id int64) {
	if t == nil || id <= 0 {
		return
	}
	for {
		cur := t.latestFeedbackID.Load()
		if id <= cur {
			return
		}
		if t.latestFeedbackID.CompareAndSwap(cur, id) {
			return
		}
	}
}

func (t *Tracker) RecordDMRejected(actor, detail string) {
	if t == nil {
		return
	}
	t.dmRejected.Add(1)
	now := t.nowFn()
	if !t.allowThrottledPush(&t.lastDMPushNs, now) {
		return
	}
	t.pushSignalAt(now.UTC(), "dm_rejected", "", actor, detail, false)
}

func (t *Tracker) RecordPermissionDenied(guildID, actor, detail string) {
	if t == nil {
		return
	}
	t.permissionDenied.Add(1)
	now := t.nowFn()
	if !t.allowThrottledPush(&t.lastPermPushNs, now) {
		return
	}
	t.pushSignalAt(now.UTC(), "permission_denied", guildID, actor, detail, false)
}

func (t *Tracker) RecordFeedbackCooldownHit(guildID, actor string) {
	if t == nil {
		return
	}
	t.feedbackCooldownHits.Add(1)
	t.pushSignal("feedback_cooldown", guildID, actor, "cooldown_exceeded", false)
}

func (t *Tracker) RecordDictInvalidRegex(guildID, actor string) {
	if t == nil {
		return
	}
	t.dictInvalidRegex.Add(1)
	t.pushSignal("dict_invalid_regex", guildID, actor, "invalid_regex", false)
}

func (t *Tracker) RecordDictMutation(guildID, actor, action string) {
	if t == nil {
		return
	}
	t.dictMutations.Add(1)
	t.pushSignal("dict_mutation", guildID, actor, action, false)
}

func (t *Tracker) RecordGuildJoin(guildID string) {
	if t == nil {
		return
	}
	t.guildJoins.Add(1)
	t.pushSignal("guild_join", guildID, "", "joined", false)
}

func (t *Tracker) RecordGuildLeave(guildID string) {
	if t == nil {
		return
	}
	t.guildLeaves.Add(1)
	t.pushSignal("guild_leave", guildID, "", "left", false)
}

func (t *Tracker) RecordTTSEnqueueError(guildID, detail string) {
	if t == nil {
		return
	}
	t.ttsEnqueueErrors.Add(1)
	now := t.nowFn()
	if !t.allowThrottledPush(&t.lastTTSErrPushNs, now) {
		return
	}
	t.pushSignalAt(now.UTC(), "tts_enqueue_error", guildID, "", detail, false)
}

func (t *Tracker) RecordHTTPAuthFailure(path, code string) {
	if t == nil {
		return
	}
	t.httpAuthFailures.Add(1)
	now := t.nowFn()
	if !t.allowThrottledPush(&t.lastAuthPushNs, now) {
		return
	}
	t.pushSignalAt(now.UTC(), "http_auth_failure", sanitizePath(path), "", code, true)
}

func (t *Tracker) RecordHTTPStaticBearerUse(path string) {
	if t == nil {
		return
	}
	t.httpStaticBearerUses.Add(1)
	now := t.nowFn()
	if !t.allowThrottledPush(&t.lastStaticBearerPushNs, now) {
		return
	}
	t.pushSignalAt(now.UTC(), "http_static_bearer", sanitizePath(path), "", "static_bearer_accepted", true)
}

func (t *Tracker) RecordHTTPNotFoundProbe(path string) {
	if t == nil {
		return
	}
	t.httpNotFoundProbes.Add(1)
	now := t.nowFn()
	if !t.allowThrottledPush(&t.lastProbePushNs, now) {
		return
	}
	ev := ringEvent{
		ts:     now.UTC(),
		kind:   "http_not_found",
		target: clampField(sanitizePath(path), maxFieldRunes, true),
		detail: "not_found",
	}
	t.mu.Lock()
	t.probeRing[t.probeHead] = ev
	t.probeHead = (t.probeHead + 1) % maxProbeEvents
	if t.probeCount < maxProbeEvents {
		t.probeCount++
	}
	t.mu.Unlock()
}

// Snapshot returns current cumulative counters and recent events ordered newest-first.
func (t *Tracker) Snapshot() Snapshot {
	if t == nil {
		return Snapshot{
			Timestamp:    time.Now().UTC().Format(time.RFC3339),
			RecentEvents: make([]Event, 0),
		}
	}
	now := t.nowFn().UTC()

	var rawBuf [maxRecentEvents + maxProbeEvents]ringEvent
	t.mu.RLock()
	bootID := t.bootID
	sigCount := t.count
	probeCount := t.probeCount
	n := 0
	for i := 0; i < sigCount; i++ {
		idx := (t.head - 1 - i + maxRecentEvents) % maxRecentEvents
		rawBuf[n] = t.ring[idx]
		n++
	}
	for i := 0; i < probeCount; i++ {
		idx := (t.probeHead - 1 - i + maxProbeEvents) % maxProbeEvents
		rawBuf[n] = t.probeRing[idx]
		n++
	}
	t.mu.RUnlock()

	raw := rawBuf[:n]
	if probeCount > 0 && sigCount > 0 {
		slices.SortStableFunc(raw, func(a, b ringEvent) int {
			if a.ts.After(b.ts) {
				return -1
			}
			if a.ts.Before(b.ts) {
				return 1
			}
			return 0
		})
	}
	if len(raw) > maxRecentEvents {
		raw = raw[:maxRecentEvents]
	}

	events := make([]Event, len(raw))
	for i, re := range raw {
		events[i] = Event{
			Timestamp: re.ts.Format(time.RFC3339),
			Kind:      re.kind,
			Target:    re.target,
			Actor:     re.actor,
			Detail:    re.detail,
		}
	}

	return Snapshot{
		Timestamp:        now.Format(time.RFC3339),
		BootID:           bootID,
		StartedAt:        t.startedAtStr,
		LatestFeedbackID: t.latestFeedbackID.Load(),
		Counters: Counters{
			DMRejected:           t.dmRejected.Load(),
			PermissionDenied:     t.permissionDenied.Load(),
			FeedbackCooldownHits: t.feedbackCooldownHits.Load(),
			DictInvalidRegex:     t.dictInvalidRegex.Load(),
			DictMutations:        t.dictMutations.Load(),
			GuildJoins:           t.guildJoins.Load(),
			GuildLeaves:          t.guildLeaves.Load(),
			TTSEnqueueErrors:     t.ttsEnqueueErrors.Load(),
			HTTPAuthFailures:     t.httpAuthFailures.Load(),
			HTTPStaticBearerUses: t.httpStaticBearerUses.Load(),
			HTTPNotFoundProbes:   t.httpNotFoundProbes.Load(),
		},
		RecentEvents: events,
	}
}

func (t *Tracker) allowThrottledPush(lastNs *atomic.Int64, now time.Time) bool {
	cooldown := t.httpPushCooldown.Load()
	if cooldown <= 0 {
		return true
	}
	// Use elapsed duration relative to t.startedAt so Go's monotonic clock governs throttling
	// in production (immune to NTP wall-clock jumps), while also handling non-monotonic clocks
	// jumping backward without locking out throttling.
	elapsed := int64(now.Sub(t.startedAt))
	if elapsed == throttleUnset {
		elapsed++
	}
	for {
		prev := lastNs.Load()
		if prev != throttleUnset && elapsed >= prev && elapsed-prev < cooldown {
			return false
		}
		if lastNs.CompareAndSwap(prev, elapsed) {
			return true
		}
	}
}

func (t *Tracker) pushSignal(kind, target, actor, detail string, detachTarget bool) {
	t.pushSignalAt(t.nowFn().UTC(), kind, target, actor, detail, detachTarget)
}

func (t *Tracker) pushSignalAt(now time.Time, kind, target, actor, detail string, detachTarget bool) {
	ev := ringEvent{
		ts:     now,
		kind:   kind,
		target: clampField(target, maxFieldRunes, detachTarget),
		actor:  clampField(actor, 64, false),
		detail: clampField(detail, maxFieldRunes, false),
	}
	t.mu.Lock()
	t.ring[t.head] = ev
	t.head = (t.head + 1) % maxRecentEvents
	if t.count < maxRecentEvents {
		t.count++
	}
	t.mu.Unlock()
}

func sanitizePath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if idx := strings.IndexByte(trimmed, '?'); idx >= 0 {
		return trimmed[:idx]
	}
	return trimmed
}

// clampField strips ASCII control characters and limits rune length.
// When the input is already clean and within bounds, it avoids builder allocation;
// detach=true clones untrusted substrings (e.g., HTTP request paths) so large backing
// buffers are never pinned in the ring buffer.
func clampField(raw string, maxRunes int, detach bool) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	clean := true
	runes := 0
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			if b < 0x20 || b == 0x7f {
				clean = false
				break
			}
			runes++
			if runes > maxRunes {
				clean = false
				break
			}
			i++
			continue
		}
		_, sz := utf8.DecodeRuneInString(s[i:])
		runes++
		if runes > maxRunes {
			clean = false
			break
		}
		i += sz
	}
	if clean {
		if detach {
			return strings.Clone(s)
		}
		return s
	}

	var b strings.Builder
	b.Grow(min(len(s), maxRunes))
	written := 0
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			continue
		}
		if written >= maxRunes {
			break
		}
		b.WriteRune(r)
		written++
	}
	return b.String()
}
