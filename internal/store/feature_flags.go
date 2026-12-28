package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"strconv"
	"strings"
	"time"
)

const (
	// FlagPrewarmTyping controls speculative TTS prewarming triggered by Discord TYPING_START events.
	FlagPrewarmTyping = "prewarm.typing"

	FeatureFlagScopeGuild = "guild"
	FeatureFlagScopeUser  = "user"

	MaxFeatureFlagOverridesPerScope = 100
)

var (
	// ErrFeatureFlagNotFound indicates an unknown feature flag key outside the registered catalog.
	ErrFeatureFlagNotFound = errors.New("feature flag not found")
	// ErrFeatureFlagInvalidInput indicates invalid rollout bounds, scope, or Snowflake override IDs.
	ErrFeatureFlagInvalidInput = errors.New("invalid feature flag input")
)

// FeatureFlagDefinition declares a known runtime feature flag and its factory default.
type FeatureFlagDefinition struct {
	Key         string
	Title       string
	Description string
	Default     FeatureFlag
}

// FeatureFlag represents a persisted or default feature flag configuration.
type FeatureFlag struct {
	Key            string
	Enabled        bool
	RolloutPercent int
	RolloutScope   string
	GuildOverrides map[string]bool
	UserOverrides  map[string]bool
	UpdatedAt      time.Time
}

// FeatureFlagInput carries admin-supplied configuration updates for a feature flag.
type FeatureFlagInput struct {
	Key            string
	Enabled        bool
	RolloutPercent int
	RolloutScope   string
	GuildOverrides map[string]bool
	UserOverrides  map[string]bool
}

var knownFeatureFlagDefs = []FeatureFlagDefinition{
	{
		Key:         FlagPrewarmTyping,
		Title:       "Typing prewarm",
		Description: "Speculatively prewarm the speaker's TTS engine or VOICEVOX model on Discord TYPING_START in monitored channels.",
		Default: FeatureFlag{
			Key:            FlagPrewarmTyping,
			Enabled:        true,
			RolloutPercent: 0,
			RolloutScope:   FeatureFlagScopeGuild,
		},
	},
}

// KnownFeatureFlagDefinitions returns an ordered copy of all registered runtime feature flags.
func KnownFeatureFlagDefinitions() []FeatureFlagDefinition {
	out := make([]FeatureFlagDefinition, len(knownFeatureFlagDefs))
	for i, d := range knownFeatureFlagDefs {
		d.Default = d.Default.Clone()
		out[i] = d
	}
	return out
}

// LookupFeatureFlagDefinition finds a registered feature flag definition by key.
func LookupFeatureFlagDefinition(key string) (FeatureFlagDefinition, bool) {
	k := strings.TrimSpace(key)
	for _, d := range knownFeatureFlagDefs {
		if d.Key == k {
			d.Default = d.Default.Clone()
			return d, true
		}
	}
	return FeatureFlagDefinition{}, false
}

// DefaultFeatureFlag returns the factory default configuration for a known flag key.
func DefaultFeatureFlag(key string) (FeatureFlag, bool) {
	def, ok := LookupFeatureFlagDefinition(key)
	if !ok {
		return FeatureFlag{}, false
	}
	return def.Default.Clone(), true
}

// Clone returns a deep copy of f so callers cannot mutate shared map references.
func (f FeatureFlag) Clone() FeatureFlag {
	cp := f
	if len(f.GuildOverrides) > 0 {
		cp.GuildOverrides = make(map[string]bool, len(f.GuildOverrides))
		maps.Copy(cp.GuildOverrides, f.GuildOverrides)
	} else {
		cp.GuildOverrides = make(map[string]bool)
	}
	if len(f.UserOverrides) > 0 {
		cp.UserOverrides = make(map[string]bool, len(f.UserOverrides))
		maps.Copy(cp.UserOverrides, f.UserOverrides)
	} else {
		cp.UserOverrides = make(map[string]bool)
	}
	return cp
}

// IsDefault reports whether f matches its registered factory default configuration.
func (f FeatureFlag) IsDefault() bool {
	def, ok := DefaultFeatureFlag(f.Key)
	if !ok {
		return false
	}
	if f.Enabled != def.Enabled || f.RolloutPercent != def.RolloutPercent || f.RolloutScope != def.RolloutScope {
		return false
	}
	return maps.Equal(nonNilBoolMap(f.GuildOverrides), nonNilBoolMap(def.GuildOverrides)) &&
		maps.Equal(nonNilBoolMap(f.UserOverrides), nonNilBoolMap(def.UserOverrides))
}

func nonNilBoolMap(m map[string]bool) map[string]bool {
	if m == nil {
		return map[string]bool{}
	}
	return m
}

// CanEverMatch reports whether f can return true for any (guildID, userID) pair.
// Used on hot paths (such as Discord TYPING_START early-drop) to skip all work in O(1) when 0% and un-overridden.
func (f FeatureFlag) CanEverMatch() bool {
	if !f.Enabled {
		return false
	}
	if f.RolloutPercent > 0 {
		return true
	}
	for _, allow := range f.UserOverrides {
		if allow {
			return true
		}
	}
	for _, allow := range f.GuildOverrides {
		if allow {
			return true
		}
	}
	return false
}

// Evaluate deterministically resolves whether f is active for (guildID, userID) along with
// a stable reason code ("kill_switch", "user_override", "guild_override", "rollout_all",
// "rollout_none", "rollout_bucket", or "missing_subject").
//
// Precedence:
//  1. Kill switch (Enabled == false) -> false
//  2. Explicit user override -> override value
//  3. Explicit guild override -> override value
//  4. Rollout percentage (0 -> false, 100 -> true, 1..99 -> FNV-1a-64 deterministic bucket)
func (f FeatureFlag) Evaluate(guildID, userID string) (bool, string) {
	if !f.Enabled {
		return false, "kill_switch"
	}
	if uid := strings.TrimSpace(userID); uid != "" {
		if allow, ok := f.UserOverrides[uid]; ok {
			return allow, "user_override"
		}
	}
	if gid := strings.TrimSpace(guildID); gid != "" {
		if allow, ok := f.GuildOverrides[gid]; ok {
			return allow, "guild_override"
		}
	}
	if f.RolloutPercent >= 100 {
		return true, "rollout_all"
	}
	if f.RolloutPercent <= 0 {
		return false, "rollout_none"
	}
	subject := strings.TrimSpace(guildID)
	scope := f.RolloutScope
	if scope == FeatureFlagScopeUser {
		subject = strings.TrimSpace(userID)
	} else {
		scope = FeatureFlagScopeGuild
	}
	if subject == "" {
		return false, "missing_subject"
	}
	return featureFlagBucket(f.Key, scope, subject) < f.RolloutPercent, "rollout_bucket"
}

func featureFlagBucket(flagKey, scope, subject string) int {
	h := fnv.New64a()
	_, _ = h.Write([]byte(flagKey))
	_, _ = h.Write([]byte{':'})
	_, _ = h.Write([]byte(scope))
	_, _ = h.Write([]byte{':'})
	_, _ = h.Write([]byte(subject))
	return int(h.Sum64() % 100)
}

// IsValidDiscordSnowflake reports whether raw is a 17-20 digit positive uint64 Discord snowflake ID.
func IsValidDiscordSnowflake(raw string) bool {
	if len(raw) < 17 || len(raw) > 20 {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return false
		}
	}
	v, err := strconv.ParseUint(raw, 10, 64)
	return err == nil && v > 0
}

// NormalizeFeatureFlagScope validates and normalizes rollout_scope to "guild" or "user".
func NormalizeFeatureFlagScope(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", FeatureFlagScopeGuild:
		return FeatureFlagScopeGuild, true
	case FeatureFlagScopeUser:
		return FeatureFlagScopeUser, true
	default:
		return "", false
	}
}

func normalizeOverrideMap(in map[string]bool, label string) (map[string]bool, error) {
	if len(in) > MaxFeatureFlagOverridesPerScope {
		return nil, fmt.Errorf("%w: %s exceeds limit of %d entries", ErrFeatureFlagInvalidInput, label, MaxFeatureFlagOverridesPerScope)
	}
	out := make(map[string]bool, len(in))
	for rawID, allow := range in {
		id := strings.TrimSpace(rawID)
		if !IsValidDiscordSnowflake(id) {
			return nil, fmt.Errorf("%w: %s contains invalid Discord ID %q", ErrFeatureFlagInvalidInput, label, rawID)
		}
		out[id] = allow
	}
	return out, nil
}

// NormalizeFeatureFlagInput validates and normalizes a feature flag update against registered keys.
func NormalizeFeatureFlagInput(input FeatureFlagInput) (FeatureFlag, error) {
	key := strings.TrimSpace(input.Key)
	if _, ok := LookupFeatureFlagDefinition(key); !ok {
		return FeatureFlag{}, fmt.Errorf("%w: %q", ErrFeatureFlagNotFound, key)
	}
	if input.RolloutPercent < 0 || input.RolloutPercent > 100 {
		return FeatureFlag{}, fmt.Errorf("%w: rollout_percent must be between 0 and 100", ErrFeatureFlagInvalidInput)
	}
	scope, ok := NormalizeFeatureFlagScope(input.RolloutScope)
	if !ok {
		return FeatureFlag{}, fmt.Errorf("%w: rollout_scope must be guild or user", ErrFeatureFlagInvalidInput)
	}
	guildOverrides, err := normalizeOverrideMap(input.GuildOverrides, "guild_overrides")
	if err != nil {
		return FeatureFlag{}, err
	}
	userOverrides, err := normalizeOverrideMap(input.UserOverrides, "user_overrides")
	if err != nil {
		return FeatureFlag{}, err
	}
	return FeatureFlag{
		Key:            key,
		Enabled:        input.Enabled,
		RolloutPercent: input.RolloutPercent,
		RolloutScope:   scope,
		GuildOverrides: guildOverrides,
		UserOverrides:  userOverrides,
	}, nil
}

// ListFeatureFlags returns all registered feature flags merged with any persisted overrides.
func (s *Store) ListFeatureFlags(ctx context.Context) ([]FeatureFlag, error) {
	defs := KnownFeatureFlagDefinitions()
	byKey := make(map[string]FeatureFlag, len(defs))
	for _, d := range defs {
		byKey[d.Key] = d.Default.Clone()
	}

	rows, err := s.MainReader().QueryContext(ctx, `SELECT
		flag_key, enabled, rollout_percent, rollout_scope, guild_overrides_json, user_overrides_json, updated_at
		FROM feature_flags;`)
	if err != nil {
		return nil, fmt.Errorf("list feature flags: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			key              string
			enabledInt       int
			rolloutPct       int
			rolloutScope     string
			guildJSON        string
			userJSON         string
			updatedAtUnixSec int64
		)
		if err := rows.Scan(&key, &enabledInt, &rolloutPct, &rolloutScope, &guildJSON, &userJSON, &updatedAtUnixSec); err != nil {
			return nil, fmt.Errorf("scan feature flag: %w", err)
		}
		if _, known := byKey[key]; !known {
			continue
		}
		var guildOv, userOv map[string]bool
		if strings.TrimSpace(guildJSON) != "" {
			_ = json.Unmarshal([]byte(guildJSON), &guildOv)
		}
		if strings.TrimSpace(userJSON) != "" {
			_ = json.Unmarshal([]byte(userJSON), &userOv)
		}
		norm, normErr := NormalizeFeatureFlagInput(FeatureFlagInput{
			Key:            key,
			Enabled:        enabledInt != 0,
			RolloutPercent: rolloutPct,
			RolloutScope:   rolloutScope,
			GuildOverrides: guildOv,
			UserOverrides:  userOv,
		})
		if normErr != nil {
			continue
		}
		if updatedAtUnixSec > 0 {
			norm.UpdatedAt = time.Unix(updatedAtUnixSec, 0).UTC()
		}
		byKey[key] = norm
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate feature flags: %w", err)
	}

	out := make([]FeatureFlag, 0, len(defs))
	for _, d := range defs {
		out = append(out, byKey[d.Key].Clone())
	}
	return out, nil
}

// UpsertFeatureFlag validates and persists a feature flag configuration.
func (s *Store) UpsertFeatureFlag(ctx context.Context, input FeatureFlagInput, now time.Time) (FeatureFlag, error) {
	norm, err := NormalizeFeatureFlagInput(input)
	if err != nil {
		return FeatureFlag{}, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	norm.UpdatedAt = time.Unix(now.Unix(), 0).UTC()

	guildBytes, err := json.Marshal(norm.GuildOverrides)
	if err != nil {
		return FeatureFlag{}, fmt.Errorf("marshal guild_overrides: %w", err)
	}
	userBytes, err := json.Marshal(norm.UserOverrides)
	if err != nil {
		return FeatureFlag{}, fmt.Errorf("marshal user_overrides: %w", err)
	}
	enabledInt := 0
	if norm.Enabled {
		enabledInt = 1
	}

	if err := withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		_, execErr := tx.ExecContext(ctx, `INSERT INTO feature_flags (
			flag_key, enabled, rollout_percent, rollout_scope, guild_overrides_json, user_overrides_json, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(flag_key) DO UPDATE SET
			enabled = excluded.enabled,
			rollout_percent = excluded.rollout_percent,
			rollout_scope = excluded.rollout_scope,
			guild_overrides_json = excluded.guild_overrides_json,
			user_overrides_json = excluded.user_overrides_json,
			updated_at = excluded.updated_at;`,
			norm.Key, enabledInt, norm.RolloutPercent, norm.RolloutScope, string(guildBytes), string(userBytes), norm.UpdatedAt.Unix(),
		)
		return execErr
	}); err != nil {
		return FeatureFlag{}, fmt.Errorf("upsert feature flag: %w", err)
	}
	return norm.Clone(), nil
}

// ResetFeatureFlag deletes any persisted customization for key so the factory default applies.
func (s *Store) ResetFeatureFlag(ctx context.Context, key string) (FeatureFlag, error) {
	k := strings.TrimSpace(key)
	def, ok := DefaultFeatureFlag(k)
	if !ok {
		return FeatureFlag{}, fmt.Errorf("%w: %q", ErrFeatureFlagNotFound, k)
	}
	if err := withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		_, execErr := tx.ExecContext(ctx, `DELETE FROM feature_flags WHERE flag_key = ?;`, k)
		return execErr
	}); err != nil {
		return FeatureFlag{}, fmt.Errorf("reset feature flag: %w", err)
	}
	return def, nil
}
