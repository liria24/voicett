package bench

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

// RunStoreCache benchmarks SQLite (modernc.org/sqlite), 256-guild LRU thrashing (B10),
// 200-rule dictionary substitution (B10), and audio_cache.db eviction under cap pressure (B11).
func RunStoreCache(ctx context.Context, opts Options) (res ScenarioResult) {
	guilds := opts.StoreGuilds
	if guilds <= 0 {
		guilds = 500
	}
	users := opts.StoreUsers
	if users <= 0 {
		users = 2000
	}

	res = ScenarioResult{
		Name: "store-cache",
		Params: map[string]any{
			"guilds": guilds,
			"users":  users,
		},
	}

	overall := StartResourceSampler(opts.SampleInterval)
	defer func() {
		res.Summary = overall.Stop()
	}()

	lookups := min(max(guilds*3, 100), 3000)
	scLRU := runStoreLRUThrashSubcase(ctx, opts, guilds, users, lookups)
	res.Subcases = append(res.Subcases, scLRU)
	res.Errors += scLRU.Errors

	dictIters := min(max(guilds*2, 100), 2000)
	scDict := runDict200RulesSubcase(ctx, opts, dictIters)
	res.Subcases = append(res.Subcases, scDict)
	res.Errors += scDict.Errors

	evictWrites := min(max(guilds, 80), 600)
	scEvict := runAudioCacheEvictSubcase(ctx, opts, evictWrites)
	res.Subcases = append(res.Subcases, scEvict)
	res.Errors += scEvict.Errors

	scBatchEvict := runAudioCacheBatchEvictSubcase(ctx, opts, evictWrites, 16)
	res.Subcases = append(res.Subcases, scBatchEvict)
	res.Errors += scBatchEvict.Errors

	return res
}

func runStoreLRUThrashSubcase(ctx context.Context, opts Options, guilds, users, lookups int) SubcaseResult {
	sc := SubcaseResult{
		Name: "lru_thrash_lookup",
		Params: map[string]any{
			"seeded_guilds": guilds,
			"seeded_users":  users,
			"lookups":       lookups,
		},
	}

	rt, err := openBenchRuntime(ctx, opts.DataDir, "store-lru", opts, 1)
	if err != nil {
		sc.Errors = 1
		sc.Metrics = map[string]any{"error": err.Error()}
		return sc
	}
	defer rt.cleanup()

	now := time.Now().UTC()
	guildIDs := make([]string, guilds)
	for i := 0; i < guilds; i++ {
		gid := fmt.Sprintf("8000000000000%05d", i+1)
		guildIDs[i] = gid
		if err := rt.store.UpsertGuildSettings(ctx, store.GuildSettings{
			GuildID:             gid,
			DefaultProvider:     speech.ProviderVoicevox,
			DefaultVoiceID:      speech.DefaultOpenJTalkVoiceID,
			AutoAssignVoice:     false,
			StyleID:             speech.DefaultStyleID,
			SpeedScale:          1.0,
			VolumePercent:       100,
			MaxChars:            200,
			AutoReadTextInVoice: true,
			ReadVCMembersOnly:   false,
			AllowMemberDict:     true,
			Locale:              "ja",
			UpdatedAt:           now,
		}); err != nil {
			sc.Errors++
			break
		}
		if i < min(guilds, 400) {
			_, _ = rt.store.UpsertDictEntry(ctx, store.DictEntry{
				GuildID:     gid,
				Pattern:     "gg",
				IsRegex:     false,
				Replacement: "グッドゲーム",
				Priority:    10,
				CreatedBy:   "bench",
				UpdatedAt:   now,
			})
		}
	}

	userIDs := make([]string, users)
	for i := 0; i < users; i++ {
		uid := fmt.Sprintf("9000000000000%05d", i+1)
		userIDs[i] = uid
		gid := guildIDs[i%guilds]
		if err := rt.store.UpsertUserPref(ctx, store.UserPref{
			GuildID:    gid,
			UserID:     uid,
			Provider:   speech.ProviderVoicevox,
			StyleID:    speech.DefaultStyleID,
			SpeedScale: 1.05,
			PitchScale: 0.0,
			UpdatedAt:  now,
		}); err != nil {
			sc.Errors++
			break
		}
	}

	rng := rand.New(rand.NewPCG(42, 99))
	latMs := make([]float64, 0, lookups)

	sampler := StartResourceSampler(opts.SampleInterval)
	t0 := time.Now()
	for i := 0; i < lookups; i++ {
		if ctx.Err() != nil {
			break
		}
		gIdx := rng.IntN(guilds)
		uIdx := rng.IntN(users)
		lt := time.Now()
		if _, err := rt.bot.BenchResolveSettingsAndDict(ctx, guildIDs[gIdx], userIDs[uIdx]); err != nil {
			sc.Errors++
			continue
		}
		latMs = append(latMs, float64(time.Since(lt).Microseconds())/1000.0)
	}
	wallSec := time.Since(t0).Seconds()
	summary := sampler.Stop()
	lat := SummarizeLatencies(latMs)

	sc.Summary = summary
	sc.LatencyMs = &lat
	sc.Metrics = map[string]any{
		"lookups_completed": len(latMs),
		"lookups_per_sec":   round3(float64(len(latMs)) / max(wallSec, 1e-6)),
		"wall_sec":          round3(wallSec),
	}
	return sc
}

func runDict200RulesSubcase(ctx context.Context, opts Options, iters int) SubcaseResult {
	sc := SubcaseResult{
		Name: "dict_apply_200_rules",
		Params: map[string]any{
			"literal_rules": 160,
			"regex_rules":   40,
			"iterations":    iters,
		},
	}

	rules := make([]speech.DictRule, 0, 200)
	for i := 0; i < 160; i++ {
		r, err := speech.ValidateAndCompileDictEntry(store.DictEntry{
			EntryID:     int64(i + 1),
			Pattern:     fmt.Sprintf("WORD%03d", i),
			Replacement: fmt.Sprintf("ワード%d", i),
			IsRegex:     false,
			Priority:    200 - i,
		})
		if err == nil {
			rules = append(rules, r)
		}
	}
	for i := 0; i < 40; i++ {
		r, err := speech.ValidateAndCompileDictEntry(store.DictEntry{
			EntryID:     int64(161 + i),
			Pattern:     fmt.Sprintf(`(?i)\bpat%02d[0-9]+\b`, i),
			Replacement: "パターン一致",
			IsRegex:     true,
			Priority:    40 - i,
		})
		if err == nil {
			rules = append(rules, r)
		}
	}

	latMs := make([]float64, 0, iters)
	sampler := StartResourceSampler(opts.SampleInterval)
	t0 := time.Now()
	for i := 0; i < iters; i++ {
		if ctx.Err() != nil {
			break
		}
		text := JapaneseCorpus[i%len(JapaneseCorpus)] + " WORD042 pat12999 WORD155"
		lt := time.Now()
		_ = speech.ApplyDictRules(text, rules)
		latMs = append(latMs, float64(time.Since(lt).Microseconds())/1000.0)
	}
	wallSec := time.Since(t0).Seconds()
	summary := sampler.Stop()
	lat := SummarizeLatencies(latMs)

	sc.Summary = summary
	sc.LatencyMs = &lat
	sc.Metrics = map[string]any{
		"rules_count":      len(rules),
		"messages_applied": len(latMs),
		"messages_per_sec": round3(float64(len(latMs)) / max(wallSec, 1e-6)),
	}
	return sc
}

func runAudioCacheEvictSubcase(ctx context.Context, opts Options, writes int) SubcaseResult {
	const (
		blobSize = 8 * 1024
	)
	// Choose a cap smaller than total write volume so Window-LRU + Main-LFU eviction always triggers.
	capBytes := int64(min(max((writes*blobSize)/3, 128*1024), 2*1024*1024))
	sc := SubcaseResult{
		Name: "audio_cache_eviction",
		Params: map[string]any{
			"writes":        writes,
			"blob_bytes":    blobSize,
			"cache_cap_mib": round3(float64(capBytes) / (1024 * 1024)),
		},
	}

	rt, err := openBenchRuntime(ctx, opts.DataDir, "cache-evict", opts, 1)
	if err != nil {
		sc.Errors = 1
		sc.Metrics = map[string]any{"error": err.Error()}
		return sc
	}
	defer rt.cleanup()

	blob := make([]byte, blobSize)
	for i := range blob {
		blob[i] = byte(i * 31)
	}

	latMs := make([]float64, 0, writes)
	now := time.Now().UTC()
	sampler := StartResourceSampler(opts.SampleInterval)
	t0 := time.Now()
	for i := 0; i < writes; i++ {
		if ctx.Err() != nil {
			break
		}
		sum := sha256.Sum256([]byte(fmt.Sprintf("bench-cache-key-%d", i)))
		key := hex.EncodeToString(sum[:])
		lt := time.Now()
		err := rt.store.PutAudioCache(ctx, store.AudioCacheEntry{
			CacheKey:       key,
			Provider:       speech.ProviderVoicevox,
			StyleID:        speech.DefaultStyleID,
			SpeedScale:     1.0,
			TextHash:       key,
			OpusBlob:       blob,
			ByteSize:       int64(len(blob)),
			LastAccessedAt: now.Add(time.Duration(i) * time.Second),
			CreatedAt:      now.Add(time.Duration(i) * time.Second),
		}, capBytes)
		if err != nil {
			sc.Errors++
			continue
		}
		latMs = append(latMs, float64(time.Since(lt).Microseconds())/1000.0)
	}
	wallSec := time.Since(t0).Seconds()
	summary := sampler.Stop()
	lat := SummarizeLatencies(latMs)

	sc.Summary = summary
	sc.LatencyMs = &lat
	sc.Metrics = map[string]any{
		"writes_completed": len(latMs),
		"writes_per_sec":   round3(float64(len(latMs)) / max(wallSec, 1e-6)),
		"wall_sec":         round3(wallSec),
	}
	return sc
}

func runAudioCacheBatchEvictSubcase(ctx context.Context, opts Options, writes int, batchSize int) SubcaseResult {
	const (
		blobSize = 8 * 1024
	)
	if batchSize < 2 {
		batchSize = 16
	}
	capBytes := int64(min(max((writes*blobSize)/3, 128*1024), 2*1024*1024))
	sc := SubcaseResult{
		Name: "audio_cache_batch_eviction",
		Params: map[string]any{
			"writes":        writes,
			"batch_size":    batchSize,
			"blob_bytes":    blobSize,
			"cache_cap_mib": round3(float64(capBytes) / (1024 * 1024)),
		},
	}

	rt, err := openBenchRuntime(ctx, opts.DataDir, "cache-batch-evict", opts, 1)
	if err != nil {
		sc.Errors = 1
		sc.Metrics = map[string]any{"error": err.Error()}
		return sc
	}
	defer rt.cleanup()

	blob := make([]byte, blobSize)
	for i := range blob {
		blob[i] = byte(i * 31)
	}

	batchLatMs := make([]float64, 0, (writes+batchSize-1)/batchSize)
	now := time.Now().UTC()
	completed := 0
	sampler := StartResourceSampler(opts.SampleInterval)
	t0 := time.Now()
	for i := 0; i < writes; i += batchSize {
		if ctx.Err() != nil {
			break
		}
		end := min(i+batchSize, writes)
		batch := make([]store.AudioCacheEntry, 0, end-i)
		for j := i; j < end; j++ {
			sum := sha256.Sum256([]byte(fmt.Sprintf("bench-batch-key-%d", j)))
			key := hex.EncodeToString(sum[:])
			batch = append(batch, store.AudioCacheEntry{
				CacheKey:       key,
				Provider:       speech.ProviderVoicevox,
				StyleID:        speech.DefaultStyleID,
				SpeedScale:     1.0,
				TextHash:       key,
				OpusBlob:       blob,
				ByteSize:       int64(len(blob)),
				LastAccessedAt: now.Add(time.Duration(j) * time.Second),
				CreatedAt:      now.Add(time.Duration(j) * time.Second),
			})
		}
		lt := time.Now()
		if err := rt.store.PutAudioCacheBatch(ctx, batch, capBytes); err != nil {
			sc.Errors++
			continue
		}
		batchLatMs = append(batchLatMs, float64(time.Since(lt).Microseconds())/1000.0)
		completed += len(batch)
	}
	wallSec := time.Since(t0).Seconds()
	summary := sampler.Stop()
	lat := SummarizeLatencies(batchLatMs)

	sc.Summary = summary
	sc.LatencyMs = &lat
	sc.Metrics = map[string]any{
		"writes_completed": completed,
		"batches":          len(batchLatMs),
		"writes_per_sec":   round3(float64(completed) / max(wallSec, 1e-6)),
		"wall_sec":         round3(wallSec),
	}
	return sc
}
