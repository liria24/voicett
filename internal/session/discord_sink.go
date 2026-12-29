package session

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/speech"
)

// DiscordVoiceSink adapts a Discord guild session on *speech.Pipeline to the AudioSink port.
// Discord UDP has no client-side GainNode, so NeedsServerVolumeRescale always returns true.
type DiscordVoiceSink struct {
	pipeline *speech.Pipeline
	guildID  snowflake.ID
}

// NewDiscordVoiceSink constructs an AudioSink bound to guildID on pipeline.
func NewDiscordVoiceSink(pipeline *speech.Pipeline, guildID snowflake.ID) *DiscordVoiceSink {
	return &DiscordVoiceSink{
		pipeline: pipeline,
		guildID:  guildID,
	}
}

// Kind identifies this AudioSink as Discord Voice UDP/DAVE.
func (s *DiscordVoiceSink) Kind() string { return "discord_voice" }

// NeedsServerVolumeRescale returns true because Discord Voice UDP requires server-side Opus rescaling.
func (s *DiscordVoiceSink) NeedsServerVolumeRescale() bool { return true }

// ReadNextOpusFrame reads the next raw Opus packet from stream using TryNextFrame and WaitPrebuffer,
// returning io.EOF when the stream finishes cleanly.
func ReadNextOpusFrame(ctx context.Context, stream speech.OpusStream, readSoFar int) ([]byte, error) {
	if stream == nil {
		return nil, io.EOF
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		frame, ok, err := stream.TryNextFrame()
		if err != nil {
			return nil, err
		}
		if ok {
			return frame, nil
		}
		wErr := stream.WaitPrebuffer(ctx, readSoFar+1)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		frame2, ok2, err2 := stream.TryNextFrame()
		if err2 != nil {
			return nil, err2
		}
		if ok2 {
			return frame2, nil
		}
		if wErr != nil {
			return nil, wErr
		}
		// flightStreamReader may clamp WaitPrebuffer to an internal prebufferTarget smaller than
		// readSoFar+1; yield briefly on UpstreamDone or a 5ms timer to avoid busy-spinning.
		t := time.NewTimer(5 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-stream.UpstreamDone():
			t.Stop()
		case <-t.C:
		}
	}
}

// PlayStream drains stream frames when driven through the AudioSink port directly; Discord guild
// playback normally routes through Pipeline.EnqueueText for zero-gap prefetch chaining.
func (s *DiscordVoiceSink) PlayStream(ctx context.Context, _ UtteranceMeta, stream speech.OpusStream) error {
	if stream == nil {
		return nil
	}
	for readCount := 0; ; readCount++ {
		_, err := ReadNextOpusFrame(ctx, stream, readCount)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// CancelCurrent interrupts only the currently playing Discord VC utterance via Pipeline.SkipCurrent,
// leaving subsequent queued utterances intact.
func (s *DiscordVoiceSink) CancelCurrent(_ uint64) {
	if s == nil || s.pipeline == nil {
		return
	}
	s.pipeline.SkipCurrent(s.guildID)
}

// ActiveClientCount reports 1 while the guild has an active VC session on Pipeline, else 0.
func (s *DiscordVoiceSink) ActiveClientCount() int {
	if s == nil || s.pipeline == nil || !s.pipeline.HasGuildSessionFast(s.guildID) {
		return 0
	}
	return 1
}

// Close detaches the guild session cleanly if still connected.
func (s *DiscordVoiceSink) Close(ctx context.Context) error {
	if s == nil || s.pipeline == nil {
		return nil
	}
	s.pipeline.Leave(ctx, s.guildID)
	return nil
}

var _ AudioSink = (*DiscordVoiceSink)(nil)
