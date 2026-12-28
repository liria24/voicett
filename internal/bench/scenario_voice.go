package bench

import (
	"context"
	"crypto/rand"
	"encoding/binary"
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

// RunVoiceFanout benchmarks N concurrent speaking voice sessions using production
// NewVoiceAudioSender (20ms 50Hz pacing), real DAVE sessions (libdave CGO when enabled),
// XChaCha20-Poly1305 transport encryption, and loopback UDP sockets (verifying B7 & B9).
func RunVoiceFanout(ctx context.Context, opts Options) (res ScenarioResult) {
	counts := opts.VoiceVCs
	if len(counts) == 0 {
		counts = []int{10, 50, 150}
	}
	dur := opts.Duration
	if dur <= 0 {
		dur = 10 * time.Second
	}

	res = ScenarioResult{
		Name: "voice-fanout",
		Params: map[string]any{
			"vc_counts":    counts,
			"duration_sec": dur.Seconds(),
		},
	}

	overall := StartResourceSampler(opts.SampleInterval)
	defer func() {
		res.Summary = overall.Stop()
	}()

	for _, n := range counts {
		if ctx.Err() != nil {
			break
		}
		sc := runVoiceFanoutSubcase(ctx, opts, n, dur)
		res.Subcases = append(res.Subcases, sc)
		res.Errors += sc.Errors
	}
	return res
}

func runVoiceFanoutSubcase(ctx context.Context, opts Options, vcCount int, dur time.Duration) SubcaseResult {
	sc := SubcaseResult{
		Name: fmt.Sprintf("speaking_%dvcs", vcCount),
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

	// Open one loopback UDP sink and drain incoming packets so kernel recv buffers never stall writes.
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

	// Deterministic 60-byte Opus payload matching 24kbps VOIP mono 20ms frames.
	sampleOpusFrame := make([]byte, 60)
	sampleOpusFrame[0] = 0x78 // valid Opus TOC byte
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

		// If the session is a real libdave session without a live MLS epoch, Ready() may return false.
		// Gate AudioSender with protocol version 0 when unready so 50Hz transmission stays active,
		// while explicitly exercising dave.Ready() + dave.Encrypt() CGO transitions inside Write().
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

	// Start all senders slightly staggered over 20ms so timers mirror realistic desynchronized VCs.
	for _, s := range sessions {
		s.sender.Open()
	}
	// Let all senders settle into steady 50Hz speaking state before sampling.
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

func (p *loopingOpusProvider) Close() {
	p.closed.Store(true)
}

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
		// Mirror resilientAudioSender's per-tick dave.Ready() CGO transition.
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

	// Build 12-byte RTP header + AEAD_XChaCha20_Poly1305_RTPSize transport packet (matching Discord voice).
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
