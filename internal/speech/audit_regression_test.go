package speech

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave"
	"github.com/disgoorg/snowflake/v2"
	"github.com/gorilla/websocket"
	"github.com/liria24/voicett/internal/store"
)

func TestPipe01LeaveDuringReattachWindowsSendsOpcode4(t *testing.T) {
	t.Parallel()
	// Leave racing in Attempt 1 -> Attempt 2 window (conn == nil, awaitingHandoff == false)
	// must still send Opcode 4 Leave so the bot is never stranded in VC.
	p := NewPipeline(callbackSynth{fn: func(_ context.Context, _ SynthesisRequest) ([]byte, bool, error) {
		return makeDummyOpusLE32(1), false, nil
	}}, nil)
	p.directAttachTimeout = 500 * time.Millisecond
	p.sameChannelOpenTimeout = 500 * time.Millisecond

	attempt1Started := make(chan struct{})
	attempt1Failed := make(chan struct{})
	var createCount atomic.Int32
	var connsMu sync.Mutex
	var allConns []*handoffFakeVoiceConn

	mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn {
		n := createCount.Add(1)
		var c *handoffFakeVoiceConn
		c = &handoffFakeVoiceConn{
			gw:   &handoffRecordingGateway{},
			udp:  &handoffRecordingUDP{},
			dave: &handoffRecordingDave{},
		}
		if n == 1 {
			c.onServerUpd = func(gateway.EventVoiceServerUpdate) {
				close(attempt1Started)
				go func() {
					// Fail Attempt 1 transiently (local close -> conn becomes nil while awaitingHandoff is already false).
					p.notifyHandoffProbe(c, errors.New("transient direct attach timeout"))
					close(attempt1Failed)
				}()
			}
		} else {
			// Slow Attempt 2 Open so Leave races right inside or right before Attempt 2.
			c.onOpen = func(ctx context.Context, _ snowflake.ID) error {
				<-ctx.Done()
				return ctx.Err()
			}
		}
		connsMu.Lock()
		allConns = append(allConns, c)
		connsMu.Unlock()
		return c
	}}
	p.SetVoiceManager(mgr, snowflake.ID(999))

	guildID := snowflake.ID(501)
	p.RestoreHandoffSessions([]HandoffSessionState{{
		GuildID:        guildID,
		VoiceChannelID: 601,
		TextChannelID:  701,
		VoiceSessionID: "vs-1",
		VoiceEndpoint:  "ep.example:443",
		VoiceToken:     "tok-1",
		VCMemberIDs:    []snowflake.ID{42},
	}})

	reattachDone := make(chan struct{})
	go func() {
		defer close(reattachDone)
		_, _ = p.ReattachHandoffVoice(context.Background(), guildID)
	}()

	<-attempt1Started
	<-attempt1Failed
	// Immediately leave while transitioning from Attempt 1 -> Attempt 2!
	p.Leave(context.Background(), guildID)
	<-reattachDone

	waitUntil(t, 2*time.Second, "Opcode 4 Leave sent across handoff race window", func() bool {
		connsMu.Lock()
		defer connsMu.Unlock()
		totalCloses := int32(0)
		for _, c := range allConns {
			totalCloses += c.closeCalls.Load()
		}
		return totalCloses >= 1
	})

	// Verify guildConnMu cleaned up once session ended and goroutines finished (PIPE-23).
	waitUntil(t, 2*time.Second, "guildConnMu entry cleaned up", func() bool {
		p.mu.RLock()
		_, exists := p.guildConnMu[guildID]
		p.mu.RUnlock()
		return !exists
	})
}

func TestPipe02WrappedCloseNilErrNotifiesFailure(t *testing.T) {
	t.Parallel()
	p := NewPipeline(callbackSynth{fn: func(_ context.Context, _ SynthesisRequest) ([]byte, bool, error) {
		return makeDummyOpusLE32(1), false, nil
	}}, nil)

	var capturedClose voice.CloseHandlerFunc
	baseGW := func(_ godave.Session, _ voice.EventHandlerFunc, closeHandlerFunc voice.CloseHandlerFunc, _ ...voice.GatewayConfigOpt) voice.Gateway {
		capturedClose = closeHandlerFunc
		return &handoffRecordingGateway{}
	}

	connFactory := newRecoveringConnCreateFuncWithGateway(p, baseGW)
	conn := connFactory(1, 2, func(context.Context, snowflake.ID, *snowflake.ID, bool, bool) error { return nil }, func() {})
	probeCh := p.registerHandoffProbe(conn)
	defer p.unregisterHandoffProbe(conn)

	if capturedClose == nil {
		t.Fatal("expected wrappedClose handler registered")
	}
	// Simulate nil-err close before OpcodeSessionDescription.
	capturedClose(nil, nil)

	select {
	case err := <-probeCh:
		if err == nil {
			t.Fatal("expected non-nil probe error when voice gateway closes with err == nil")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for probe notification")
	}
}

func TestPipe03DrainingPreventsAsyncOpcode4AndClearsVoiceToken(t *testing.T) {
	t.Parallel()
	p := NewPipeline(callbackSynth{fn: func(_ context.Context, _ SynthesisRequest) ([]byte, bool, error) {
		return makeDummyOpusLE32(1), false, nil
	}}, nil)
	p.recoverBackoffs = []time.Duration{80 * time.Millisecond}
	p.disconnectAckWait = 10 * time.Millisecond

	oldConn := &handoffFakeVoiceConn{
		gw:   &handoffRecordingGateway{},
		udp:  &handoffRecordingUDP{},
		dave: &handoffRecordingDave{},
	}
	var openCount atomic.Int32
	mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn {
		if openCount.Add(1) == 1 {
			return oldConn
		}
		return &handoffFakeVoiceConn{
			onOpen: func(context.Context, snowflake.ID) error {
				t.Errorf("unexpected Opcode 4 Join during drain")
				return nil
			},
		}
	}}
	p.SetVoiceManager(mgr, snowflake.ID(999))

	guildID := snowflake.ID(503)
	ready := make(chan error, 1)
	if err := p.Join(context.Background(), guildID, 603, 703, map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err }); err != nil {
		t.Fatal(err)
	}
	<-ready

	p.mu.Lock()
	p.sessions[guildID].voiceToken = "stale-tok"
	p.mu.Unlock()

	// Trigger recovery on 4006 -> sends Opcode 4 Leave on oldConn, then waits 80ms backoff.
	if !p.RecoverVoiceConn(guildID, oldConn, &websocket.CloseError{Code: 4006, Text: "invalid"}) {
		t.Fatal("expected RecoverVoiceConn to claim recovery")
	}
	waitUntil(t, time.Second, "oldConn closed with Opcode 4 Leave", func() bool {
		return oldConn.closeCalls.Load() == 1
	})

	// Enter drain while recovery is in its backoff sleep!
	p.BeginDrain()
	time.Sleep(120 * time.Millisecond)

	// No second conn.Open must have occurred, and voiceToken must have been cleared after Opcode 4 Leave.
	if openCount.Load() != 1 {
		t.Fatalf("expected no recovery conn created after BeginDrain, got %d", openCount.Load())
	}
	snaps := p.SnapshotForHandoff()
	if len(snaps) != 1 || snaps[0].VoiceToken != "" {
		t.Fatalf("expected VoiceToken cleared after Opcode 4 Leave + drain, got %+v", snaps)
	}
	p.ShutdownForHandoff(context.Background())
}

func TestPipe04CallerCancelBeforeAttempt3CleansUpOrphanedSession(t *testing.T) {
	t.Parallel()
	p := NewPipeline(callbackSynth{fn: func(_ context.Context, _ SynthesisRequest) ([]byte, bool, error) {
		return makeDummyOpusLE32(1), false, nil
	}}, nil)
	p.directAttachTimeout = 500 * time.Millisecond
	p.sameChannelOpenTimeout = 500 * time.Millisecond
	p.switchAckWait = 40 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var createCount atomic.Int32
	mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn {
		var c *handoffFakeVoiceConn
		c = &handoffFakeVoiceConn{
			gw:   &handoffRecordingGateway{},
			udp:  &handoffRecordingUDP{},
			dave: &handoffRecordingDave{},
		}
		if createCount.Add(1) == 1 {
			c.onServerUpd = func(gateway.EventVoiceServerUpdate) {
				go func(conn *handoffFakeVoiceConn) {
					// Send 4006 first so Attempt 1 enters closeConnAndWaitDisconnectAck (skipSameChannel=true),
					// then cancel caller ctx deterministically before Attempt 3 checks ctx.Err() != nil.
					p.notifyHandoffProbe(conn, &websocket.CloseError{Code: 4006, Text: "invalid"})
					for conn.closeCalls.Load() == 0 {
						time.Sleep(time.Millisecond)
					}
					cancel()
				}(c)
			}
		}
		return c
	}}
	p.SetVoiceManager(mgr, snowflake.ID(999))

	guildID := snowflake.ID(504)
	p.RestoreHandoffSessions([]HandoffSessionState{{
		GuildID:        guildID,
		VoiceChannelID: 604,
		TextChannelID:  704,
		VoiceSessionID: "vs-4",
		VoiceEndpoint:  "ep.example:443",
		VoiceToken:     "tok-4",
		VCMemberIDs:    []snowflake.ID{42},
	}})

	seamless, err := p.ReattachHandoffVoice(ctx, guildID)
	if seamless || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected (false, context.Canceled), got (%v, %v)", seamless, err)
	}
	if _, _, ok := p.MonitoredChannels(guildID); ok {
		t.Fatal("expected orphaned session cleaned up when caller ctx cancelled before Attempt 3")
	}
}

func TestPipe10DictZeroWidthRegexAndTrimSpaceConsistency(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{`\b`, `a|\b`, `\B`, `^`, `$`, `(?m)^`, `a*`} {
		if err := ValidateDictPattern(bad, true); !errors.Is(err, ErrInvalidRegex) {
			t.Fatalf("ValidateDictPattern(%q, true) = %v, want ErrInvalidRegex", bad, err)
		}
	}
	// TrimSpace alignment: 128 chars surrounded by spaces must pass both ValidateDictPattern and ValidateAndCompileDictEntry.
	padded := "  " + strings.Repeat("あ", MaxDictPatternRunes) + "  "
	if err := ValidateDictPattern(padded, false); err != nil {
		t.Fatalf("expected ValidateDictPattern to trim before length check, got %v", err)
	}
	rule, err := ValidateAndCompileDictEntry(store.DictEntry{Pattern: padded, Replacement: "よみ"})
	if err != nil || rule.Pattern != strings.Repeat("あ", MaxDictPatternRunes) {
		t.Fatalf("ValidateAndCompileDictEntry mismatch: rule=%+v err=%v", rule, err)
	}

	// PIPE-15 & PIPE-20: >2001 matches with optional empty capture group must still replace tail cleanly.
	longInput := strings.Repeat("x", MaxDictResultRunes+50) + "Y"
	reRule, err := ValidateAndCompileDictEntry(store.DictEntry{Pattern: `(Y)|x`, Replacement: `$1`, IsRegex: true})
	if err != nil {
		t.Fatalf("compile optional capture rule: %v", err)
	}
	if got := ApplyDictRules(longInput, []DictRule{reRule}); got != "Y" {
		t.Fatalf("expected >2001 empty-capture matches to still replace tail to 'Y', got %q (len=%d)", got, len(got))
	}
}

func TestPipe13ScalePCM16LENaNInfAndHugeGain(t *testing.T) {
	t.Parallel()
	makePCM := func(v int16) []byte {
		b := make([]byte, 2)
		binary.LittleEndian.PutUint16(b, uint16(v))
		return b
	}
	readSample := func(b []byte) int16 {
		return int16(binary.LittleEndian.Uint16(b))
	}

	for _, g := range []float64{math.NaN(), math.Inf(-1), -1.0, 0.0} {
		pcm := makePCM(10000)
		ScalePCM16LEInPlace(pcm, g)
		if s := readSample(pcm); s != 0 {
			t.Fatalf("ScalePCM16LEInPlace(gain=%v) = %d, want 0", g, s)
		}
	}
	for _, g := range []float64{math.Inf(1), 1e30} {
		pcm := makePCM(10000)
		ScalePCM16LEInPlace(pcm, g)
		if s := readSample(pcm); s != math.MaxInt16 {
			t.Fatalf("ScalePCM16LEInPlace(gain=%v) = %d, want MaxInt16", g, s)
		}
	}
}

func TestPipe14ParallelShutdown(t *testing.T) {
	p := NewPipeline(callbackSynth{fn: func(_ context.Context, _ SynthesisRequest) ([]byte, bool, error) {
		return makeDummyOpusLE32(1), false, nil
	}}, nil)

	var inClose atomic.Int32
	var maxConcurrent atomic.Int32
	mgr := &handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn {
		return &slowCloseConn{
			delay: 80 * time.Millisecond,
			onClose: func() {
				cur := inClose.Add(1)
				for {
					prev := maxConcurrent.Load()
					if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(80 * time.Millisecond)
				inClose.Add(-1)
			},
		}
	}}
	p.SetVoiceManager(mgr, snowflake.ID(999))

	for i := 1; i <= 4; i++ {
		ready := make(chan error, 1)
		_ = p.Join(context.Background(), snowflake.ID(800+i), snowflake.ID(900+i), snowflake.ID(1000+i), map[snowflake.ID]struct{}{42: {}}, func(err error) { ready <- err })
		<-ready
	}

	start := time.Now()
	p.Shutdown(context.Background())
	if elapsed := time.Since(start); elapsed >= 280*time.Millisecond {
		t.Fatalf("expected parallel Shutdown of 4x80ms conns (<280ms), took %s", elapsed)
	}
	if maxConcurrent.Load() < 2 {
		t.Fatalf("expected concurrent close calls during Shutdown, maxConcurrent=%d", maxConcurrent.Load())
	}
}

type slowCloseConn struct {
	handoffFakeVoiceConn
	delay   time.Duration
	onClose func()
}

func (c *slowCloseConn) Close(_ context.Context) {
	if c.onClose != nil {
		c.onClose()
	}
}

func TestPipe15ChunkerURLAndMathAsterisks(t *testing.T) {
	t.Parallel()
	// URL must NOT swallow trailing Japanese text.
	gotURL := SanitizeDiscordText("https://example.comです")
	if gotURL != "URL省略 です" {
		t.Fatalf("SanitizeDiscordText trailing Japanese after URL = %q, want %q", gotURL, "URL省略 です")
	}

	// Math expressions like 2*3*4 must NOT lose asterisks, while *italic* still strips asterisks.
	if gotMath := SanitizeDiscordText("答えは 2*3*4 です"); gotMath != "答えは 2*3*4 です" {
		t.Fatalf("SanitizeDiscordText math = %q, want preserved asterisks", gotMath)
	}
	if gotSpaced := SanitizeDiscordText("2 * 3 * 4"); gotSpaced != "2 * 3 * 4" {
		t.Fatalf("SanitizeDiscordText spaced math = %q, want preserved asterisks", gotSpaced)
	}
	if gotItalic := SanitizeDiscordText("これは*強調*です"); gotItalic != "これは強調です" {
		t.Fatalf("SanitizeDiscordText italic = %q, want %q", gotItalic, "これは強調です")
	}
}

func TestPipe16AwaitingHandoffMoveClearsOldVCMembers(t *testing.T) {
	t.Parallel()
	p := NewPipeline(callbackSynth{fn: func(_ context.Context, _ SynthesisRequest) ([]byte, bool, error) {
		return makeDummyOpusLE32(1), false, nil
	}}, nil)
	p.SetVoiceManager(&handoffVoiceMgr{factory: func(snowflake.ID) voice.Conn { return &handoffFakeVoiceConn{} }}, snowflake.ID(999))

	p.RestoreHandoffSessions([]HandoffSessionState{{
		GuildID:        155,
		VoiceChannelID: 255,
		TextChannelID:  355,
		VCMemberIDs:    []snowflake.ID{42, 43},
	}})

	newVC := snowflake.ID(256)
	p.HandleVoiceStateUpdate(discord.VoiceState{GuildID: 155, UserID: 999, ChannelID: &newVC}, true)

	p.mu.RLock()
	_, oldStillPresent := p.sessions[155].vcMembers[255]
	p.mu.RUnlock()
	if oldStillPresent {
		t.Fatal("expected stale vcMembers[oldVC] deleted on forced move while awaitingHandoff")
	}
	p.ShutdownForHandoff(context.Background())
}

func TestPipe23DictCacheBoundedLRU(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	cache := NewDictCache(st, nil)
	cache.maxCap = 3
	for _, gid := range []string{"g1", "g2", "g3", "g4"} {
		_, err := cache.GetEntries(ctx, gid)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	cache.mu.RLock()
	n := len(cache.rules)
	_, hasOldest := cache.rules["g1"]
	cache.mu.RUnlock()
	if n != 3 || hasOldest {
		t.Fatalf("expected DictCache bounded to maxCap=3 with oldest 'g1' evicted, len=%d hasG1=%v", n, hasOldest)
	}
}
