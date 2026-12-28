package bench

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"runtime"
	"runtime/debug"
	"time"

	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

// RunVolume benchmarks SQLite settings/dict lookup latency, audio_cache.db write/read/eviction
// on the mounted Railway volume, peak scratch disk bytes, and post-IdleMaintenance pagecache drop.
func RunVolume(ctx context.Context, opts Options) (res ScenarioResult) {
	guilds := opts.StoreGuilds
	if guilds <= 0 {
		guilds = 250
	}
	users := opts.StoreUsers
	if users <= 0 {
		users = 1000
	}

	res = ScenarioResult{
		Name: "volume",
		Params: map[string]any{
			"guilds": guilds,
			"users":  users,
		},
	}

	overall := StartResourceSampler(opts.SampleInterval)
	defer func() {
		res.Summary = overall.Stop()
	}()

	lookups := min(max(guilds*4, 200), 2000)
	scLookup := runVolumeSettingsDictSubcase(ctx, opts, guilds, users, lookups)
	res.Subcases = append(res.Subcases, scLookup)
	res.Errors += scLookup.Errors

	writes := min(max(guilds, 80), 400)
	scCache := runVolumeAudioCacheSubcase(ctx, opts, writes)
	res.Subcases = append(res.Subcases, scCache)
	res.Errors += scCache.Errors

	return res
}

func runVolumeSettingsDictSubcase(ctx context.Context, opts Options, guilds, users, lookups int) SubcaseResult {
	sc := SubcaseResult{
		Name: "settings_dict_lookup",
		Params: map[string]any{
			"guilds":  guilds,
			"users":   users,
			"lookups": lookups,
		},
	}

	rt, err := openBenchRuntime(ctx, opts.DataDir, "vol-settings", opts, 1)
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
			StyleID:             speech.DefaultStyleID,
			SpeedScale:          1.0,
			VolumePercent:       100,
			MaxChars:            200,
			AutoReadTextInVoice: true,
			AllowMemberDict:     true,
			Locale:              "ja",
			UpdatedAt:           now,
		}); err != nil {
			sc.Errors++
			break
		}
		if i < min(guilds, 200) {
			_, _ = rt.store.UpsertDictEntry(ctx, store.DictEntry{
				GuildID:     gid,
				Pattern:     "gg",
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
		gid := guildIDs[rng.IntN(guilds)]
		uid := userIDs[rng.IntN(users)]
		lt := time.Now()
		if _, err := rt.bot.BenchResolveSettingsAndDict(ctx, gid, uid); err != nil {
			sc.Errors++
			continue
		}
		latMs = append(latMs, float64(time.Since(lt).Microseconds())/1000.0)
	}
	wallSec := time.Since(t0).Seconds()
	summary := sampler.Stop()
	peakBytes := DirSizeBytes(rt.dataDir)

	rt.store.IdleMaintenance(ctx)
	runtime.GC()
	debug.FreeOSMemory()
	postIdle := captureSample(0)

	lat := SummarizeLatencies(latMs)
	sc.Summary = summary
	sc.LatencyMs = &lat
	sc.Metrics = map[string]any{
		"lookups_completed":         len(latMs),
		"lookups_per_sec":           round3(float64(len(latMs)) / max(wallSec, 1e-6)),
		"volume_peak_bytes":         peakBytes,
		"post_exit_cgroup_mem_mib":  round3(bytesToMiB(postIdle.CgroupMemCurrentBytes)),
		"post_exit_cgroup_file_mib": round3(bytesToMiB(postIdle.CgroupFileBytes)),
	}
	return sc
}

func runVolumeAudioCacheSubcase(ctx context.Context, opts Options, writes int) SubcaseResult {
	sc := SubcaseResult{
		Name: "audio_cache_io",
		Params: map[string]any{
			"writes":        writes,
			"blob_bytes":    8192,
			"max_cache_mib": 2,
		},
	}

	rt, err := openBenchRuntime(ctx, opts.DataDir, "vol-cache", opts, 1)
	if err != nil {
		sc.Errors = 1
		sc.Metrics = map[string]any{"error": err.Error()}
		return sc
	}
	defer rt.cleanup()

	blob := make([]byte, 8192)
	for i := range blob {
		blob[i] = byte((i*31 + 7) & 0xff)
	}
	const capBytes int64 = 2 * 1024 * 1024

	keys := make([]string, writes)
	for i := 0; i < writes; i++ {
		h := sha256.Sum256([]byte(fmt.Sprintf("bench-audio-key-%d", i)))
		keys[i] = hex.EncodeToString(h[:])
	}

	latMs := make([]float64, 0, writes*2)
	sampler := StartResourceSampler(opts.SampleInterval)
	t0 := time.Now()
	now := time.Now().UTC()
	for i, key := range keys {
		if ctx.Err() != nil {
			break
		}
		lt := time.Now()
		entry := store.AudioCacheEntry{
			CacheKey:       key,
			Provider:       speech.ProviderVoicevox,
			StyleID:        speech.DefaultStyleID,
			SpeedScale:     1.0,
			TextHash:       key[:16],
			OpusBlob:       blob,
			ByteSize:       int64(len(blob)),
			ScoreUpdatedAt: now,
			LastAccessedAt: now,
			CreatedAt:      now,
		}
		if err := rt.store.PutAudioCache(ctx, entry, capBytes); err != nil {
			sc.Errors++
			continue
		}
		latMs = append(latMs, float64(time.Since(lt).Microseconds())/1000.0)
		// Interleave reads on recent keys to mirror real cache-hit pressure on Volume SQLite.
		if i > 0 {
			rKey := keys[i-1]
			rl := time.Now()
			if _, err := rt.store.GetAudioCache(ctx, rKey, now); err != nil {
				sc.Errors++
				continue
			}
			latMs = append(latMs, float64(time.Since(rl).Microseconds())/1000.0)
		}
	}
	wallSec := time.Since(t0).Seconds()
	summary := sampler.Stop()
	peakBytes := DirSizeBytes(rt.dataDir)

	rt.store.IdleMaintenance(ctx)
	runtime.GC()
	debug.FreeOSMemory()
	postIdle := captureSample(0)

	lat := SummarizeLatencies(latMs)
	sc.Summary = summary
	sc.LatencyMs = &lat
	sc.Metrics = map[string]any{
		"ops_completed":             len(latMs),
		"ops_per_sec":               round3(float64(len(latMs)) / max(wallSec, 1e-6)),
		"volume_peak_bytes":         peakBytes,
		"post_exit_cgroup_mem_mib":  round3(bytesToMiB(postIdle.CgroupMemCurrentBytes)),
		"post_exit_cgroup_file_mib": round3(bytesToMiB(postIdle.CgroupFileBytes)),
	}
	return sc
}
