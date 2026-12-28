package speech

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/voice"
)

const (
	voiceFrameInterval         = voice.OpusFrameSizeMs * time.Millisecond
	setSpeakingRebaseThreshold = 5 * time.Millisecond
	pacerRebaseGapThreshold    = 3 * voiceFrameInterval // 60ms: rebase only on real stalls, not shared-host jitter
	maxTransientFrameRetries   = 25                     // ~500 ms across brief UDP/socket hiccups
	senderJitterWarnGapMs      = 45
)

// NewVoiceAudioSender returns a race-free, reconnect-tolerant voice.AudioSender that:
//   - initializes its cancel func before Open() and guards Close() with sync.Once
//   - uses a monotonic 20ms ticker while speaking (rebasing via ticker.Reset only after
//     slow SetSpeaking >=5ms, reconnect/error, or >=60ms stall events to avoid timer churn
//     and timer-wheel desynchronization) and parks at 0 Hz (0 CGO calls) when silent
//   - matches wrapped io.EOF via errors.Is
//   - verifies Voice Gateway StatusReady before consuming frames or invoking DAVE CGO
//   - only flips speaking state after SetSpeaking succeeds
//   - stays alive across transient ErrShardNotReady / ErrGatewayNotConnected / net.ErrClosed
//     so brief voice gateway resumes never permanently kill TTS playback.
func NewVoiceAudioSender(logger *slog.Logger, opusProvider voice.OpusFrameProvider, conn voice.Conn) voice.AudioSender {
	if logger == nil {
		logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &resilientAudioSender{
		logger:       logger.With(slog.String("component", "voice-audio-sender")),
		ctx:          ctx,
		cancel:       cancel,
		opusProvider: opusProvider,
		conn:         conn,
		silentFrames: 5,
	}
}

type resilientAudioSender struct {
	logger       *slog.Logger
	ctx          context.Context
	cancel       context.CancelFunc
	opusProvider voice.OpusFrameProvider
	conn         voice.Conn

	openOnce  sync.Once
	closeOnce sync.Once

	silentFrames      int
	pendingFrame      []byte
	pendingRetryCount int
	sentSpeakingStart bool
	sentSpeakingStop  bool

	lastSpeechSentAt    time.Time
	utteranceLateTicks  int
	utteranceMaxGapMs   int64
	utteranceUDPRetries int
	utteranceUDPDrops   int
}

func (s *resilientAudioSender) Open() {
	s.openOnce.Do(func() {
		go s.run()
	})
}

func (s *resilientAudioSender) run() {
	wp, wakeable := s.opusProvider.(wakeableOpusProvider)
	if !wakeable {
		ticker := time.NewTicker(voiceFrameInterval)
		defer ticker.Stop()
		for {
			select {
			case <-s.ctx.Done():
				s.flushUtteranceTelemetry()
				return
			case <-ticker.C:
				if _, resetPacer := s.send(nil); resetPacer {
					ticker.Reset(voiceFrameInterval)
				}
			}
		}
	}

	closedCh := wp.Closed()
	ticker := time.NewTicker(voiceFrameInterval)
	ticker.Stop()
	defer ticker.Stop()

	for {
		if s.ctx.Err() != nil {
			s.flushUtteranceTelemetry()
			return
		}
		select {
		case <-closedCh:
			s.flushUtteranceTelemetry()
			return
		default:
		}

		ticker.Reset(voiceFrameInterval)
		for {
			park, resetPacer := s.send(wp)
			if park {
				ticker.Stop()
				break
			}
			if resetPacer {
				ticker.Reset(voiceFrameInterval)
			}
			select {
			case <-s.ctx.Done():
				s.flushUtteranceTelemetry()
				return
			case <-closedCh:
				s.flushUtteranceTelemetry()
				return
			case <-ticker.C:
			}
		}

		// Park at 0 Hz / 0 CGO calls until the next utterance arrives or the sender/provider closes.
		// Never drain wakeCh before blocking so a concurrent SetUtterance cannot be lost.
		if wp.HasUtterance() {
			continue
		}
		select {
		case <-s.ctx.Done():
			return
		case <-closedCh:
			return
		case <-wp.Wake():
		}
	}
}

// isVoiceConnReady reports whether conn has an active Ready voice gateway, UDP transport,
// and DAVE encryption state (or confirmed DAVE protocol version 0 passthrough) so frame 0
// can be transmitted without being dropped or leaked unencrypted.
func isVoiceConnReady(conn voice.Conn) bool {
	if conn == nil {
		return false
	}
	udp := conn.UDP()
	if udp == nil {
		return false
	}
	dave := conn.DAVE()
	if dave == nil {
		return false
	}
	if gw := conn.Gateway(); gw != nil {
		if gw.Status() != voice.StatusReady {
			return false
		}
		switch gw.DaveProtocolVersion() {
		case -1:
			return false
		case 0:
			return true
		default:
			return dave.Ready()
		}
	}
	return dave.Ready()
}

func (s *resilientAudioSender) flushUtteranceTelemetry() {
	if s.utteranceLateTicks > 0 || s.utteranceUDPRetries > 0 || s.utteranceUDPDrops > 0 {
		s.logger.Warn("voice audio sender jitter/retry detected",
			slog.Int("late_ticks", s.utteranceLateTicks),
			slog.Int64("max_gap_ms", s.utteranceMaxGapMs),
			slog.Int("udp_retries", s.utteranceUDPRetries),
			slog.Int("udp_drops", s.utteranceUDPDrops),
		)
	}
	s.lastSpeechSentAt = time.Time{}
	s.utteranceLateTicks = 0
	s.utteranceMaxGapMs = 0
	s.utteranceUDPRetries = 0
	s.utteranceUDPDrops = 0
}

func (s *resilientAudioSender) canPark(wp wakeableOpusProvider) bool {
	return wp != nil && len(s.pendingFrame) == 0 && s.silentFrames == 0 && !s.sentSpeakingStart && !wp.HasUtterance()
}

func (s *resilientAudioSender) setSpeaking(flags voice.SpeakingFlags) (bool, error) {
	setStart := time.Now()
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	err := s.conn.SetSpeaking(ctx, flags)
	cancel()
	if err != nil {
		return false, err
	}
	return time.Since(setStart) >= setSpeakingRebaseThreshold, nil
}

func (s *resilientAudioSender) sendSilence(wp wakeableOpusProvider, udp voice.UDPConn) (bool, bool) {
	if s.silentFrames > 0 {
		if _, err := udp.Write(voice.SilenceAudioFrame); err != nil {
			if isTransientVoiceErr(err) {
				s.sentSpeakingStart = false
			}
			s.handleErr(err)
			return false, true
		}
		s.silentFrames--
		return false, false
	}
	resetPacer := false
	if s.sentSpeakingStart && !s.sentSpeakingStop {
		rebased, err := s.setSpeaking(voice.SpeakingFlagNone)
		if err != nil {
			s.handleErr(err)
			return false, true
		}
		resetPacer = rebased
		s.sentSpeakingStop = true
		s.sentSpeakingStart = false
	}
	s.flushUtteranceTelemetry()
	if obs, ok := s.opusProvider.(silenceFlushObserver); ok {
		obs.NotifySilenceFlushed()
	}
	return s.canPark(wp), resetPacer
}

// send processes one 20ms tick and reports (park, resetPacer).
// park is true only when completely idle and safe to enter the 0 Hz wait state.
// resetPacer is true only on abnormal events (slow SetSpeaking >=5ms, reconnect/error,
// or >=60ms stall) so steady-state 50Hz streaming never invokes ticker.Reset().
func (s *resilientAudioSender) send(wp wakeableOpusProvider) (bool, bool) {
	if s.opusProvider == nil || s.conn == nil {
		return false, false
	}

	// Fast idle exit before invoking gw.Status() or dave.Ready() (which performs 2 CGO transitions into libdave).
	if s.canPark(wp) {
		s.flushUtteranceTelemetry()
		return true, false
	}

	if !isVoiceConnReady(s.conn) {
		wasReady := s.sentSpeakingStart
		s.sentSpeakingStart = false
		s.sentSpeakingStop = false
		s.lastSpeechSentAt = time.Time{}
		return false, wasReady
	}
	udp := s.conn.UDP()

	var opus []byte
	fromPending := false
	if len(s.pendingFrame) > 0 {
		opus = s.pendingFrame
		s.pendingFrame = nil
		fromPending = true
	} else {
		var err error
		opus, err = s.opusProvider.ProvideOpusFrame()
		if err != nil && !errors.Is(err, io.EOF) {
			s.logger.Error("error while reading opus frame", slog.Any("err", err))
			return false, false
		}
		s.pendingRetryCount = 0
	}

	if len(opus) == 0 {
		return s.sendSilence(wp, udp)
	}

	resetPacer := false
	if !s.sentSpeakingStart {
		rebased, err := s.setSpeaking(voice.SpeakingFlagMicrophone)
		if err != nil {
			// Retain the frame so brief reconnects do not clip the start of speech.
			s.pendingFrame = opus
			s.handleErr(err)
			return false, true
		}
		resetPacer = rebased
		s.sentSpeakingStart = true
		s.sentSpeakingStop = false
		s.silentFrames = 5
		s.lastSpeechSentAt = time.Time{}
	}

	if _, err := udp.Write(opus); err != nil {
		// Retain frame across brief transient reconnect/socket errors so speech frames are not dropped.
		if isTransientVoiceErr(err) {
			s.sentSpeakingStart = false
			if s.pendingRetryCount < maxTransientFrameRetries {
				s.pendingFrame = opus
				s.pendingRetryCount++
				s.utteranceUDPRetries++
			} else {
				s.pendingRetryCount = 0
				s.utteranceUDPDrops++
				s.logger.Error("dropped voice frame after transient write retries exhausted", slog.Any("err", err))
			}
		} else {
			s.utteranceUDPDrops++
		}
		s.handleErr(err)
		return false, true
	}

	now := time.Now()
	if !s.lastSpeechSentAt.IsZero() {
		gap := now.Sub(s.lastSpeechSentAt)
		if gap >= pacerRebaseGapThreshold {
			resetPacer = true
		}
		if gapMs := gap.Milliseconds(); gapMs > senderJitterWarnGapMs {
			s.utteranceLateTicks++
			if gapMs > s.utteranceMaxGapMs {
				s.utteranceMaxGapMs = gapMs
			}
		}
	}
	s.lastSpeechSentAt = now
	s.silentFrames = 5
	if fromPending {
		s.pendingRetryCount = 0
	}
	return false, resetPacer
}

func isTransientVoiceErr(err error) bool {
	return errors.Is(err, context.Canceled) ||
		errors.Is(err, net.ErrClosed) ||
		errors.Is(err, voice.ErrGatewayNotConnected) ||
		errors.Is(err, discord.ErrShardNotReady)
}

func (s *resilientAudioSender) handleErr(err error) {
	if isTransientVoiceErr(err) {
		// Transient voice reconnect/resume errors must NOT permanently kill the sender or close opusProvider.
		return
	}
	s.logger.Error("failed to send voice audio", slog.Any("err", err))
}

func (s *resilientAudioSender) Close() {
	s.closeOnce.Do(func() {
		s.cancel()
		if s.opusProvider != nil {
			s.opusProvider.Close()
		}
	})
}
