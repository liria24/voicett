package session

import (
	"context"
	"io"
	"time"

	"github.com/liria24/voicett/internal/speech"
)

// ReadNextOpusFrame reads the next raw Opus packet from stream using event-driven WaitNextFrame
// when supported (falling back to WaitPrebuffer for test stubs), returning io.EOF when finished.
func ReadNextOpusFrame(ctx context.Context, stream speech.OpusStream, readSoFar int) ([]byte, error) {
	if stream == nil {
		return nil, io.EOF
	}
	waiter, hasWaiter := stream.(speech.OpusFrameWaiter)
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
		var wErr error
		if hasWaiter {
			wErr = waiter.WaitNextFrame(ctx)
		} else {
			wErr = stream.WaitPrebuffer(ctx, readSoFar+1)
		}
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
		if hasWaiter {
			// Spurious wakeup (e.g., rescaler received upstream bytes without yet emitting a frame); loop cleanly.
			continue
		}
		// Fallback for custom OpusStream test doubles whose WaitPrebuffer returns early.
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
