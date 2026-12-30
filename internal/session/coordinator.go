package session

import (
	"context"
	"strings"
	"sync"

	"github.com/liria24/voicett/internal/speech"
)

// StreamDemand describes the live synthesis and VVM residency demand of one livestream session.
type StreamDemand struct {
	WorkspaceID string
	// Audible is true only when at least one OBS/audio sink client is connected and listening.
	// Non-audible sessions keep 0 compute demand to uphold Sleep-Safe guarantees.
	Audible bool
	// VVMKey identifies the fixed primary voice/VVM (e.g. "voicevox:style:3") so multiple
	// livestreams sharing the same fixed speaker only count as 1 unique VVM residency slot.
	VVMKey string
}

// CoordinatorHooks connects the unified SessionCoordinator to all 5 Sleep-Safe lifecycle systems (M1):
//   - IdleManagedProviders (ScheduleIdleStop / CancelIdleStop)
//   - IdleMaintenance (OnWake / OnAllIdle)
//   - ResidencyController (OnResidencyDemandChanged, which also governs EngineArbiter & vvPool)
//   - GCTuner (OnActiveCountChanged)
//   - Telemetry (OnTelemetryActiveChanged)
type CoordinatorHooks struct {
	IdleProviders            []speech.IdleManagedProvider
	OnWake                   func()
	OnAllIdle                func(ctx context.Context)
	OnResidencyDemandChanged func(demand int)
	OnActiveCountChanged     func(totalActive int)
	OnTelemetryActiveChanged func(totalActive int)
}

// CoordinatorSnapshot reports a consistent read-only view of combined Discord + livestream demand.
type CoordinatorSnapshot struct {
	DiscordVCs           int
	AudibleStreams       int
	UniqueStreamVVMs     int
	TotalActiveSessions  int
	ResidencyDemand      int
	RegisteredStreamKeys int
}

// Coordinator unifies Discord VC sessions and audible livestream sessions into a single Sleep-Safe
// lifecycle source of truth so Discord VC leaves never prematurely stop workers needed by active
// livestreams, and disconnecting the last audible stream cleanly restores zero-idle sleep (M1).
//
// Lock order hierarchy (never acquire an earlier lock while holding a later lock):
//  1. c.cbMu (serializes external lifecycle notifications)
//  2. c.mu   (leaf lock guarding demand state and transition sequence)
type Coordinator struct {
	hooks CoordinatorHooks

	cbMu sync.Mutex

	mu          sync.Mutex
	seq         uint64
	discordVCs  int
	streams     map[SessionKey]StreamDemand
	prevTotal   int
	prevDemand  int
	initialized bool
}

// NewCoordinator constructs a unified SessionCoordinator initialized at 0 active sessions.
func NewCoordinator(hooks CoordinatorHooks) *Coordinator {
	return &Coordinator{
		hooks:   hooks,
		streams: make(map[SessionKey]StreamDemand),
	}
}

// SetDiscordVCActive updates the count of active Discord VC sessions and reconciles all lifecycle hooks.
func (c *Coordinator) SetDiscordVCActive(activeVCs int) {
	if c == nil {
		return
	}
	if activeVCs < 0 {
		activeVCs = 0
	}
	c.mu.Lock()
	c.discordVCs = activeVCs
	snap, seq := c.snapshotLocked()
	c.mu.Unlock()

	c.reconcile(context.Background(), snap, seq)
}

// SetStreamSession registers or updates a livestream session's audible/VVM demand.
func (c *Coordinator) SetStreamSession(key SessionKey, demand StreamDemand) {
	if c == nil || key == "" {
		return
	}
	demand.VVMKey = strings.TrimSpace(demand.VVMKey)
	c.mu.Lock()
	c.streams[key] = demand
	snap, seq := c.snapshotLocked()
	c.mu.Unlock()

	c.reconcile(context.Background(), snap, seq)
}

// RemoveStreamSession removes a livestream session and reconciles lifecycle hooks.
func (c *Coordinator) RemoveStreamSession(key SessionKey) {
	if c == nil || key == "" {
		return
	}
	c.mu.Lock()
	if _, ok := c.streams[key]; !ok {
		c.mu.Unlock()
		return
	}
	delete(c.streams, key)
	snap, seq := c.snapshotLocked()
	c.mu.Unlock()

	c.reconcile(context.Background(), snap, seq)
}

// RemoveStreamSessionIfInactive removes a livestream session only if it is currently marked
// non-audible, preventing idle session reapers from racing a concurrent OBS reconnect.
func (c *Coordinator) RemoveStreamSessionIfInactive(key SessionKey) {
	if c == nil || key == "" {
		return
	}
	c.mu.Lock()
	d, ok := c.streams[key]
	if !ok || d.Audible {
		c.mu.Unlock()
		return
	}
	delete(c.streams, key)
	snap, seq := c.snapshotLocked()
	c.mu.Unlock()

	c.reconcile(context.Background(), snap, seq)
}

// TotalActiveSessions returns discordVCs + audibleStreamSessions.
func (c *Coordinator) TotalActiveSessions() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	snap := c.computeSnapshotLocked()
	return snap.TotalActiveSessions
}

// Snapshot returns a consistent point-in-time demand summary.
func (c *Coordinator) Snapshot() CoordinatorSnapshot {
	if c == nil {
		return CoordinatorSnapshot{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.computeSnapshotLocked()
}

func (c *Coordinator) computeSnapshotLocked() CoordinatorSnapshot {
	audible := 0
	var seenVVMs map[string]struct{}
	for _, d := range c.streams {
		if !d.Audible {
			continue
		}
		audible++
		if d.VVMKey != "" {
			if seenVVMs == nil {
				seenVVMs = make(map[string]struct{}, 4)
			}
			seenVVMs[d.VVMKey] = struct{}{}
		}
	}
	uniqueVVMs := len(seenVVMs)
	streamDemand := 0
	if audible > 0 {
		streamDemand = max(1, uniqueVVMs)
	}
	return CoordinatorSnapshot{
		DiscordVCs:           c.discordVCs,
		AudibleStreams:       audible,
		UniqueStreamVVMs:     uniqueVVMs,
		TotalActiveSessions:  c.discordVCs + audible,
		ResidencyDemand:      c.discordVCs + streamDemand,
		RegisteredStreamKeys: len(c.streams),
	}
}

func (c *Coordinator) snapshotLocked() (CoordinatorSnapshot, uint64) {
	c.seq++
	return c.computeSnapshotLocked(), c.seq
}

func (c *Coordinator) reconcile(ctx context.Context, snap CoordinatorSnapshot, seq uint64) {
	c.cbMu.Lock()
	defer c.cbMu.Unlock()

	c.mu.Lock()
	if c.seq != seq {
		// A newer update superseded this notification; apply the latest state once instead.
		snap = c.computeSnapshotLocked()
		seq = c.seq
	}
	prevTotal := c.prevTotal
	prevDemand := c.prevDemand
	wasInit := c.initialized
	c.prevTotal = snap.TotalActiveSessions
	c.prevDemand = snap.ResidencyDemand
	c.initialized = true
	c.mu.Unlock()

	if wasInit && snap.TotalActiveSessions == prevTotal && snap.ResidencyDemand == prevDemand {
		return
	}

	if snap.TotalActiveSessions > 0 {
		// Any active Discord VC or audible stream immediately cancels idle stop and idle maintenance.
		if c.hooks.OnWake != nil {
			c.hooks.OnWake()
		}
		for _, p := range c.hooks.IdleProviders {
			if p != nil {
				p.CancelIdleStop()
			}
		}
	}

	if c.hooks.OnActiveCountChanged != nil && (!wasInit || snap.TotalActiveSessions != prevTotal) {
		c.hooks.OnActiveCountChanged(snap.TotalActiveSessions)
	}
	if c.hooks.OnResidencyDemandChanged != nil && (!wasInit || snap.ResidencyDemand != prevDemand) {
		c.hooks.OnResidencyDemandChanged(snap.ResidencyDemand)
	}
	if c.hooks.OnTelemetryActiveChanged != nil && (!wasInit || snap.TotalActiveSessions != prevTotal) {
		c.hooks.OnTelemetryActiveChanged(snap.TotalActiveSessions)
	}

	// Only schedule worker idle stops & idle maintenance when combined active demand hits 0.
	if snap.TotalActiveSessions == 0 && prevTotal > 0 {
		if ctx == nil {
			ctx = context.Background()
		}
		for _, p := range c.hooks.IdleProviders {
			if p != nil {
				p.ScheduleIdleStop(ctx)
			}
		}
		if c.hooks.OnAllIdle != nil {
			c.hooks.OnAllIdle(ctx)
		}
	}
}
