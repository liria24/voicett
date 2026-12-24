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

// NewVoiceAudioSender returns a race-free, reconnect-tolerant voice.AudioSender that:
//   - initializes its cancel func before Open() and guards Close() with sync.Once
//   - uses a monotonic 20ms ticker while speaking and parks at 0 Hz (0 CGO calls) when silent
//   - matches wrapped io.EOF via errors.Is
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
	pendingRetried    bool
	sentSpeakingStart bool
	sentSpeakingStop  bool
}

func (s *resilientAudioSender) Open() {
	s.openOnce.Do(func() {
		go s.run()
	})
}

func (s *resilientAudioSender) run() {
	wp, wakeable := s.opusProvider.(wakeableOpusProvider)
	if !wakeable {
		ticker := time.NewTicker(voice.OpusFrameSizeMs * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-ticker.C:
				s.send(nil)
			}
		}
	}

	closedCh := wp.Closed()
	for {
		if s.ctx.Err() != nil {
			return
		}
		select {
		case <-closedCh:
			return
		default:
		}
		ticker := time.NewTicker(voice.OpusFrameSizeMs * time.Millisecond)
		for {
			if s.send(wp) {
				ticker.Stop()
				break
			}
			select {
			case <-s.ctx.Done():
				ticker.Stop()
				return
			case <-closedCh:
				ticker.Stop()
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

// isVoiceConnReady reports whether conn has established both its UDP transport and DAVE
// encryption state (or confirmed DAVE protocol version 0 passthrough) so frame 0 can be
// transmitted without being dropped or leaked unencrypted.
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

// send processes one 20ms tick and reports true only when completely idle and safe to park.
func (s *resilientAudioSender) send(wp wakeableOpusProvider) bool {
	if s.opusProvider == nil || s.conn == nil {
		return false
	}

	// Fast idle exit before invoking dave.Ready() (which performs 2 CGO transitions into libdave).
	if wp != nil && len(s.pendingFrame) == 0 && s.silentFrames == 0 && !s.sentSpeakingStart && !wp.HasUtterance() {
		return true
	}

	if !isVoiceConnReady(s.conn) {
		return false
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
			return false
		}
		s.pendingRetried = false
	}

	if len(opus) == 0 {
		if s.silentFrames > 0 {
			if _, err := udp.Write(voice.SilenceAudioFrame); err != nil {
				s.handleErr(err)
				return false
			}
			s.silentFrames--
			return false
		}
		if s.sentSpeakingStart && !s.sentSpeakingStop {
			ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
			err := s.conn.SetSpeaking(ctx, voice.SpeakingFlagNone)
			cancel()
			if err != nil {
				s.handleErr(err)
				return false
			}
			s.sentSpeakingStop = true
			s.sentSpeakingStart = false
		}
		if obs, ok := s.opusProvider.(silenceFlushObserver); ok {
			obs.NotifySilenceFlushed()
		}
		return wp != nil && len(s.pendingFrame) == 0 && s.silentFrames == 0 && !s.sentSpeakingStart && !wp.HasUtterance()
	}

	if !s.sentSpeakingStart {
		ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
		err := s.conn.SetSpeaking(ctx, voice.SpeakingFlagMicrophone)
		cancel()
		if err != nil {
			// Retain the frame so brief reconnects do not clip the start of speech.
			s.pendingFrame = opus
			s.handleErr(err)
			return false
		}
		s.sentSpeakingStart = true
		s.sentSpeakingStop = false
		s.silentFrames = 5
	}

	if _, err := udp.Write(opus); err != nil {
		// Stash frame once on transient reconnect/socket errors so a 20ms speech frame is not dropped.
		if isTransientVoiceErr(err) && !s.pendingRetried {
			s.pendingFrame = opus
			s.pendingRetried = true
		}
		s.handleErr(err)
		return false
	}
	s.silentFrames = 5
	if fromPending {
		s.pendingRetried = false
	}
	return false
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
