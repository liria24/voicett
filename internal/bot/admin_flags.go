package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"time"

	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/store"
)

var (
	// ErrFeatureFlagBadRequest indicates invalid feature flag configuration parameters.
	ErrFeatureFlagBadRequest = errors.New("invalid feature flag request")
	// ErrFeatureFlagNotFound indicates an unknown feature flag key.
	ErrFeatureFlagNotFound = errors.New("feature flag not found")
)

type featureFlagAPIError struct {
	sentinel error
	message  string
}

func (e featureFlagAPIError) Error() string { return e.message }
func (e featureFlagAPIError) Unwrap() error { return e.sentinel }

// FeatureFlagConfigPayload is the wire representation of a single feature flag's mutable settings.
type FeatureFlagConfigPayload struct {
	Enabled        bool            `json:"enabled"`
	RolloutPercent int             `json:"rollout_percent"`
	RolloutScope   string          `json:"rollout_scope"`
	GuildOverrides map[string]bool `json:"guild_overrides"`
	UserOverrides  map[string]bool `json:"user_overrides"`
}

// FeatureFlagItemPayload combines flag registry metadata, live config, defaults, and runtime gates.
type FeatureFlagItemPayload struct {
	Key               string                   `json:"key"`
	Title             string                   `json:"title"`
	Description       string                   `json:"description"`
	Config            FeatureFlagConfigPayload `json:"config"`
	DefaultConfig     FeatureFlagConfigPayload `json:"default_config"`
	IsDefault         bool                     `json:"is_default"`
	RuntimeGateActive bool                     `json:"runtime_gate_active"`
	RuntimeGateNote   string                   `json:"runtime_gate_note,omitempty"`
	UpdatedAt         string                   `json:"updated_at,omitempty"`
}

// AdminFeatureFlagsResponse is served by OIDC-protected /v1/admin/flags endpoints.
type AdminFeatureFlagsResponse struct {
	Timestamp string                   `json:"timestamp"`
	Flags     []FeatureFlagItemPayload `json:"flags"`
}

// AdminFeatureFlagUpdateRequest is the decoded JSON payload for PUT /v1/admin/flags/{key}.
type AdminFeatureFlagUpdateRequest struct {
	Enabled        bool            `json:"enabled"`
	RolloutPercent int             `json:"rollout_percent"`
	RolloutScope   string          `json:"rollout_scope"`
	GuildOverrides map[string]bool `json:"guild_overrides"`
	UserOverrides  map[string]bool `json:"user_overrides"`
}

type featureFlagSnapshot struct {
	flags           map[string]store.FeatureFlag
	loadedFromStore bool
}

func newDefaultFeatureFlagSnapshot() *featureFlagSnapshot {
	defs := store.KnownFeatureFlagDefinitions()
	m := make(map[string]store.FeatureFlag, len(defs))
	for _, def := range defs {
		m[def.Key] = def.Default.Clone()
	}
	return &featureFlagSnapshot{
		flags:           m,
		loadedFromStore: false,
	}
}

func cloneFlagMap(src map[string]store.FeatureFlag) map[string]store.FeatureFlag {
	dst := make(map[string]store.FeatureFlag, len(src))
	for k, v := range src {
		dst[k] = v.Clone()
	}
	return dst
}

func toFeatureFlagConfigPayload(f store.FeatureFlag) FeatureFlagConfigPayload {
	guilds := make(map[string]bool, len(f.GuildOverrides))
	maps.Copy(guilds, f.GuildOverrides)
	users := make(map[string]bool, len(f.UserOverrides))
	maps.Copy(users, f.UserOverrides)
	return FeatureFlagConfigPayload{
		Enabled:        f.Enabled,
		RolloutPercent: f.RolloutPercent,
		RolloutScope:   f.RolloutScope,
		GuildOverrides: guilds,
		UserOverrides:  users,
	}
}

func (b *Bot) loadFeatureFlags(ctx context.Context) {
	if b.store == nil {
		return
	}
	b.flagsMu.Lock()
	defer b.flagsMu.Unlock()

	lCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	loaded, err := b.store.ListFeatureFlags(lCtx)
	cancel()
	if err != nil {
		b.logger.Warn("failed to load feature flags on startup; keeping defaults", slog.Any("err", err))
		return
	}
	m := make(map[string]store.FeatureFlag, len(loaded))
	for _, f := range loaded {
		m[f.Key] = f.Clone()
	}
	b.flagsSnap.Store(&featureFlagSnapshot{
		flags:           m,
		loadedFromStore: true,
	})
}

func (b *Bot) ensureFeatureFlagsLoaded(ctx context.Context) *featureFlagSnapshot {
	snap := b.flagsSnap.Load()
	if snap != nil && (snap.loadedFromStore || b.store == nil) {
		return snap
	}
	b.loadFeatureFlags(ctx)
	if refreshed := b.flagsSnap.Load(); refreshed != nil {
		return refreshed
	}
	return newDefaultFeatureFlagSnapshot()
}

// canFeatureFlagEverMatch performs an O(1) lock-free check used on hot paths (such as TYPING_START)
// to immediately bail out when a flag is disabled or at 0% with no allow overrides.
func (b *Bot) canFeatureFlagEverMatch(key string) bool {
	if b == nil {
		return false
	}
	snap := b.flagsSnap.Load()
	if snap == nil {
		return false
	}
	flag, ok := snap.flags[key]
	if !ok {
		return false
	}
	return flag.CanEverMatch()
}

// isFeatureFlagEnabled evaluates a registered feature flag lock-free against the live atomic snapshot.
func (b *Bot) isFeatureFlagEnabled(key string, guildID, userID snowflake.ID) bool {
	if b == nil {
		return false
	}
	snap := b.flagsSnap.Load()
	if snap == nil {
		return false
	}
	flag, ok := snap.flags[key]
	if !ok {
		return false
	}
	gid := ""
	if guildID != 0 {
		gid = guildID.String()
	}
	uid := ""
	if userID != 0 {
		uid = userID.String()
	}
	enabled, _ := flag.Evaluate(gid, uid)
	return enabled
}

func (b *Bot) runtimeGateForFlag(key string) (bool, string) {
	if key == store.FlagPrewarmTyping && b.cfg.DisableTypingPrewarm {
		return false, "PREWARM_ON_TYPING=false disables the Discord typing gateway intent. Set PREWARM_ON_TYPING=true and restart to activate typing prewarm."
	}
	return true, ""
}

func (b *Bot) buildFeatureFlagsResponse(now time.Time, snap *featureFlagSnapshot) AdminFeatureFlagsResponse {
	defs := store.KnownFeatureFlagDefinitions()
	items := make([]FeatureFlagItemPayload, 0, len(defs))
	for _, def := range defs {
		cur := def.Default.Clone()
		if snap != nil {
			if existing, ok := snap.flags[def.Key]; ok {
				cur = existing.Clone()
			}
		}
		gateActive, gateNote := b.runtimeGateForFlag(def.Key)
		updatedAt := ""
		if !cur.UpdatedAt.IsZero() {
			updatedAt = cur.UpdatedAt.UTC().Format(time.RFC3339)
		}
		items = append(items, FeatureFlagItemPayload{
			Key:               def.Key,
			Title:             def.Title,
			Description:       def.Description,
			Config:            toFeatureFlagConfigPayload(cur),
			DefaultConfig:     toFeatureFlagConfigPayload(def.Default),
			IsDefault:         cur.IsDefault(),
			RuntimeGateActive: gateActive,
			RuntimeGateNote:   gateNote,
			UpdatedAt:         updatedAt,
		})
	}
	return AdminFeatureFlagsResponse{
		Timestamp: now.UTC().Format(time.RFC3339),
		Flags:     items,
	}
}

// AdminListFeatureFlags returns all registered feature flags with live configs, defaults, and runtime gate states.
func (b *Bot) AdminListFeatureFlags(ctx context.Context) (AdminFeatureFlagsResponse, error) {
	now := b.nowFn().UTC()
	snap := b.ensureFeatureFlagsLoaded(ctx)
	return b.buildFeatureFlagsResponse(now, snap), nil
}

// AdminUpdateFeatureFlag validates, persists, and atomically swaps a feature flag config in memory (0ms propagation).
func (b *Bot) AdminUpdateFeatureFlag(ctx context.Context, key string, req AdminFeatureFlagUpdateRequest) (AdminFeatureFlagsResponse, error) {
	now := b.nowFn().UTC()
	input := store.FeatureFlagInput{
		Key:            key,
		Enabled:        req.Enabled,
		RolloutPercent: req.RolloutPercent,
		RolloutScope:   req.RolloutScope,
		GuildOverrides: req.GuildOverrides,
		UserOverrides:  req.UserOverrides,
	}
	norm, err := store.NormalizeFeatureFlagInput(input)
	if err != nil {
		if errors.Is(err, store.ErrFeatureFlagNotFound) {
			return AdminFeatureFlagsResponse{}, featureFlagAPIError{sentinel: ErrFeatureFlagNotFound, message: "unknown feature flag"}
		}
		msg := strings.TrimPrefix(err.Error(), store.ErrFeatureFlagInvalidInput.Error()+": ")
		return AdminFeatureFlagsResponse{}, featureFlagAPIError{sentinel: ErrFeatureFlagBadRequest, message: msg}
	}

	b.flagsMu.Lock()
	defer b.flagsMu.Unlock()

	saved := norm
	saved.UpdatedAt = time.Unix(now.Unix(), 0).UTC()
	if b.store != nil {
		persisted, saveErr := b.store.UpsertFeatureFlag(ctx, input, now)
		if saveErr != nil {
			if errors.Is(saveErr, store.ErrFeatureFlagNotFound) {
				return AdminFeatureFlagsResponse{}, featureFlagAPIError{sentinel: ErrFeatureFlagNotFound, message: "unknown feature flag"}
			}
			if errors.Is(saveErr, store.ErrFeatureFlagInvalidInput) {
				msg := strings.TrimPrefix(saveErr.Error(), store.ErrFeatureFlagInvalidInput.Error()+": ")
				return AdminFeatureFlagsResponse{}, featureFlagAPIError{sentinel: ErrFeatureFlagBadRequest, message: msg}
			}
			return AdminFeatureFlagsResponse{}, fmt.Errorf("persist feature flag: %w", saveErr)
		}
		saved = persisted
	}

	prev := b.flagsSnap.Load()
	var nextMap map[string]store.FeatureFlag
	if prev != nil {
		nextMap = cloneFlagMap(prev.flags)
	} else {
		nextMap = newDefaultFeatureFlagSnapshot().flags
	}
	nextMap[saved.Key] = saved.Clone()
	nextSnap := &featureFlagSnapshot{
		flags:           nextMap,
		loadedFromStore: true,
	}
	b.flagsSnap.Store(nextSnap)
	return b.buildFeatureFlagsResponse(now, nextSnap), nil
}

// AdminResetFeatureFlag resets a registered feature flag to its default configuration and swaps it live.
func (b *Bot) AdminResetFeatureFlag(ctx context.Context, key string) (AdminFeatureFlagsResponse, error) {
	now := b.nowFn().UTC()
	def, ok := store.LookupFeatureFlagDefinition(key)
	if !ok {
		return AdminFeatureFlagsResponse{}, featureFlagAPIError{sentinel: ErrFeatureFlagNotFound, message: "unknown feature flag"}
	}

	b.flagsMu.Lock()
	defer b.flagsMu.Unlock()

	resetFlag := def.Default.Clone()
	if b.store != nil {
		persisted, err := b.store.ResetFeatureFlag(ctx, def.Key)
		if err != nil {
			if errors.Is(err, store.ErrFeatureFlagNotFound) {
				return AdminFeatureFlagsResponse{}, featureFlagAPIError{sentinel: ErrFeatureFlagNotFound, message: "unknown feature flag"}
			}
			return AdminFeatureFlagsResponse{}, fmt.Errorf("reset feature flag: %w", err)
		}
		resetFlag = persisted
	}

	prev := b.flagsSnap.Load()
	var nextMap map[string]store.FeatureFlag
	if prev != nil {
		nextMap = cloneFlagMap(prev.flags)
	} else {
		nextMap = newDefaultFeatureFlagSnapshot().flags
	}
	nextMap[resetFlag.Key] = resetFlag.Clone()
	nextSnap := &featureFlagSnapshot{
		flags:           nextMap,
		loadedFromStore: true,
	}
	b.flagsSnap.Store(nextSnap)
	return b.buildFeatureFlagsResponse(now, nextSnap), nil
}
