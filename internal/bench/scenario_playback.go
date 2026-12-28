package bench

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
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

	if rt.bot.VoicevoxSupervisor() == nil || !fileExists(rt.voicevoxBin) {
		sc.Skipped = true
		sc.SkipNote = "voicevox-go binary not found"
		return sc
	}

	rt.bot.Pipeline().SetVoiceManager(noopVoiceMgr{}, snowflake.ID(1))
	ready := make(chan error, 1)
	if err := rt.bot.Pipeline().Join(ctx, snowflake.ID(3001), snowflake.ID(3002), snowflake.ID(3003), map[snowflake.ID]struct{}{snowflake.ID(42): {}}, func(e error) {
		ready <- e
	}); err == nil {
		<-ready
	}

	// Single warmup synthesis so steady-state streaming pacing isn't conflated with cold spawn.
	if _, _, err := rt.bot.Router().Synthesize(ctx, buildBenchTTSRequest(speech.ProviderVoicevox, "ストリーミング事前準備です", 100)); err != nil {
		sc.Errors = 1
		sc.Metrics = map[string]any{"warmup_error": err.Error()}
		return sc
	}

	// Pick longer utterances from the tail of JapaneseCorpus so multi-slice progressive streaming runs.
	var (
		ttfbsMs      []float64
		totalLatMs   []float64
		jitterMs     []float64
		totalFrames  int64
		underruns    int64
		jitterOver20 int64
		maxGapMs     float64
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
		ttfbsMs = append(ttfbsMs, float64(time.Since(t0).Microseconds())/1000.0)

		ticker := time.NewTicker(20 * time.Millisecond)
		var lastFrameAt time.Time
		uttFrames := 0
	drainLoop:
		for {
			select {
			case <-ctx.Done():
				break drainLoop
			case <-ticker.C:
				frame, ok, fErr := st.TryNextFrame()
				if ok && len(frame) > 0 {
					now := time.Now()
					if !lastFrameAt.IsZero() {
						gapMs := float64(now.Sub(lastFrameAt).Microseconds()) / 1000.0
						if gapMs > maxGapMs {
							maxGapMs = gapMs
						}
						dev := gapMs - 20.0
						if dev < 0 {
							dev = -dev
						}
						jitterMs = append(jitterMs, dev)
						if dev > 20.0 {
							jitterOver20++
						}
					}
					lastFrameAt = now
					uttFrames++
					totalFrames++
					continue
				}
				if errors.Is(fErr, io.EOF) {
					break drainLoop
				}
				if fErr != nil {
					sc.Errors++
					break drainLoop
				}
				// Stream still producing but missed this 20ms deadline -> audible audio underrun.
				underruns++
			}
		}
		ticker.Stop()
		st.Close()
		if uttFrames == 0 {
			sc.Errors++
			continue
		}
		totalLatMs = append(totalLatMs, float64(time.Since(t0).Microseconds())/1000.0)
	}
	summary := sampler.Stop()

	rt.bot.Pipeline().Leave(ctx, snowflake.ID(3001))
	stopAllWorkersForBench(ctx, rt)
	runtime.GC()
	debug.FreeOSMemory()
	postExit := captureSample(0)

	ttfbSum := SummarizeLatencies(ttfbsMs)
	latSum := SummarizeLatencies(totalLatMs)
	jitSum := SummarizeLatencies(jitterMs)
	var over20Pct float64
	if totalFrames > 0 {
		over20Pct = (float64(jitterOver20) / float64(totalFrames)) * 100.0
	}

	sc.Summary = summary
	sc.TTFBMs = &ttfbSum
	sc.LatencyMs = &latSum
	sc.JitterMs = &jitSum
	sc.Metrics = map[string]any{
		"frames_played":             totalFrames,
		"underrun_count":            underruns,
		"max_frame_gap_ms":          round3(maxGapMs),
		"jitter_over_20ms_pct":      round3(over20Pct),
		"post_exit_cgroup_mem_mib":  round3(bytesToMiB(postExit.CgroupMemCurrentBytes)),
		"post_exit_cgroup_file_mib": round3(bytesToMiB(postExit.CgroupFileBytes)),
	}
	return sc
}

func runPlaybackFanoutSubcase(ctx context.Context, opts Options, vcCount int, dur time.Duration) SubcaseResult {
	sc := SubcaseResult{
		Name: fmt.Sprintf("fanout_%dvcs", vcCount),
		Params: map[string]any{
			"speaking_vcs": vcCount,
			"duration_sec": dur.Seconds(),
		},
	}

	runtime.GC()
	debug.FreeOSMemory()
	preBaseline := captureSample(0)
	baseMemMiB := preBaseline.Parent.PSSMiB
	if preBaseline.CgroupAvailable && preBaseline.CgroupAnonBytes > 0 {
		baseMemMiB = bytesToMiB(preBaseline.CgroupAnonBytes)
	}

	sinkAddr, err := net.ResolveUDPAddr("udp4", "127.0.0.1:0")
	if err != nil {
		sc.Errors = 1
		sc.Metrics = map[string]any{"error": err.Error()}
		return sc
	}
	sinkConn, err := net.ListenUDP("udp4", sinkAddr)
	if err != nil {
		sc.Errors = 1
		sc.Metrics = map[string]any{"error": err.Error()}
		return sc
	}
	defer sinkConn.Close()

	sinkDone := make(chan struct{})
	go func() {
		defer close(sinkDone)
		buf := make([]byte, 2048)
		for {
			if _, err := sinkConn.Read(buf); err != nil {
				return
			}
		}
	}()

	sampleOpusFrame := make([]byte, 60)
	sampleOpusFrame[0] = 0x78
	for i := 1; i < len(sampleOpusFrame); i++ {
		sampleOpusFrame[i] = byte(i * 17)
	}

	logger := newBenchLogger(opts.Verbose)
	targetAddr := sinkConn.LocalAddr().(*net.UDPAddr)

	var (
		framesSent   atomic.Int64
		bytesSent    atomic.Int64
		writeErrs    atomic.Int64
		jitterOver5  atomic.Int64
		jitterOver20 atomic.Int64
		jitterMu     sync.Mutex
		jitterMs     = make([]float64, 0, min(vcCount*int(dur.Seconds())*5, 100000))
	)
	const maxJitterSamples = 100000

	type activeSession struct {
		sender voice.AudioSender
		udp    *benchVoiceUDPConn
		dave   godave.Session
		prov   *loopingOpusProvider
	}

	sessions := make([]*activeSession, 0, vcCount)
	daveMaxProto := 0
	for i := 0; i < vcCount; i++ {
		rawUDP, err := net.DialUDP("udp4", nil, targetAddr)
		if err != nil {
			sc.Errors++
			continue
		}
		var key [chacha20poly1305.KeySize]byte
		_, _ = rand.Read(key[:])
		aead, err := chacha20poly1305.NewX(key[:])
		if err != nil {
			_ = rawUDP.Close()
			sc.Errors++
			continue
		}
		daveSess := bot.NewBenchDAVESession(logger, godave.UserID(fmt.Sprintf("%d", 100000+i)))
		if ver := daveSess.MaxSupportedProtocolVersion(); ver > daveMaxProto {
			daveMaxProto = ver
		}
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
			recordJitter: func(absJitterMs float64) {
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
			},
			framesSent: &framesSent,
			bytesSent:  &bytesSent,
			writeErrs:  &writeErrs,
		}
		vcConn := &benchVoiceConn{
			guildID: snowflake.ID(10000 + i),
			udp:     udpWrap,
			dave:    daveSess,
			gw:      &benchVoiceGateway{ssrc: uint32(1000 + i), daveProto: gwProto},
		}
		prov := &loopingOpusProvider{frame: sampleOpusFrame}
		sender := speech.NewVoiceAudioSender(logger, prov, vcConn)
		sessions = append(sessions, &activeSession{
			sender: sender,
			udp:    udpWrap,
			dave:   daveSess,
			prov:   prov,
		})
	}

	runtime.GC()
	debug.FreeOSMemory()

	for _, s := range sessions {
		s.sender.Open()
	}
	time.Sleep(200 * time.Millisecond)
	framesSent.Store(0)
	bytesSent.Store(0)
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
		deltaMem := max(activeMem-baseMemMiB, 0)
		memPer100 = deltaMem * scale
		kbpsPerVC = (float64(totalBytes) * 8.0 / 1000.0) / max(wallSec*float64(len(sessions)), 1e-6)
	}
	if totalFrames > 0 {
		over5Pct = (float64(jitterOver5.Load()) / float64(totalFrames)) * 100.0
		over20Pct = (float64(jitterOver20.Load()) / float64(totalFrames)) * 100.0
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
	framesSent         *atomic.Int64
	bytesSent          *atomic.Int64
	writeErrs          *atomic.Int64
}

func (u *benchVoiceUDPConn) Write(p []byte) (int, error) {
	now := time.Now()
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
