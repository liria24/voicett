package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"
)

func TestAudioCacheMetaAndPrefixFilterInvariantsProperty(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	st, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })

	// Use tight byte cap so window/main admission and eviction fire repeatedly during random ops.
	const maxBytes int64 = 4096
	rng := rand.New(rand.NewPCG(42, 99))
	baseTime := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	keys := make([]string, 32)
	for i := range keys {
		sum := sha256.Sum256([]byte(fmt.Sprintf("prop-key-%02d", i)))
		keys[i] = hex.EncodeToString(sum[:])
	}

	assertInvariants := func(step int) {
		t.Helper()
		if err := st.flushPendingCacheTouches(ctx); err != nil {
			t.Fatalf("step %d: flushPendingCacheTouches: %v", step, err)
		}

		var metaTotalBytes, metaWindowBytes int64
		var metaTotalEntries, metaWindowEntries int
		if err := st.cache.reader.QueryRowContext(ctx,
			`SELECT total_bytes, window_bytes, total_entries, window_entries FROM cache_meta WHERE id = 1;`,
		).Scan(&metaTotalBytes, &metaWindowBytes, &metaTotalEntries, &metaWindowEntries); err != nil {
			t.Fatalf("step %d: query cache_meta: %v", step, err)
		}

		var sqlTotalBytes, sqlWindowBytes int64
		var sqlTotalEntries, sqlWindowEntries int
		if err := st.cache.reader.QueryRowContext(ctx,
			`SELECT
				COALESCE(SUM(byte_size), 0),
				COALESCE(SUM(CASE WHEN segment = 'window' THEN byte_size ELSE 0 END), 0),
				COUNT(*),
				COALESCE(SUM(CASE WHEN segment = 'window' THEN 1 ELSE 0 END), 0)
			 FROM audio_cache;`,
		).Scan(&sqlTotalBytes, &sqlWindowBytes, &sqlTotalEntries, &sqlWindowEntries); err != nil {
			t.Fatalf("step %d: query audio_cache aggregates: %v", step, err)
		}

		if metaTotalBytes != sqlTotalBytes || metaWindowBytes != sqlWindowBytes ||
			metaTotalEntries != sqlTotalEntries || metaWindowEntries != sqlWindowEntries {
			t.Fatalf("step %d: cache_meta drift: meta=(bytes=%d winBytes=%d entries=%d winEntries=%d) sql=(bytes=%d winBytes=%d entries=%d winEntries=%d)",
				step, metaTotalBytes, metaWindowBytes, metaTotalEntries, metaWindowEntries,
				sqlTotalBytes, sqlWindowBytes, sqlTotalEntries, sqlWindowEntries)
		}
		if gotKnown := st.KnownAudioCacheEntries(); gotKnown != sqlTotalEntries {
			t.Fatalf("step %d: KnownAudioCacheEntries=%d != SQL COUNT(*)=%d", step, gotKnown, sqlTotalEntries)
		}
		if sqlTotalBytes > maxBytes {
			t.Fatalf("step %d: SQL total_bytes=%d exceeds maxBytes=%d", step, sqlTotalBytes, maxBytes)
		}
	}

	now := baseTime
	for step := range 220 {
		now = now.Add(time.Duration(1+rng.IntN(400)) * time.Second)
		op := rng.IntN(10)
		switch {
		case op < 5: // Single put (insert or overwrite)
			k := keys[rng.IntN(len(keys))]
			size := 128 + rng.IntN(700)
			blob := make([]byte, size)
			blob[0] = byte(step)
			if err := st.PutAudioCache(ctx, AudioCacheEntry{
				CacheKey:       k,
				Provider:       "voicevox",
				StyleID:        3,
				SpeedScale:     1.0,
				TextHash:       k[:16],
				OpusBlob:       blob,
				LastAccessedAt: now,
				CreatedAt:      now,
			}, maxBytes); err != nil {
				t.Fatalf("step %d: PutAudioCache: %v", step, err)
			}
		case op < 7: // Batch put of 2-3 entries
			n := 2 + rng.IntN(2)
			batch := make([]AudioCacheEntry, 0, n)
			for j := range n {
				k := keys[rng.IntN(len(keys))]
				size := 128 + rng.IntN(500)
				blob := make([]byte, size)
				blob[0] = byte(step + j)
				batch = append(batch, AudioCacheEntry{
					CacheKey:       k,
					Provider:       "openjtalk",
					VoiceID:        "mei_normal",
					SpeedScale:     1.0,
					TextHash:       k[:16],
					OpusBlob:       blob,
					LastAccessedAt: now,
					CreatedAt:      now,
				})
			}
			if err := st.PutAudioCacheBatch(ctx, batch, maxBytes); err != nil {
				t.Fatalf("step %d: PutAudioCacheBatch: %v", step, err)
			}
		default: // Get (exercises L1 prefix filter + hit touch recording)
			k := keys[rng.IntN(len(keys))]
			entry, err := st.GetAudioCache(ctx, k, now)
			if err != nil {
				t.Fatalf("step %d: GetAudioCache: %v", step, err)
			}
			if entry != nil && !st.HasKnownCacheKey(k) {
				t.Fatalf("step %d: GetAudioCache returned hit for key absent from prefix filter", step)
			}
		}

		if step%25 == 0 {
			assertInvariants(step)
		}
	}
	assertInvariants(220)
}

func TestFeatureFlagEvaluateMonotonicityAndPrecedenceProperty(t *testing.T) {
	t.Parallel()

	guildIDs := make([]string, 150)
	userIDs := make([]string, 150)
	for i := range 150 {
		guildIDs[i] = fmt.Sprintf("100000000000000%04d", i+1)
		userIDs[i] = fmt.Sprintf("200000000000000%04d", i+1)
	}

	for _, scope := range []string{FeatureFlagScopeGuild, FeatureFlagScopeUser} {
		t.Run("monotonic_"+scope, func(t *testing.T) {
			t.Parallel()
			for i := range len(guildIDs) {
				gid, uid := guildIDs[i], userIDs[i]
				seenEnabled := false
				for pct := 0; pct <= 100; pct++ {
					flag := FeatureFlag{
						Key:            FlagPrewarmTyping,
						Enabled:        true,
						RolloutPercent: pct,
						RolloutScope:   scope,
					}
					got, reason := flag.Evaluate(gid, uid)
					// Determinism check.
					got2, reason2 := flag.Evaluate(gid, uid)
					if got != got2 || reason != reason2 {
						t.Fatalf("non-deterministic Evaluate(%s,%s,%d): (%v,%s) vs (%v,%s)", gid, uid, pct, got, reason, got2, reason2)
					}
					if pct == 0 && (got || reason != "rollout_none") {
						t.Fatalf("pct=0 must be disabled with rollout_none, got (%v,%s)", got, reason)
					}
					if pct == 100 && (!got || reason != "rollout_all") {
						t.Fatalf("pct=100 must be enabled with rollout_all, got (%v,%s)", got, reason)
					}
					if seenEnabled && !got {
						t.Fatalf("monotonicity violated for scope=%s subject=(%s,%s): enabled below %d%% but disabled at %d%%", scope, gid, uid, pct, pct)
					}
					if got {
						seenEnabled = true
					}
					if !flag.CanEverMatch() && got {
						t.Fatalf("CanEverMatch()=false contradicted Evaluate()=true at pct=%d", pct)
					}
				}
			}
		})
	}

	// Precedence invariant: kill_switch > user_override > guild_override > rollout_percent.
	gid := guildIDs[0]
	uid := userIDs[0]

	killFlag := FeatureFlag{
		Key:            FlagPrewarmTyping,
		Enabled:        false,
		RolloutPercent: 100,
		GuildOverrides: map[string]bool{gid: true},
		UserOverrides:  map[string]bool{uid: true},
	}
	if killFlag.CanEverMatch() {
		t.Fatal("disabled flag must report CanEverMatch=false")
	}
	if ok, reason := killFlag.Evaluate(gid, uid); ok || reason != "kill_switch" {
		t.Fatalf("kill switch violated: (%v, %s)", ok, reason)
	}

	userBeatsGuild := FeatureFlag{
		Key:            FlagPrewarmTyping,
		Enabled:        true,
		RolloutPercent: 100,
		GuildOverrides: map[string]bool{gid: true},
		UserOverrides:  map[string]bool{uid: false},
	}
	if ok, reason := userBeatsGuild.Evaluate(gid, uid); ok || reason != "user_override" {
		t.Fatalf("user override must beat guild override: (%v, %s)", ok, reason)
	}

	guildBeatsRollout := FeatureFlag{
		Key:            FlagPrewarmTyping,
		Enabled:        true,
		RolloutPercent: 100,
		GuildOverrides: map[string]bool{gid: false},
	}
	if ok, reason := guildBeatsRollout.Evaluate(gid, uid); ok || reason != "guild_override" {
		t.Fatalf("guild override must beat rollout_all: (%v, %s)", ok, reason)
	}

	// Missing subject returns false + missing_subject when 1..99%.
	missingSubj := FeatureFlag{Key: FlagPrewarmTyping, Enabled: true, RolloutPercent: 50, RolloutScope: FeatureFlagScopeUser}
	if ok, reason := missingSubj.Evaluate(gid, ""); ok || reason != "missing_subject" {
		t.Fatalf("empty user subject expected (false, missing_subject), got (%v, %s)", ok, reason)
	}
}
