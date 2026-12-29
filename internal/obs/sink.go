package obs

import (
	"context"
	"errors"
	"io"
	"log/slog"

	"github.com/liria24/voicett/internal/session"
	"github.com/liria24/voicett/internal/speech"
)

const (
	// DefaultWebCodecsBatchFrames groups 4 x 20ms (80ms) raw Opus packets per WebSocket binary frame
	// to reduce WS framing overhead while keeping progressive streaming TTFA low.
	DefaultWebCodecsBatchFrames = 4
)

// OBSSink adapts an OBSHub session to the platform-agnostic session.AudioSink port.
// Browser GainNode applies volume_percent client-side, so NeedsServerVolumeRescale always returns false.
type OBSSink struct {
	hub         *Hub
	sessionID   string
	batchFrames int
}

// NewOBSSink constructs an AudioSink backed by hub for sessionID.
func NewOBSSink(hub *Hub, sessionID string) *OBSSink {
	return &OBSSink{
		hub:         hub,
		sessionID:   sessionID,
		batchFrames: DefaultWebCodecsBatchFrames,
	}
}

// Kind identifies this AudioSink as OBS Browser Source WebSocket delivery.
func (s *OBSSink) Kind() string { return "obs_ws" }

// NeedsServerVolumeRescale returns false because the OBS overlay applies GainNode client-side
// at zero server CPU, allowing canonical vol100 Opus cache hits.
func (s *OBSSink) NeedsServerVolumeRescale() bool { return false }

// ActiveClientCount returns the number of currently authenticated OBS clients for this session.
func (s *OBSSink) ActiveClientCount() int {
	if s == nil || s.hub == nil {
		return 0
	}
	return s.hub.ClientCount(s.sessionID)
}

// CancelCurrent broadcasts a cancel_utterance frame to all connected OBS tabs immediately.
func (s *OBSSink) CancelCurrent(utteranceSeq uint64) {
	if s == nil || s.hub == nil {
		return
	}
	s.hub.BroadcastJSON(s.sessionID, ServerCancelUtteranceMessage{
		Type: "cancel_utterance",
		Seq:  utteranceSeq,
	})
}

// Close disconnects all connected OBS tabs for this session.
func (s *OBSSink) Close(_ context.Context) error {
	if s == nil || s.hub == nil {
		return nil
	}
	s.hub.DisconnectSession(s.sessionID, CloseCodeSessionClosed, "session closed")
	return nil
}

// PlayStream streams canonical Opus frames to the elected Single-Audible-Leader:
//   - WebCodecs leader: progressive batched raw Opus frames (kind=0x01, 4 frames / 80ms per WS frame)
//   - Fallback leader: whole-utterance RFC 7845 Ogg Opus blob (kind=0x02) avoiding decodeAudioData click noise
//
// Non-leader tabs receive utterance_start (caption_only) and utterance_end without binary audio.
// Any abnormal exit (error, empty stream, or mid-utterance leader disconnect) broadcasts cancel_utterance
// so caption overlays never get stranded.
func (s *OBSSink) PlayStream(ctx context.Context, meta session.UtteranceMeta, stream speech.OpusStream) error {
	if s == nil || s.hub == nil || stream == nil {
		return nil
	}
	startMsg := ServerUtteranceStartMessage{
		Type:            "utterance_start",
		Seq:             meta.UtteranceSeq,
		SourceMsgID:     meta.SourceMessageID,
		VolumePct:       speech.NormalizeVolumePercent(meta.VolumePercent),
		SampleRate:      OpusOutputSampleRate,
		InputSampleRate: OpusInputSampleRate,
		Caption:         meta.CaptionText,
		Author:          meta.CaptionAuthor,
		CreditLabel:     meta.CreditLabel,
	}
	leaderID, leaderWebCodecs, hasLeader := s.hub.BroadcastUtteranceStart(s.sessionID, startMsg)
	if !hasLeader {
		return nil
	}

	completed := false
	defer func() {
		if !completed {
			s.CancelCurrent(meta.UtteranceSeq)
		}
	}()

	var err error
	if leaderWebCodecs {
		completed, err = s.playWebCodecs(ctx, meta.UtteranceSeq, leaderID, stream)
	} else {
		completed, err = s.playOggFallback(ctx, meta.UtteranceSeq, leaderID, stream)
	}
	return err
}

func (s *OBSSink) playWebCodecs(ctx context.Context, seq, leaderID uint64, stream speech.OpusStream) (bool, error) {
	batchCap := s.batchFrames
	if batchCap <= 0 {
		batchCap = DefaultWebCodecsBatchFrames
	}
	batch := make([][]byte, 0, batchCap)
	var (
		totalFrames   int
		batchFirstSeq uint32
	)

	flush := func() bool {
		if len(batch) == 0 {
			return true
		}
		frameBytes, err := EncodeRawOpusBatchFrame(seq, batchFirstSeq, batch)
		batch = batch[:0]
		if err != nil {
			return false
		}
		return s.hub.SendBinaryToLeader(ctx, s.sessionID, leaderID, frameBytes)
	}

	for {
		pkt, err := session.ReadNextOpusFrame(ctx, stream, totalFrames)
		if errors.Is(err, io.EOF) {
			if totalFrames == 0 || !flush() {
				return false, nil
			}
			s.hub.BroadcastJSON(s.sessionID, ServerUtteranceEndMessage{
				Type:        "utterance_end",
				Seq:         seq,
				TotalFrames: totalFrames,
			})
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if len(batch) == 0 {
			batchFirstSeq = uint32(totalFrames)
		}
		batch = append(batch, pkt)
		totalFrames++
		if len(batch) >= batchCap {
			if !flush() {
				// Audible leader disconnected mid-utterance; defer emits cancel_utterance.
				return false, nil
			}
		}
	}
}

func (s *OBSSink) playOggFallback(ctx context.Context, seq, leaderID uint64, stream speech.OpusStream) (bool, error) {
	frames := make([][]byte, 0, 64)
	truncated := false
	for {
		pkt, err := session.ReadNextOpusFrame(ctx, stream, len(frames))
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return false, err
		}
		if len(frames) < MaxOggOpusUtteranceFrames {
			frames = append(frames, pkt)
		} else if !truncated {
			truncated = true
			if s.hub != nil && s.hub.logger != nil {
				s.hub.logger.Warn("ogg fallback utterance truncated at max frame cap",
					slog.String("session_id", s.sessionID),
					slog.Uint64("utterance_seq", seq),
					slog.Int("max_frames", MaxOggOpusUtteranceFrames),
				)
			}
		}
	}
	if len(frames) == 0 {
		return false, nil
	}
	oggBlob, err := MuxOggOpus(frames)
	if err != nil {
		return false, err
	}
	wire, err := EncodeOggOpusUtteranceFrame(seq, uint32(len(frames)), oggBlob)
	if err != nil {
		return false, err
	}
	if !s.hub.SendBinaryToLeader(ctx, s.sessionID, leaderID, wire) {
		return false, nil
	}
	s.hub.BroadcastJSON(s.sessionID, ServerUtteranceEndMessage{
		Type:        "utterance_end",
		Seq:         seq,
		TotalFrames: len(frames),
	})
	return true, nil
}

var _ session.AudioSink = (*OBSSink)(nil)
