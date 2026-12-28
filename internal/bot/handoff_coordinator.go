package bot

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
)

const handoffFallbackCleanupDelay = 30 * time.Second

// handoffCoordinator owns the deploy-handoff state machine (RESUME pending, fallback
// recovery sessions, reattach completion tracking, cleanup timer, and atomic BootMode).
type handoffCoordinator struct {
	mu               sync.Mutex
	pending          bool
	fallback         bool
	savedAt          time.Time
	sessions         map[snowflake.ID]HandoffVoiceSession
	cleanTimer       *time.Timer
	gen              uint64
	reattachLeft     int
	reattachDegraded bool
	bootMode         atomic.Int32
}

func newHandoffCoordinator() *handoffCoordinator {
	return &handoffCoordinator{
		sessions: make(map[snowflake.ID]HandoffVoiceSession),
	}
}

func (c *handoffCoordinator) BootMode() string {
	if c == nil {
		return BootModeCold
	}
	switch c.bootMode.Load() {
	case bootModeHandoffPending:
		return BootModeHandoffPending
	case bootModeHandoffResumed:
		return BootModeHandoffResumed
	case bootModeHandoffFallback:
		return BootModeHandoffFallback
	default:
		return BootModeCold
	}
}

func (c *handoffCoordinator) setBootMode(mode int32) {
	c.bootMode.Store(mode)
}

func (c *handoffCoordinator) Reset() {
	c.mu.Lock()
	c.gen++
	c.reattachLeft = 0
	c.reattachDegraded = false
	if c.cleanTimer != nil {
		c.cleanTimer.Stop()
		c.cleanTimer = nil
	}
	clear(c.sessions)
	c.pending = false
	c.fallback = false
	c.mu.Unlock()
}

func (c *handoffCoordinator) BeginPending(savedAt time.Time, sessions []HandoffVoiceSession) {
	c.mu.Lock()
	if c.cleanTimer != nil {
		c.cleanTimer.Stop()
		c.cleanTimer = nil
	}
	c.gen++
	c.reattachLeft = 0
	c.reattachDegraded = false
	c.pending = true
	c.fallback = false
	c.savedAt = savedAt
	c.setBootMode(bootModeHandoffPending)
	clear(c.sessions)
	for _, hs := range sessions {
		c.sessions[hs.GuildID] = hs
	}
	c.mu.Unlock()
}

func (c *handoffCoordinator) ClaimResumed(shuttingDown bool) (wasPending bool, aborted bool, gen uint64, guildIDs []snowflake.ID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.pending {
		return false, false, 0, nil
	}
	c.pending = false
	c.fallback = false
	if c.cleanTimer != nil {
		c.cleanTimer.Stop()
		c.cleanTimer = nil
	}
	guildIDs = make([]snowflake.ID, 0, len(c.sessions))
	for gid := range c.sessions {
		guildIDs = append(guildIDs, gid)
	}
	clear(c.sessions)

	if shuttingDown {
		return true, true, 0, nil
	}
	c.gen++
	gen = c.gen
	if len(guildIDs) == 0 {
		c.reattachLeft = 0
		c.reattachDegraded = false
		c.setBootMode(bootModeHandoffResumed)
	} else {
		c.reattachLeft = len(guildIDs)
		c.reattachDegraded = false
	}
	return true, false, gen, guildIDs
}

func (c *handoffCoordinator) FinishReattach(gen uint64, seamless bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen != gen || c.reattachLeft <= 0 {
		return
	}
	if !seamless {
		c.reattachDegraded = true
	}
	c.reattachLeft--
	if c.reattachLeft == 0 {
		if c.reattachDegraded {
			c.setBootMode(bootModeHandoffFallback)
		} else {
			c.setBootMode(bootModeHandoffResumed)
		}
	}
}

func (c *handoffCoordinator) TriggerFallback(onCleanup func()) (wasPending bool, pendingCount int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.pending {
		return false, 0
	}
	c.gen++
	c.reattachLeft = 0
	c.reattachDegraded = false
	c.pending = false
	c.fallback = true
	c.setBootMode(bootModeHandoffFallback)
	pendingCount = len(c.sessions)
	if c.cleanTimer != nil {
		c.cleanTimer.Stop()
	}
	if pendingCount > 0 {
		c.cleanTimer = time.AfterFunc(handoffFallbackCleanupDelay, onCleanup)
	}
	return true, pendingCount
}

func (c *handoffCoordinator) DrainUnresolvedFallback(shuttingDown func() bool) []snowflake.ID {
	c.mu.Lock()
	defer c.mu.Unlock()
	if shuttingDown() {
		c.cleanTimer = nil
		return nil
	}
	stale := make([]snowflake.ID, 0, len(c.sessions))
	for gid := range c.sessions {
		stale = append(stale, gid)
	}
	clear(c.sessions)
	c.fallback = false
	c.cleanTimer = nil
	return stale
}

func (c *handoffCoordinator) PopFallback(guildID snowflake.ID) (HandoffVoiceSession, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.fallback {
		return HandoffVoiceSession{}, false
	}
	hs, ok := c.sessions[guildID]
	if !ok {
		return HandoffVoiceSession{}, false
	}
	delete(c.sessions, guildID)
	if len(c.sessions) == 0 {
		c.fallback = false
		if c.cleanTimer != nil {
			c.cleanTimer.Stop()
			c.cleanTimer = nil
		}
	}
	return hs, true
}

func (c *handoffCoordinator) SavedAt() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.savedAt
}

func (c *handoffCoordinator) seedPending(sessions ...HandoffVoiceSession) {
	c.mu.Lock()
	c.pending = true
	for _, hs := range sessions {
		c.sessions[hs.GuildID] = hs
	}
	c.mu.Unlock()
}

func (c *handoffCoordinator) setSavedAt(t time.Time) {
	c.mu.Lock()
	c.savedAt = t
	c.mu.Unlock()
}

func (b *Bot) onResumed(e *events.Resumed) {
	if !b.shuttingDown.Load() && b.presence.pending.Load() {
		var client *bot.Client
		if e != nil {
			client = e.Client()
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), presenceSendTimeout)
			defer cancel()
			b.syncPendingPresence(ctx, client, false)
		}()
	}

	wasPending, aborted, gen, guildIDs := b.handoff.ClaimResumed(b.shuttingDown.Load())
	if !wasPending {
		b.logger.Info("tts gateway resumed")
		return
	}
	if aborted {
		return
	}

	b.logger.Info("tts gateway resumed from deploy handoff", slog.Int("restored_sessions", len(guildIDs)))
	for _, gid := range guildIDs {
		guildID := gid
		go func() {
			rCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			seamless, err := b.pipeline.ReattachHandoffVoice(rCtx, guildID)
			if err != nil {
				b.logger.Warn("handoff voice reattach failed",
					slog.String("guild_id", guildID.String()),
					slog.Any("err", err),
				)
			}
			b.finishHandoffReattach(gen, seamless && err == nil)
		}()
	}
}

func (b *Bot) finishHandoffReattach(gen uint64, seamless bool) {
	b.handoff.FinishReattach(gen, seamless)
}

func (b *Bot) handleHandoffReadyFallback() {
	wasPending, pendingCount := b.handoff.TriggerFallback(b.cleanupUnresolvedHandoffFallbacks)
	if !wasPending {
		return
	}
	b.logger.Warn("gateway RESUME fell back to fresh IDENTIFY (INVALID_SESSION); using fallback VC reconnect + REST message recovery",
		slog.Int("pending_sessions", pendingCount),
	)
}

func (b *Bot) cleanupUnresolvedHandoffFallbacks() {
	if b.shuttingDown.Load() {
		return
	}
	stale := b.handoff.DrainUnresolvedFallback(b.shuttingDown.Load)
	for _, gid := range stale {
		b.logger.Info("cleaning up unresolved fallback handoff session (guild unavailable)",
			slog.String("guild_id", gid.String()),
		)
		b.pipeline.DiscardHandoffSession(gid)
	}
}

func (b *Bot) popHandoffFallbackSession(guildID snowflake.ID) (HandoffVoiceSession, bool) {
	return b.handoff.PopFallback(guildID)
}
