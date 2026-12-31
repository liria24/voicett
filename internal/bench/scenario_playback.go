package bench

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/bot"
	"github.com/liria24/voicett/internal/speech"
	"golang.org/x/crypto/chacha20poly1305"
)

// RunPlayback measures user-audible playback smoothness and audio-dropout risk:
//  1. stream_pacing: real streaming VOICEVOX synthesis consumed at strict 20ms (50Hz) real-time
//     pacing, recording TTFA, underrun/dropout counts, max inter-frame gap, and jitter.
//  2. fanout_<N>vcs: N concurrent speaking sessions through production NewVoiceAudioSender,
//     DAVE E2EE, and XChaCha20-Poly1305 UDP transport, recording 20ms pacing jitter and per-VC cost.
func RunPlayback(ctx context.Context, opts Options) (res ScenarioResult) {
	counts := opts.VoiceVCs
	if len(counts) == 0 {
		counts = []int{10, 50}
	}
	dur := opts.Duration
	if dur <= 0 {
		dur = 10 * time.Second
	}

	res = ScenarioResult{
		Name: "playback",
		Params: map[string]any{
			"vc_counts":    counts,
			"duration_sec": dur.Seconds(),
		},
	}

	overall := StartResourceSampler(opts.SampleInterval)
	defer func() {
		res.Summary = overall.Stop()
	}()

	if !opts.SkipVoicevox {
		scStream := runStreamPacingSubcase(ctx, opts)
		res.Subcases = append(res.Subcases, scStream)
		res.Errors += scStream.Errors
	}

	for _, n := range counts {
		if ctx.Err() != nil {
			break
		}
		sc := runPlaybackFanoutSubcase(ctx, opts, n, dur)
		res.Subcases = append(res.Subcases, sc)
		res.Errors += sc.Errors
	}
	return res
}

type streamPacingStats struct {
	frames       int64
	underruns    int64
	jitterOver20 int64
	maxGapMs     float64
	jitterMs     []float64
	err          error
}

func drainStreamAt20ms(ctx context.Context, st speech.OpusStream, stats *streamPacingStats) int {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	var lastFrameAt time.Time
	uttFrames := 0
	for {
		select {
		case <-ctx.Done():
			return uttFrames
		case <-ticker.C:
			frame, ok, fErr := st.TryNextFrame()
			if ok && len(frame) > 0 {
				now := time.Now()
				if !lastFrameAt.IsZero() {
					gapMs := float64(now.Sub(lastFrameAt).Microseconds()) / 1000.0
					stats.maxGapMs = max(stats.maxGapMs, gapMs)
					dev := math.Abs(gapMs - 20.0)
					stats.jitterMs = append(stats.jitterMs, dev)
					if dev > 20.0 {
						stats.jitterOver20++
					}
				}
				lastFrameAt = now
				uttFrames++
				stats.frames++
				continue
			}
			if errors.Is(fErr, io.EOF) {
				return uttFrames
			}
			if fErr != nil {
				stats.err = fErr
				return uttFrames
			}
			// Stream still producing but missed this 20ms deadline -> audible audio underrun.
			stats.underruns++
		}
	}
}

// runStreamPacingSubcase drives real VOICEVOX progressive streaming under a 20ms real-time
// playback ticker (mirroring Discord VoiceAudioSender) to directly detect audio underruns/gaps.
func runStreamPacingSubcase(ctx context.Context, opts Options) SubcaseResult {
	const utterances = 4
	sc := SubcaseResult{
		Name: "stream_pacing",
		Params: map[string]any{
			"provider":   speech.ProviderVoicevox,
			"utterances": utterances,
		},
	}

	rt, err := openBenchRuntime(ctx, opts.DataDir, "stream-pacing", opts, 2)
	if err != nil {
		sc.Errors = 1
		sc.Metrics = map[string]any{"error": err.Error()}
		return sc
	}
	defer rt.cleanup()

	if ok, skipNote := rt.hasEngine(speech.ProviderVoicevox); !ok {
		sc.Skipped = true
		sc.SkipNote = skipNote
		return sc
	}

	leaveVCs := rt.joinStubVCs(ctx, 1, 3001, 3002, 3003)

	// Single warmup synthesis so steady-state streaming pacing isn't conflated with cold spawn.
	if _, _, err := rt.bot.Router().Synthesize(ctx, buildBenchTTSRequest(speech.ProviderVoicevox, "ストリーミング事前準備です", 100)); err != nil {
		sc.Errors = 1
		sc.Metrics = map[string]any{"warmup_error": err.Error()}
		return sc
	}

	// Pick longer utterances from the tail of JapaneseCorpus so multi-slice progressive streaming runs.
	var (
		ttfbsMs    []float64
		totalLatMs []float64
		pacing     streamPacingStats
	)

	sampler := StartResourceSampler(opts.SampleInterval)
	for i := 0; i < utterances; i++ {
		if ctx.Err() != nil {
			break
		}
		base := JapaneseCorpus[len(JapaneseCorpus)-1-(i%len(JapaneseCorpus))]
		req := buildBenchTTSRequest(speech.ProviderVoicevox, fmt.Sprintf("%s、%d", base, i+1), 100)

		t0 := time.Now()
		st, _, err := rt.bot.Router().SynthesizeStream(ctx, req)
		if err != nil {
			sc.Errors++
			continue
		}
		if err := st.WaitPrebuffer(ctx, 1); err != nil {
			st.Close()
			sc.Errors++
			continue
		}
		ttfbsMs = append(ttfbsMs, elapsedMs(t0))

		pacing.err = nil
		uttFrames := drainStreamAt20ms(ctx, st, &pacing)
		st.Close()
		if pacing.err != nil {
			sc.Errors++
		}
		if uttFrames == 0 {
			sc.Errors++
			continue
		}
		totalLatMs = append(totalLatMs, elapsedMs(t0))
	}
	summary := sampler.Stop()

	leaveVCs()
	rt.stopAllWorkers(ctx)
	postExit := capturePostExitSample()

	ttfbSum := SummarizeLatencies(ttfbsMs)
	latSum := SummarizeLatencies(totalLatMs)
	jitSum := SummarizeLatencies(pacing.jitterMs)
	var over20Pct float64
	if pacing.frames > 0 {
		over20Pct = (float64(pacing.jitterOver20) / float64(pacing.frames)) * 100.0
	}

	sc.Summary = summary
	sc.TTFBMs = &ttfbSum
	sc.LatencyMs = &latSum
	sc.JitterMs = &jitSum
	sc.Metrics = map[string]any{
		"frames_played":        pacing.frames,
		"underrun_count":       pacing.underruns,
		"max_frame_gap_ms":     round3(pacing.maxGapMs),
		"jitter_over_20ms_pct": round3(over20Pct),
	}
	mergePostExitMetrics(sc.Metrics, postExit, false)
	return sc
}

type fanoutSession struct {
	sender voice.AudioSender
	udp    *benchVoiceUDPConn
	dave   godave.Session
	prov   *loopingOpusProvider
}

func startBenchUDPSink() (*net.UDPConn, <-chan struct{}, error) {
	sinkAddr, err := net.ResolveUDPAddr("udp4", "127.0.0.1:0")
	if err != nil {
		return nil, nil, err
	}
	sinkConn, err := net.ListenUDP("udp4", sinkAddr)
	if err != nil {
		return nil, nil, err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 2048)
		for {
			if _, err := sinkConn.Read(buf); err != nil {
				return
			}
		}
	}()
	return sinkConn, done, nil
}

func createFanoutSessions(
	vcCount int,
	targetAddr *net.UDPAddr,
	logger *slog.Logger,
	sampleOpusFrame []byte,
	recordJitter func(float64),
	framesSent, bytesSent, writeErrs *atomic.Int64,
) ([]*fanoutSession, int, int) {
	sessions := make([]*fanoutSession, 0, vcCount)
	daveMaxProto := 0
	dialErrs := 0
	for i := range vcCount {
		rawUDP, err := net.DialUDP("udp4", nil, targetAddr)
		if err != nil {
			dialErrs++
			continue
		}
		var key [chacha20poly1305.KeySize]byte
		_, _ = rand.Read(key[:])
		aead, err := chacha20poly1305.NewX(key[:])
		if err != nil {
			_ = rawUDP.Close()
			dialErrs++
			continue
		}
		daveSess := bot.NewBenchDAVESession(logger, godave.UserID(fmt.Sprintf("%d", 100000+i)))
		daveMaxProto = max(daveMaxProto, daveSess.MaxSupportedProtocolVersion())
		daveSess.SetChannelID(godave.ChannelID(200000 + i))
		daveSess.AssignSsrcToCodec(uint32(1000+i), godave.CodecOpus)

		gwProto := 0
		explicitReadyProbe := true
		if daveSess.MaxSupportedProtocolVersion() > 0 && daveSess.Ready() {
			gwProto = daveSess.MaxSupportedProtocolVersion()
			explicitReadyProbe = false
		}

		udpWrap := &benchVoiceUDPConn{
			conn:               rawUDP,
			ssrc:               uint32(1000 + i),
			dave:               daveSess,
			aead:               aead,
			explicitReadyProbe: explicitReadyProbe,
			recordJitter:       recordJitter,
			framesSent:         framesSent,
			bytesSent:          bytesSent,
			writeErrs:          writeErrs,
		}
		vcConn := &benchVoiceConn{
			guildID: snowflake.ID(10000 + i),
			udp:     udpWrap,
			dave:    daveSess,
			gw:      &benchVoiceGateway{ssrc: uint32(1000 + i), daveProto: gwProto},
		}
		prov := &loopingOpusProvider{frame: sampleOpusFrame}
		sessions = append(sessions, &fanoutSession{
			sender: speech.NewVoiceAudioSender(logger, prov, vcConn),
			udp:    udpWrap,
			dave:   daveSess,
			prov:   prov,
		})
	}
	return sessions, daveMaxProto, dialErrs
}

func runPlaybackFanoutSubcase(ctx context.Context, opts Options, vcCount int, dur time.Duration) SubcaseResult {
	sc := SubcaseResult{
		Name: fmt.Sprintf("fanout_%dvcs", vcCount),
		Params: map[string]any{
			"speaking_vcs": vcCount,
			"duration_sec": dur.Seconds(),
		},
	}

	preBaseline := capturePostExitSample()
	baseMemMiB := preBaseline.Parent.PSSMiB
	if preBaseline.CgroupAvailable && preBaseline.CgroupAnonBytes > 0 {
		baseMemMiB = bytesToMiB(preBaseline.CgroupAnonBytes)
	}

	sinkConn, sinkDone, err := startBenchUDPSink()
	if err != nil {
		sc.Errors = 1
		sc.Metrics = map[string]any{"error": err.Error()}
		return sc
	}
	defer sinkConn.Close()

	sampleOpusFrame := make([]byte, 60)
	sampleOpusFrame[0] = 0x78
	for i := 1; i < len(sampleOpusFrame); i++ {
		sampleOpusFrame[i] = byte(i * 17)
	}

	var (
		framesSent    atomic.Int64
		bytesSent     atomic.Int64
		writeErrs     atomic.Int64
		jitterSamples atomic.Int64
		jitterOver5   atomic.Int64
		jitterOver20  atomic.Int64
		jitterMu      sync.Mutex
		jitterMs      = make([]float64, 0, min(vcCount*int(dur.Seconds())*5, 100000))
	)
	const maxJitterSamples = 100000
	recordJitter := func(absJitterMs float64) {
		jitterSamples.Add(1)
		if absJitterMs > 5.0 {
			jitterOver5.Add(1)
		}
		if absJitterMs > 20.0 {
			jitterOver20.Add(1)
		}
		jitterMu.Lock()
		if len(jitterMs) < maxJitterSamples {
			jitterMs = append(jitterMs, absJitterMs)
		}
		jitterMu.Unlock()
	}

	sessions, daveMaxProto, dialErrs := createFanoutSessions(
		vcCount,
		sinkConn.LocalAddr().(*net.UDPAddr),
		newBenchLogger(opts.Verbose),
		sampleOpusFrame,
		recordJitter,
		&framesSent, &bytesSent, &writeErrs,
	)
	sc.Errors += dialErrs

	runtime.GC()
	debug.FreeOSMemory()

	for _, s := range sessions {
		s.sender.Open()
	}
	time.Sleep(200 * time.Millisecond)
	framesSent.Store(0)
	bytesSent.Store(0)
	jitterSamples.Store(0)
	jitterOver5.Store(0)
	jitterOver20.Store(0)
	jitterMu.Lock()
	jitterMs = jitterMs[:0]
	jitterMu.Unlock()

	sampler := StartResourceSampler(opts.SampleInterval)
	t0 := time.Now()
	timer := time.NewTimer(dur)
	select {
	case <-ctx.Done():
		timer.Stop()
	case <-timer.C:
	}
	wallSec := time.Since(t0).Seconds()
	summary := sampler.Stop()

	for _, s := range sessions {
		s.sender.Close()
		_ = s.udp.Close()
		_ = s.dave.Close()
	}
	_ = sinkConn.Close()
	<-sinkDone

	totalFrames := framesSent.Load()
	totalBytes := bytesSent.Load()
	jitterMu.Lock()
	jCopy := append([]float64(nil), jitterMs...)
	jitterMu.Unlock()
	jSum := SummarizeLatencies(jCopy)

	var vcpuPer100, memPer100, kbpsPerVC, over5Pct, over20Pct float64
	if len(sessions) > 0 {
		scale := 100.0 / float64(len(sessions))
		vcpuPer100 = summary.AvgVCPU * scale
		activeMem := summary.ParentAvgPSSMiB
		if summary.CgroupAvailable && summary.AvgAnonMiB > 0 {
			activeMem = summary.AvgAnonMiB
		}
		memPer100 = max(activeMem-baseMemMiB, 0) * scale
		kbpsPerVC = (float64(totalBytes) * 8.0 / 1000.0) / max(wallSec*float64(len(sessions)), 1e-6)
	}
	if samples := jitterSamples.Load(); samples > 0 {
		over5Pct = jitterOverPct(jitterOver5.Load(), samples)
		over20Pct = jitterOverPct(jitterOver20.Load(), samples)
	}

	sc.Summary = summary
	sc.JitterMs = &jSum
	sc.Errors += int(writeErrs.Load())
	sc.Metrics = map[string]any{
		"active_speaking_vcs":      len(sessions),
		"dave_max_proto_version":   daveMaxProto,
		"frames_sent":              totalFrames,
		"bytes_sent":               totalBytes,
		"avg_egress_kbps_per_vc":   round3(kbpsPerVC),
		"vcpu_per_100_speaking_vc": round3(vcpuPer100),
		"mem_mib_per_100_vc":       round3(memPer100),
		"jitter_over_5ms_pct":      round3(over5Pct),
		"jitter_over_20ms_pct":     round3(over20Pct),
		"go_gc_cpu_share_pct":      round3(summary.GoGCCPUShareOfParent * 100.0),
		"go_peak_goroutines":       summary.GoPeakGoroutines,
	}
	return sc
}

type loopingOpusProvider struct {
	frame  []byte
	closed atomic.Bool
}

func (p *loopingOpusProvider) ProvideOpusFrame() ([]byte, error) {
	if p.closed.Load() {
		return nil, io.EOF
	}
	return p.frame, nil
}

func (p *loopingOpusProvider) Close() { p.closed.Store(true) }

type benchVoiceGateway struct {
	voice.Gateway
	ssrc      uint32
	daveProto int
}

func (g *benchVoiceGateway) SSRC() uint32             { return g.ssrc }
func (g *benchVoiceGateway) DaveProtocolVersion() int { return g.daveProto }
func (g *benchVoiceGateway) Status() voice.Status     { return voice.StatusReady }

type benchVoiceConn struct {
	voice.Conn
	guildID snowflake.ID
	udp     voice.UDPConn
	dave    godave.Session
	gw      voice.Gateway
}

func (c *benchVoiceConn) GuildID() snowflake.ID                                  { return c.guildID }
func (c *benchVoiceConn) UDP() voice.UDPConn                                     { return c.udp }
func (c *benchVoiceConn) DAVE() godave.Session                                   { return c.dave }
func (c *benchVoiceConn) Gateway() voice.Gateway                                 { return c.gw }
func (c *benchVoiceConn) SetSpeaking(context.Context, voice.SpeakingFlags) error { return nil }
func (c *benchVoiceConn) Close(context.Context)                                  {}

type benchVoiceUDPConn struct {
	voice.UDPConn
	conn *net.UDPConn
	ssrc uint32
	dave godave.Session
	aead interface {
		Seal(dst, nonce, plaintext, additionalData []byte) []byte
		NonceSize() int
		Overhead() int
	}
	explicitReadyProbe bool
	seq                uint16
	timestamp          uint32
	nonceCounter       uint32
	lastWriteAt        time.Time
	sampleCounter      uint64
	encBuf             [512]byte
	pktBuf             [512]byte
	nonceBuf           [chacha20poly1305.NonceSizeX]byte
	recordJitter       func(float64)
	nowFn              func() time.Time
	framesSent         *atomic.Int64
	bytesSent          *atomic.Int64
	writeErrs          *atomic.Int64
}

func (u *benchVoiceUDPConn) Write(p []byte) (int, error) {
	now := time.Now()
	if u.nowFn != nil {
		now = u.nowFn()
	}
	if !u.lastWriteAt.IsZero() {
		u.sampleCounter++
		if u.sampleCounter%5 == 0 && u.recordJitter != nil {
			dtMs := float64(now.Sub(u.lastWriteAt).Microseconds()) / 1000.0
			diff := dtMs - 20.0
			if diff < 0 {
				diff = -diff
			}
			u.recordJitter(diff)
		}
	}
	u.lastWriteAt = now

	if u.explicitReadyProbe && u.dave != nil {
		_ = u.dave.Ready()
	}

	payload := p
	if u.dave != nil {
		maxLen := u.dave.MaxEncryptedFrameSize(len(p))
		if maxLen > 0 && maxLen <= len(u.encBuf) {
			if n, err := u.dave.Encrypt(u.ssrc, p, u.encBuf[:maxLen]); err == nil && n > 0 {
				payload = u.encBuf[:n]
			}
		}
	}

	u.seq++
	u.timestamp += 960
	u.nonceCounter++
	u.pktBuf[0] = 0x80
	u.pktBuf[1] = 0x78
	binary.BigEndian.PutUint16(u.pktBuf[2:4], u.seq)
	binary.BigEndian.PutUint32(u.pktBuf[4:8], u.timestamp)
	binary.BigEndian.PutUint32(u.pktBuf[8:12], u.ssrc)

	binary.BigEndian.PutUint32(u.nonceBuf[:4], u.nonceCounter)
	sealed := u.aead.Seal(u.pktBuf[:12], u.nonceBuf[:], payload, u.pktBuf[:12])
	sealed = binary.BigEndian.AppendUint32(sealed, u.nonceCounter)

	n, err := u.conn.Write(sealed)
	if err != nil {
		u.writeErrs.Add(1)
		return 0, err
	}
	u.framesSent.Add(1)
	u.bytesSent.Add(int64(n))
	return len(p), nil
}

func (u *benchVoiceUDPConn) Close() error {
	if u.conn != nil {
		return u.conn.Close()
	}
	return nil
}

func jitterOverPct(exceeded, samples int64) float64 {
	if samples <= 0 || exceeded <= 0 {
		return 0
	}
	if exceeded > samples {
		exceeded = samples
	}
	return (float64(exceeded) / float64(samples)) * 100.0
}
