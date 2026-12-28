package bench

import (
	"context"
	"runtime"
	"runtime/debug"
	"time"
)

// RunIdle measures steady-state baseline memory (cgroup anon/file/slab, parent PSS) and CPU
// with zero active voice channels and zero running TTS worker processes.
func RunIdle(ctx context.Context, opts Options) ScenarioResult {
	dur := opts.Duration
	if dur <= 0 {
		dur = 15 * time.Second
	}
	res := ScenarioResult{
		Name: "idle",
		Params: map[string]any{
			"duration_sec": dur.Seconds(),
		},
	}

	rt, err := openBenchRuntime(ctx, opts.DataDir, "idle", opts, 1)
	if err != nil {
		res.Errors = 1
		res.Metrics = map[string]any{"error": err.Error()}
		return res
	}
	defer rt.cleanup()

	// Optionally mirror cold catalog sync if voicevox-go binary is present (0 ONNX RAM).
	catalogStyles := 0
	if rt.bot.VoicevoxSupervisor() != nil && fileExists(rt.voicevoxBin) {
		syncCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		if err := rt.bot.SyncEmbeddedCatalogOnStartup(syncCtx); err == nil {
			catalogStyles = len(rt.bot.Catalog().All())
		}
		cancel()
	}

	// Trigger the same idle cleanup path run on 0-VC transition before measuring steady-state baseline.
	rt.store.IdleMaintenance(ctx)
	runtime.GC()
	debug.FreeOSMemory()

	sampler := StartResourceSampler(opts.SampleInterval)
	timer := time.NewTimer(dur)
	select {
	case <-ctx.Done():
		timer.Stop()
	case <-timer.C:
	}
	res.Summary = sampler.Stop()
	res.Metrics = map[string]any{
		"catalog_styles": catalogStyles,
	}
	return res
}
