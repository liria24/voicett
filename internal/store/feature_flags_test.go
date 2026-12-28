package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestFeatureFlagEvaluationPrecedenceAndMonotonicRollout(t *testing.T) {
	t.Parallel()
	const (
		guildA = "123456789012345678"
		guildB = "223456789012345678"
		user1  = "323456789012345678"
		user2  = "423456789012345678"
	)

	def, ok := DefaultFeatureFlag(FlagPrewarmTyping)
	if !ok {
		t.Fatal("expected prewarm.typing default flag registered")
	}
	if !def.Enabled || def.RolloutPercent != 0 || def.RolloutScope != FeatureFlagScopeGuild {
		t.Fatalf("unexpected default prewarm.typing: %+v", def)
	}
	if def.CanEverMatch() {
		t.Fatal("expected 0% un-overridden default flag CanEverMatch=false")
	}
	if on, reason := def.Evaluate(guildA, user1); on || reason != "rollout_none" {
		t.Fatalf("expected default evaluation false/rollout_none, got %v/%s", on, reason)
	}

	// Kill switch overrides everything including explicit user/guild allow overrides and 100% rollout.
	killed := FeatureFlag{
		Key:            FlagPrewarmTyping,
		Enabled:        false,
		RolloutPercent: 100,
		RolloutScope:   FeatureFlagScopeGuild,
		GuildOverrides: map[string]bool{guildA: true},
		UserOverrides:  map[string]bool{user1: true},
	}
	if killed.CanEverMatch() {
		t.Fatal("expected killed flag CanEverMatch=false")
	}
	if on, reason := killed.Evaluate(guildA, user1); on || reason != "kill_switch" {
		t.Fatalf("expected kill_switch, got %v/%s", on, reason)
	}

	// Precedence: user override > guild override > rollout.
	layered := FeatureFlag{
		Key:            FlagPrewarmTyping,
		Enabled:        true,
		RolloutPercent: 0,
		RolloutScope:   FeatureFlagScopeGuild,
		GuildOverrides: map[string]bool{guildA: true, guildB: false},
		UserOverrides:  map[string]bool{user1: false, user2: true},
	}
	if !layered.CanEverMatch() {
		t.Fatal("expected overridden flag CanEverMatch=true")
	}
	if on, reason := layered.Evaluate(guildA, user1); on || reason != "user_override" {
		t.Fatalf("expected user deny to beat guild allow, got %v/%s", on, reason)
	}
	if on, reason := layered.Evaluate(guildB, user2); !on || reason != "user_override" {
		t.Fatalf("expected user allow to beat guild deny, got %v/%s", on, reason)
	}
	if on, reason := layered.Evaluate(guildA, "999999999999999999"); !on || reason != "guild_override" {
		t.Fatalf("expected guild allow when no user override, got %v/%s", on, reason)
	}

	// Deterministic monotonic rollout: any subject enabled at 10% must stay enabled at 50%.
	f10 := FeatureFlag{Key: FlagPrewarmTyping, Enabled: true, RolloutPercent: 10, RolloutScope: FeatureFlagScopeGuild}
	f50 := FeatureFlag{Key: FlagPrewarmTyping, Enabled: true, RolloutPercent: 50, RolloutScope: FeatureFlagScopeGuild}
	enabled10, enabled50 := 0, 0
	for i := range 200 {
		gid := fmt.Sprintf("13000000000000%04d", i)
		on10, _ := f10.Evaluate(gid, user1)
		on50, _ := f50.Evaluate(gid, user1)
		if on10 && !on50 {
			t.Fatalf("rollout not monotonic for guild %s: 10%%=true, 50%%=false", gid)
		}
		if on10 {
			enabled10++
		}
		if on50 {
			enabled50++
		}
	}
	if enabled10 == 0 || enabled50 <= enabled10 {
		t.Fatalf("expected reasonable bucket spread, got enabled10=%d enabled50=%d", enabled10, enabled50)
	}
}

func TestFeatureFlagsPersistenceAndValidation(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()
	now := time.Unix(1735000000, 0).UTC()

	flags, err := s.ListFeatureFlags(ctx)
	if err != nil {
		t.Fatalf("ListFeatureFlags initial: %v", err)
	}
	if len(flags) != 1 || flags[0].Key != FlagPrewarmTyping || !flags[0].IsDefault() {
		t.Fatalf("unexpected initial flags: %+v", flags)
	}

	// Validation errors.
	if _, err := s.UpsertFeatureFlag(ctx, FeatureFlagInput{Key: "unknown.flag"}, now); !errors.Is(err, ErrFeatureFlagNotFound) {
		t.Fatalf("expected ErrFeatureFlagNotFound, got %v", err)
	}
	if _, err := s.UpsertFeatureFlag(ctx, FeatureFlagInput{Key: FlagPrewarmTyping, RolloutPercent: 101}, now); !errors.Is(err, ErrFeatureFlagInvalidInput) {
		t.Fatalf("expected invalid rollout_percent error, got %v", err)
	}
	if _, err := s.UpsertFeatureFlag(ctx, FeatureFlagInput{
		Key:            FlagPrewarmTyping,
		Enabled:        true,
		RolloutScope:   FeatureFlagScopeGuild,
		GuildOverrides: map[string]bool{"not-a-snowflake": true},
	}, now); !errors.Is(err, ErrFeatureFlagInvalidInput) {
		t.Fatalf("expected invalid snowflake error, got %v", err)
	}

	const guildID = "123456789012345678"
	const userID = "987654321098765432"
	saved, err := s.UpsertFeatureFlag(ctx, FeatureFlagInput{
		Key:            FlagPrewarmTyping,
		Enabled:        true,
		RolloutPercent: 25,
		RolloutScope:   FeatureFlagScopeUser,
		GuildOverrides: map[string]bool{guildID: true},
		UserOverrides:  map[string]bool{userID: false},
	}, now)
	if err != nil {
		t.Fatalf("UpsertFeatureFlag: %v", err)
	}
	if saved.IsDefault() || saved.RolloutPercent != 25 || saved.RolloutScope != FeatureFlagScopeUser {
		t.Fatalf("unexpected saved flag: %+v", saved)
	}

	reloaded, err := s.ListFeatureFlags(ctx)
	if err != nil {
		t.Fatalf("ListFeatureFlags reload: %v", err)
	}
	if len(reloaded) != 1 || reloaded[0].RolloutPercent != 25 || !reloaded[0].GuildOverrides[guildID] || reloaded[0].UserOverrides[userID] {
		t.Fatalf("unexpected reloaded flags: %+v", reloaded)
	}

	reset, err := s.ResetFeatureFlag(ctx, FlagPrewarmTyping)
	if err != nil {
		t.Fatalf("ResetFeatureFlag: %v", err)
	}
	if !reset.IsDefault() {
		t.Fatalf("expected default after reset, got %+v", reset)
	}
}

func TestSpeakerActivityAndPrewarmRollupStore(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := context.Background()
	t0 := time.Unix(1735000000, 0).UTC()

	if err := s.UpsertUserTTSActivity(ctx, []UserTTSActivity{
		{GuildID: "g1", UserID: "u1", EWMAScore: 3.5, UtteranceCount: 4, LastUsedAt: t0},
		{GuildID: "g1", UserID: "u2", EWMAScore: 1.2, UtteranceCount: 1, LastUsedAt: t0.Add(time.Minute)},
		{GuildID: "g2", UserID: "u9", EWMAScore: 9.0, UtteranceCount: 9, LastUsedAt: t0.Add(-100 * 24 * time.Hour)},
	}); err != nil {
		t.Fatalf("UpsertUserTTSActivity: %v", err)
	}

	// Older update must not clobber newer ewma_score; newer update supersedes.
	if err := s.UpsertUserTTSActivity(ctx, []UserTTSActivity{
		{GuildID: "g1", UserID: "u2", EWMAScore: 0.1, UtteranceCount: 1, LastUsedAt: t0},
		{GuildID: "g1", UserID: "u1", EWMAScore: 5.0, UtteranceCount: 6, LastUsedAt: t0.Add(2 * time.Minute)},
	}); err != nil {
		t.Fatalf("UpsertUserTTSActivity update: %v", err)
	}

	rows, err := s.ListGuildUserTTSActivity(ctx, "g1", 10)
	if err != nil {
		t.Fatalf("ListGuildUserTTSActivity: %v", err)
	}
	if len(rows) != 2 || rows[0].UserID != "u1" || rows[0].EWMAScore != 5.0 || rows[1].UserID != "u2" || rows[1].EWMAScore != 1.2 {
		t.Fatalf("unexpected activity rows: %+v", rows)
	}

	pruned, err := s.PruneUserTTSActivity(ctx, t0.Add(-90*24*time.Hour))
	if err != nil || pruned != 1 {
		t.Fatalf("expected 1 pruned activity row, got %d err=%v", pruned, err)
	}
	if err := s.DeleteGuildUserTTSActivity(ctx, "g1"); err != nil {
		t.Fatalf("DeleteGuildUserTTSActivity: %v", err)
	}
	if afterDel, err := s.ListGuildUserTTSActivity(ctx, "g1", 10); err != nil || len(afterDel) != 0 {
		t.Fatalf("expected 0 rows after delete, got %+v err=%v", afterDel, err)
	}

	// Prewarm rollup accumulate & prune.
	ws := t0.Truncate(time.Hour).Unix()
	if err := s.InsertPrewarmTelemetryRollup(ctx, []PrewarmTelemetryRollupRow{
		{WindowStart: ws, Source: "join_predict", Attempts: 3, Hits: 2, SkippedGuard: 1},
		{WindowStart: ws - 7200, Source: "typing", Attempts: 1, Hits: 1},
	}); err != nil {
		t.Fatalf("InsertPrewarmTelemetryRollup 1: %v", err)
	}
	if err := s.InsertPrewarmTelemetryRollup(ctx, []PrewarmTelemetryRollupRow{
		{WindowStart: ws, Source: "join_predict", Attempts: 2, Hits: 1, SkippedCooldown: 4, Errors: 1},
	}); err != nil {
		t.Fatalf("InsertPrewarmTelemetryRollup 2: %v", err)
	}
	gotRollups, err := s.QueryPrewarmTelemetryRollup(ctx, time.Unix(ws, 0).UTC())
	if err != nil {
		t.Fatalf("QueryPrewarmTelemetryRollup: %v", err)
	}
	if len(gotRollups) != 1 || gotRollups[0].Attempts != 5 || gotRollups[0].Hits != 3 || gotRollups[0].SkippedGuard != 1 || gotRollups[0].SkippedCooldown != 4 || gotRollups[0].Errors != 1 {
		t.Fatalf("unexpected prewarm rollup: %+v", gotRollups)
	}
	prunedRollups, err := s.PrunePrewarmTelemetryRollup(ctx, time.Unix(ws, 0).UTC())
	if err != nil || prunedRollups != 1 {
		t.Fatalf("expected 1 pruned prewarm rollup, got %d err=%v", prunedRollups, err)
	}
}
