package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
)

// Realistic Discord MESSAGE_CREATE JSON payload (~1.5 KB) representing an unconnected guild message.
const sampleGatewayMessageJSON = `{
	"id": "1320000000000000001",
	"type": 0,
	"channel_id": "1310000000000000001",
	"guild_id": "1300000000000000001",
	"content": "今日の夜9時からゲームやろうぜ！ https://example.com/room/12345 よろしくー",
	"timestamp": "2026-12-27T12:00:00.000000+00:00",
	"tts": false,
	"mention_everyone": false,
	"mentions": [],
	"mention_roles": [],
	"attachments": [],
	"embeds": [],
	"pinned": false,
	"flags": 0,
	"author": {
		"id": "1290000000000000001",
		"username": "sample_user_001",
		"discriminator": "0",
		"global_name": "サンプルユーザー",
		"avatar": "a_0123456789abcdef0123456789abcdef",
		"bot": false,
		"public_flags": 64
	},
	"member": {
		"nick": "サンプル",
		"roles": ["1280000000000000001", "1280000000000000002"],
		"joined_at": "2024-04-01T00:00:00.000000+00:00",
		"deaf": false,
		"mute": false,
		"flags": 0
	}
}`

// RunGatewayStorm measures CPU, Go GC overhead, and memory behavior when high-rate MESSAGE_CREATE
// events arrive from unconnected guilds (verifying B4 & B9). It compares three modes:
//   - current:   full JSON unmarshal + trackedEventDispatcher.OnEvent (production path today)
//   - earlydrop: full JSON unmarshal + lock-free unconnected guild drop before dispatcher queue/goroutine
//   - rawscan:   zero-copy byte scan of "guild_id" before JSON unmarshal (ideal pre-deserialization filter)
func RunGatewayStorm(ctx context.Context, opts Options) (res ScenarioResult) {
	rates := opts.GatewayRates
	if len(rates) == 0 {
		rates = []int{1000, 5000, 15000}
	}
	dur := opts.Duration
	if dur <= 0 {
		dur = 10 * time.Second
	}
	res = ScenarioResult{
		Name: "gateway-storm",
		Params: map[string]any{
			"rates_per_sec": rates,
			"duration_sec":  dur.Seconds(),
		},
	}

	overall := StartResourceSampler(opts.SampleInterval)
	defer func() {
		res.Summary = overall.Stop()
	}()

	for _, rate := range rates {
		if ctx.Err() != nil {
			break
		}
		for _, mode := range []string{"current", "earlydrop", "rawscan"} {
			sc := runGatewayStormSubcase(ctx, opts, fmt.Sprintf("%s_%deps", mode, rate), rate, dur, mode)
			res.Subcases = append(res.Subcases, sc)
			res.Errors += sc.Errors
		}
	}
	return res
}

var guildIDFieldBytes = []byte(`"guild_id"`)

// extractGuildIDFast performs a zero-allocation byte scan for `"guild_id": "..."`.
func extractGuildIDFast(raw []byte) (snowflake.ID, bool) {
	idx := bytes.Index(raw, guildIDFieldBytes)
	if idx < 0 {
		return 0, false
	}
	rest := raw[idx+len(guildIDFieldBytes):]
	colon := bytes.IndexByte(rest, ':')
	if colon < 0 {
		return 0, false
	}
	rest = rest[colon+1:]
	q1 := bytes.IndexByte(rest, '"')
	if q1 < 0 {
		return 0, false
	}
	rest = rest[q1+1:]
	q2 := bytes.IndexByte(rest, '"')
	if q2 <= 0 {
		return 0, false
	}
	var v uint64
	for i := 0; i < q2; i++ {
		c := rest[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		v = v*10 + uint64(c-'0')
	}
	return snowflake.ID(v), true
}

func runGatewayStormSubcase(
	ctx context.Context,
	opts Options,
	name string,
	targetRate int,
	dur time.Duration,
	mode string,
) SubcaseResult {
	sc := SubcaseResult{
		Name: name,
		Params: map[string]any{
			"target_events_per_sec": targetRate,
			"duration_sec":          dur.Seconds(),
			"mode":                  mode,
		},
	}

	rt, err := openBenchRuntime(ctx, opts.DataDir, name, opts, 1)
	if err != nil {
		sc.Errors = 1
		sc.Metrics = map[string]any{"error": err.Error()}
		return sc
	}
	defer rt.cleanup()

	listener := rt.bot.EventListener()
	if listener == nil {
		sc.Errors = 1
		sc.Metrics = map[string]any{"error": "nil bot EventListener"}
		return sc
	}

	// Pre-generate 256 distinct guild payloads so per-guild map/queue contention mimics real multi-guild traffic.
	const guildPoolSize = 256
	payloads := make([][]byte, guildPoolSize)
	for i := range guildPoolSize {
		gid := fmt.Sprintf("%d", 1300000000000000000+i)
		payloads[i] = bytes.ReplaceAll([]byte(sampleGatewayMessageJSON), []byte("1300000000000000001"), []byte(gid))
	}

	// Simulate active guild lookup set (empty = 100% unconnected drop path).
	activeGuilds := map[snowflake.ID]struct{}{
		snowflake.ID(999999999999999999): {},
	}

	runtime.GC()
	debug.FreeOSMemory()

	var (
		processed atomic.Int64
		errCount  atomic.Int64
		seq       atomic.Int64
	)

	workers := min(max(runtime.NumCPU(), 2), 8)
	batchPerTick := max(1, targetRate/(workers*100)) // 10ms pacing ticks across workers
	tickInterval := time.Duration(float64(time.Second) * float64(batchPerTick*workers) / float64(targetRate))
	if tickInterval < time.Millisecond {
		tickInterval = time.Millisecond
		batchPerTick = max(1, int(float64(targetRate)/float64(workers*1000)))
	}

	runCtx, cancel := context.WithTimeout(ctx, dur)
	defer cancel()

	sampler := StartResourceSampler(opts.SampleInterval)
	t0 := time.Now()

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			ticker := time.NewTicker(tickInterval)
			defer ticker.Stop()
			localIdx := workerID * 31
			for {
				select {
				case <-runCtx.Done():
					return
				case <-ticker.C:
					for b := 0; b < batchPerTick; b++ {
						if runCtx.Err() != nil {
							return
						}
						raw := payloads[localIdx%guildPoolSize]
						localIdx++
						if mode == "rawscan" {
							gid, ok := extractGuildIDFast(raw)
							if !ok {
								errCount.Add(1)
								continue
							}
							if _, active := activeGuilds[gid]; !active {
								processed.Add(1)
								continue
							}
						}
						var msg discord.Message
						if err := json.Unmarshal(raw, &msg); err != nil {
							errCount.Add(1)
							continue
						}
						gid := snowflake.ID(1300000000000000000 + (localIdx % guildPoolSize))
						if msg.GuildID != nil {
							gid = *msg.GuildID
						}
						if mode == "earlydrop" {
							if _, _, connected := rt.bot.Pipeline().MonitoredChannels(gid); !connected {
								processed.Add(1)
								continue
							}
						}
						s := int(seq.Add(1))
						ev := &events.GuildMessageCreate{
							GenericGuildMessage: &events.GenericGuildMessage{
								GenericEvent: events.NewGenericEvent(nil, s, 0),
								MessageID:    msg.ID,
								Message:      msg,
								ChannelID:    msg.ChannelID,
								GuildID:      gid,
							},
						}
						listener.OnEvent(ev)
						processed.Add(1)
					}
				}
			}
		}(w)
	}
	wg.Wait()

	// Brief settle so any queued goroutines finish before closing sampler.
	time.Sleep(50 * time.Millisecond)
	wallSec := time.Since(t0).Seconds()
	summary := sampler.Stop()

	n := processed.Load()
	achievedRate := float64(n) / max(wallSec, 1e-6)
	var vcpuPer10k float64
	if achievedRate > 0 {
		vcpuPer10k = summary.AvgVCPU * (10000.0 / achievedRate)
	}
	var usPerEvent float64
	if n > 0 {
		usPerEvent = (summary.AvgVCPU * summary.DurationSec * 1e6) / float64(n)
	}

	sc.Summary = summary
	sc.Errors = int(errCount.Load())
	sc.Metrics = map[string]any{
		"events_processed":         n,
		"achieved_events_per_sec":  round3(achievedRate),
		"vcpu_per_10k_events_sec":  round3(vcpuPer10k),
		"cpu_usec_per_event":       round3(usPerEvent),
		"go_gc_cpu_share_pct":      round3(summary.GoGCCPUShareOfParent * 100.0),
		"go_gc_cycles_delta":       summary.GoGCCyclesDelta,
		"go_peak_goroutines":       summary.GoPeakGoroutines,
	}
	return sc
}
