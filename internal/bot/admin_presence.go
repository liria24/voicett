package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/gateway"
	"github.com/liria24/voicett/internal/store"
)

const (
	presenceRateLimitMax    = 5
	presenceRateLimitWindow = 20 * time.Second
	presenceSendTimeout     = 5 * time.Second
)

// presenceController owns desired bot presence state, rate-limit window, reconnect sync flags,
// and serialized Discord Gateway presence updates.
type presenceController struct {
	sendMu     sync.Mutex
	mu         sync.Mutex
	loaded     bool
	initialSet bool
	initial    store.BotPresence
	current    store.BotPresence
	gen        uint64
	updates    []time.Time
	pending    atomic.Bool
	applyFn    func(context.Context, store.BotPresence) (bool, error)
}

func newPresenceController() *presenceController {
	return &presenceController{}
}

func (c *presenceController) hasRateBudgetLocked(now time.Time) bool {
	cutoff := now.Add(-presenceRateLimitWindow)
	kept := c.updates[:0]
	for _, ts := range c.updates {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	c.updates = kept
	return len(c.updates) < presenceRateLimitMax
}

func (c *presenceController) setPendingIfGen(gen uint64, pending bool) {
	c.mu.Lock()
	if c.gen == gen {
		c.pending.Store(pending)
	}
	c.mu.Unlock()
}

var (
	// ErrPresenceBadRequest indicates invalid bot presence parameters.
	ErrPresenceBadRequest = errors.New("invalid bot presence request")
	// ErrPresenceRateLimited indicates the Discord gateway presence update ceiling was reached.
	ErrPresenceRateLimited = errors.New("too many presence updates; please wait a few seconds before trying again")
)

// BotPresencePayload is the wire representation of a Discord bot presence configuration.
type BotPresencePayload struct {
	Status       string `json:"status"`
	ActivityType string `json:"activity_type"`
	ActivityText string `json:"activity_text"`
}

// AdminPresenceResponse is served by OIDC-protected /v1/admin/presence endpoints.
type AdminPresenceResponse struct {
	Timestamp        string             `json:"timestamp"`
	Presence         BotPresencePayload `json:"presence"`
	DefaultPresence  BotPresencePayload `json:"default_presence"`
	IsDefault        bool               `json:"is_default"`
	DiscordConnected bool               `json:"discord_connected"`
	AppliedLive      bool               `json:"applied_live"`
	PendingSync      bool               `json:"pending_sync"`
	LiveWarning      string             `json:"live_warning,omitempty"`
	UpdatedAt        string             `json:"updated_at,omitempty"`
}

// AdminPresenceUpdateRequest is the decoded JSON payload for PUT /v1/admin/presence.
type AdminPresenceUpdateRequest struct {
	Status       string  `json:"status"`
	ActivityType *string `json:"activity_type,omitempty"`
	ActivityText *string `json:"activity_text,omitempty"`
}

type presenceAPIError struct {
	sentinel error
	message  string
}

func (e presenceAPIError) Error() string { return e.message }
func (e presenceAPIError) Unwrap() error { return e.sentinel }

func toBotPresencePayload(p store.BotPresence) BotPresencePayload {
	return BotPresencePayload{
		Status:       p.Status,
		ActivityType: p.ActivityType,
		ActivityText: p.ActivityText,
	}
}

func presenceContentEqual(a, b store.BotPresence) bool {
	return a.Status == b.Status &&
		a.ActivityType == b.ActivityType &&
		a.ActivityText == b.ActivityText
}

func toDiscordOnlineStatus(status string) discord.OnlineStatus {
	switch status {
	case store.PresenceStatusIdle:
		return discord.OnlineStatusIdle
	case store.PresenceStatusDND:
		return discord.OnlineStatusDND
	case store.PresenceStatusInvisible:
		return discord.OnlineStatusInvisible
	default:
		return discord.OnlineStatusOnline
	}
}

func clearGatewayActivitiesOpt() gateway.PresenceOpt {
	return func(presence *gateway.MessageDataPresenceUpdate) {
		presence.Activities = []discord.Activity{}
	}
}

func buildGatewayPresenceOpts(p store.BotPresence) []gateway.PresenceOpt {
	opts := []gateway.PresenceOpt{
		gateway.WithOnlineStatus(toDiscordOnlineStatus(p.Status)),
	}
	if p.ActivityType == store.PresenceActivityNone || p.ActivityText == "" {
		return append(opts, clearGatewayActivitiesOpt())
	}
	switch p.ActivityType {
	case store.PresenceActivityPlaying:
		return append(opts, gateway.WithPlayingActivity(p.ActivityText))
	case store.PresenceActivityListening:
		return append(opts, gateway.WithListeningActivity(p.ActivityText))
	case store.PresenceActivityWatching:
		return append(opts, gateway.WithWatchingActivity(p.ActivityText))
	case store.PresenceActivityCompeting:
		return append(opts, gateway.WithCompetingActivity(p.ActivityText))
	default:
		return append(opts, gateway.WithCustomActivity(p.ActivityText))
	}
}

// buildGatewayPresenceUpdate constructs a standalone MessageDataPresenceUpdate value so live
// updates never mutate disgo's shared g.config.Presence pointer (which g.identify() reads
// without a lock during reconnects).
func buildGatewayPresenceUpdate(p store.BotPresence) gateway.MessageDataPresenceUpdate {
	var payload gateway.MessageDataPresenceUpdate
	for _, opt := range buildGatewayPresenceOpts(p) {
		opt(&payload)
	}
	return payload
}

func (b *Bot) loadInitialPresence(ctx context.Context) store.BotPresence {
	p := store.DefaultBotPresence()
	if b.store != nil {
		lCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		loaded, err := b.store.GetBotPresence(lCtx)
		cancel()
		if err != nil {
			b.logger.Warn("failed to load saved bot presence on startup; using default", slog.Any("err", err))
		} else {
			p = loaded
		}
	}

	pc := b.presence
	pc.mu.Lock()
	pc.initial = p
	pc.initialSet = true
	if !pc.loaded {
		pc.current = p
		pc.loaded = true
	}
	pc.mu.Unlock()
	return p
}

func (b *Bot) currentPresence(ctx context.Context) (store.BotPresence, error) {
	pc := b.presence
	pc.mu.Lock()
	if pc.loaded {
		p := pc.current
		pc.mu.Unlock()
		return p, nil
	}
	pc.mu.Unlock()

	loaded := store.DefaultBotPresence()
	if b.store != nil {
		var err error
		loaded, err = b.store.GetBotPresence(ctx)
		if err != nil {
			return store.BotPresence{}, err
		}
	}
	pc.mu.Lock()
	if !pc.loaded {
		pc.current = loaded
		pc.loaded = true
	}
	p := pc.current
	pc.mu.Unlock()
	return p, nil
}

func (b *Bot) currentPresencePayload(ctx context.Context) *BotPresencePayload {
	p, err := b.currentPresence(ctx)
	if err != nil {
		p = store.DefaultBotPresence()
	}
	payload := toBotPresencePayload(p)
	return &payload
}

func (b *Bot) isDiscordConnected() bool {
	return b.clientReady.Load() && b.healthy.Load()
}

func (b *Bot) applyPresenceLive(ctx context.Context, p store.BotPresence) (bool, error) {
	if b.presence.applyFn != nil {
		return b.presence.applyFn(ctx, p)
	}
	b.mu.Lock()
	client := b.client
	connected := client != nil && b.clientReady.Load() && b.healthy.Load() && !b.shuttingDown.Load()
	b.mu.Unlock()
	if !connected {
		return false, nil
	}
	return b.sendPresenceToClient(ctx, client, p)
}

func (b *Bot) sendPresenceToClient(ctx context.Context, client *bot.Client, p store.BotPresence) (bool, error) {
	if client == nil || !client.HasGateway() {
		return false, nil
	}
	if client.Gateway.Status() != gateway.StatusReady {
		return false, nil
	}
	sendCtx, cancel := context.WithTimeout(ctx, presenceSendTimeout)
	defer cancel()
	if err := client.Gateway.Send(sendCtx, gateway.OpcodePresenceUpdate, buildGatewayPresenceUpdate(p)); err != nil {
		return false, err
	}
	return true, nil
}

func (b *Bot) shouldSyncPresenceOnReady() bool {
	if b.shuttingDown.Load() {
		return false
	}
	pc := b.presence
	if pc.pending.Load() {
		return true
	}
	pc.mu.Lock()
	diverged := pc.initialSet && pc.loaded && !presenceContentEqual(pc.current, pc.initial)
	pc.mu.Unlock()
	return diverged
}

// syncPendingPresence pushes the latest desired presence after a Gateway READY or RESUMED event.
// When forceIfDiverged is true (on READY), it also re-applies any post-boot presence changes
// that were superseded by disgo sending the immutable initialPresence during re-IDENTIFY.
func (b *Bot) syncPendingPresence(ctx context.Context, client *bot.Client, forceIfDiverged bool) {
	if b.shuttingDown.Load() {
		return
	}
	pc := b.presence
	pc.sendMu.Lock()
	defer pc.sendMu.Unlock()
	if b.shuttingDown.Load() {
		return
	}

	pc.mu.Lock()
	pending := pc.pending.Load()
	diverged := forceIfDiverged && pc.initialSet && pc.loaded && !presenceContentEqual(pc.current, pc.initial)
	loaded := pc.loaded
	p := pc.current
	gen := pc.gen
	pc.mu.Unlock()

	if !pending && !diverged {
		return
	}
	if !loaded {
		var err error
		p, err = b.currentPresence(ctx)
		if err != nil {
			b.logger.Warn("failed to load pending bot presence on reconnect", slog.Any("err", err))
			return
		}
		pc.mu.Lock()
		gen = pc.gen
		p = pc.current
		pc.mu.Unlock()
	}

	var (
		applied  bool
		applyErr error
	)
	if pc.applyFn != nil {
		applied, applyErr = pc.applyFn(ctx, p)
	} else {
		if client == nil {
			client = b.discordClient()
		}
		applied, applyErr = b.sendPresenceToClient(ctx, client, p)
	}
	if applyErr != nil {
		b.logger.Warn("failed to sync pending bot presence on reconnect", slog.Any("err", applyErr))
		return
	}
	if applied {
		pc.setPendingIfGen(gen, false)
	}
}

func (b *Bot) buildPresenceResponse(now time.Time, p store.BotPresence, appliedLive bool, liveWarning string) AdminPresenceResponse {
	updatedAt := ""
	if !p.UpdatedAt.IsZero() {
		updatedAt = p.UpdatedAt.UTC().Format(time.RFC3339)
	}
	return AdminPresenceResponse{
		Timestamp:        now.Format(time.RFC3339),
		Presence:         toBotPresencePayload(p),
		DefaultPresence:  toBotPresencePayload(store.DefaultBotPresence()),
		IsDefault:        p.IsDefault(),
		DiscordConnected: b.isDiscordConnected(),
		AppliedLive:      appliedLive,
		PendingSync:      b.presence.pending.Load(),
		LiveWarning:      liveWarning,
		UpdatedAt:        updatedAt,
	}
}

// AdminGetPresence returns the current persisted bot presence configuration and live sync status.
func (b *Bot) AdminGetPresence(ctx context.Context) (AdminPresenceResponse, error) {
	now := b.nowFn().UTC()
	p, err := b.currentPresence(ctx)
	if err != nil {
		return AdminPresenceResponse{}, err
	}
	connected := b.isDiscordConnected()
	pending := b.presence.pending.Load()
	return b.buildPresenceResponse(now, p, connected && !pending, ""), nil
}

func (b *Bot) applyPresenceMutation(ctx context.Context, now time.Time, persist func() (store.BotPresence, error)) (AdminPresenceResponse, error) {
	pc := b.presence
	pc.sendMu.Lock()
	defer pc.sendMu.Unlock()

	pc.mu.Lock()
	allowed := pc.hasRateBudgetLocked(now)
	pc.mu.Unlock()
	if !allowed {
		return AdminPresenceResponse{}, ErrPresenceRateLimited
	}

	saved, err := persist()
	if err != nil {
		return AdminPresenceResponse{}, err
	}

	pc.mu.Lock()
	pc.updates = append(pc.updates, now)
	pc.current = saved
	pc.loaded = true
	pc.gen++
	gen := pc.gen
	pc.mu.Unlock()

	applied, liveWarning := b.pushPresenceAndTrack(ctx, saved, gen)
	return b.buildPresenceResponse(now, saved, applied, liveWarning), nil
}

// AdminUpdatePresence persists a new bot presence configuration and pushes it live to Discord.
func (b *Bot) AdminUpdatePresence(ctx context.Context, req AdminPresenceUpdateRequest) (AdminPresenceResponse, error) {
	now := b.nowFn().UTC()
	actType := ""
	if req.ActivityType != nil {
		actType = *req.ActivityType
	}
	actText := ""
	if req.ActivityText != nil {
		actText = *req.ActivityText
	}
	input := store.BotPresenceInput{
		Status:       req.Status,
		ActivityType: actType,
		ActivityText: actText,
	}
	norm, err := store.NormalizeBotPresenceInput(input)
	if err != nil {
		msg := strings.TrimPrefix(err.Error(), store.ErrPresenceInvalidInput.Error()+": ")
		return AdminPresenceResponse{}, presenceAPIError{sentinel: ErrPresenceBadRequest, message: msg}
	}

	return b.applyPresenceMutation(ctx, now, func() (store.BotPresence, error) {
		saved := norm
		saved.UpdatedAt = time.Unix(now.Unix(), 0).UTC()
		if b.store == nil {
			return saved, nil
		}
		persisted, saveErr := b.store.UpsertBotPresence(ctx, input, now)
		if saveErr != nil {
			if errors.Is(saveErr, store.ErrPresenceInvalidInput) {
				msg := strings.TrimPrefix(saveErr.Error(), store.ErrPresenceInvalidInput.Error()+": ")
				return store.BotPresence{}, presenceAPIError{sentinel: ErrPresenceBadRequest, message: msg}
			}
			return store.BotPresence{}, fmt.Errorf("persist bot presence: %w", saveErr)
		}
		return persisted, nil
	})
}

// AdminResetPresence deletes any custom presence override and restores the default status live.
func (b *Bot) AdminResetPresence(ctx context.Context) (AdminPresenceResponse, error) {
	now := b.nowFn().UTC()
	return b.applyPresenceMutation(ctx, now, func() (store.BotPresence, error) {
		if b.store != nil {
			if err := b.store.ResetBotPresence(ctx); err != nil {
				return store.BotPresence{}, fmt.Errorf("reset bot presence: %w", err)
			}
		}
		return store.DefaultBotPresence(), nil
	})
}

func (b *Bot) pushPresenceAndTrack(ctx context.Context, p store.BotPresence, gen uint64) (bool, string) {
	applied, applyErr := b.applyPresenceLive(ctx, p)
	if applyErr != nil {
		b.presence.setPendingIfGen(gen, true)
		b.logger.Warn("failed to apply bot presence to Discord gateway",
			slog.String("status", p.Status),
			slog.String("activity_type", p.ActivityType),
			slog.Any("err", applyErr),
		)
		return false, "Saved, but Discord gateway presence update did not complete. It will retry automatically on reconnect."
	}
	if !applied {
		b.presence.setPendingIfGen(gen, true)
		return false, "Saved, but Discord is not currently connected. The status will apply automatically once connected."
	}
	b.presence.setPendingIfGen(gen, false)
	return true, ""
}
