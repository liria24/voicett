package speech

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/liria24/voicett/internal/testkit"
)

type fakeBatchFrameRescaler struct {
	prefix     byte
	rescaleErr error
	flushPkt   []byte
	flushErr   error
	closed     atomic.Int32
	chunkCalls atomic.Int32
	frameCalls atomic.Int32
}

func (f *fakeBatchFrameRescaler) RescaleFrame(pkt []byte) ([][]byte, error) {
	f.frameCalls.Add(1)
	if f.rescaleErr != nil {
		return nil, f.rescaleErr
	}
	out := make([]byte, len(pkt)+1)
	out[0] = f.prefix
	copy(out[1:], pkt)
	return [][]byte{out}, nil
}

func (f *fakeBatchFrameRescaler) RescaleLE32Chunk(inLE32 []byte, dstLE32 []byte) ([]byte, int, error) {
	f.chunkCalls.Add(1)
	if f.rescaleErr != nil {
		return nil, 0, f.rescaleErr
	}
	offset := 0
	frames := 0
	for offset < len(inLE32) {
		pkt, next, err := readNextLE32OpusFrame(inLE32, offset)
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, 0, err
		}
		offset = next
		out := make([]byte, len(pkt)+1)
		out[0] = f.prefix
		copy(out[1:], pkt)
		dstLE32 = appendLE32OpusFrame(dstLE32, out)
		frames++
	}
	return dstLE32, frames, nil
}

func (f *fakeBatchFrameRescaler) Flush() ([]byte, error) {
	if f.flushErr != nil {
		return nil, f.flushErr
	}
	return f.flushPkt, nil
}

func (f *fakeBatchFrameRescaler) Close() {
	f.closed.Add(1)
}

type fakeSyncOnlyRescaler struct {
	rescaleErr error
	flushPkt   []byte
	flushErr   error
	closed     atomic.Int32
}

func (f *fakeSyncOnlyRescaler) RescaleFrame(pkt []byte) ([][]byte, error) {
	if f.rescaleErr != nil {
		return nil, f.rescaleErr
	}
	return [][]byte{pkt}, nil
}

func (f *fakeSyncOnlyRescaler) Flush() ([]byte, error) {
	if f.flushErr != nil {
		return nil, f.flushErr
	}
	return f.flushPkt, nil
}

func (f *fakeSyncOnlyRescaler) Close() { f.closed.Add(1) }

type fakeIdentityOpusRescaler struct{}

func (fakeIdentityOpusRescaler) RescaleOpusMono(opusLE32 []byte, _ int, _ float64) ([]byte, error) {
	return opusLE32, nil
}

func TestReadyOpusStreamWaitNextFrameAndClose(t *testing.T) {
	t.Parallel()

	blob := testkit.MakeOpusLE32(2)
	s := newReadyOpusStream(blob, time.Unix(100, 0))

	if err := s.WaitNextFrame(context.Background()); err != nil {
		t.Fatalf("WaitNextFrame open stream: %v", err)
	}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if !errors.Is(s.WaitNextFrame(canceledCtx), context.Canceled) {
		t.Fatalf("expected context.Canceled for canceled ctx")
	}

	s.Close()
	if !errors.Is(s.WaitNextFrame(context.Background()), context.Canceled) {
		t.Fatalf("expected context.Canceled after Close")
	}
	if _, ok, err := s.TryNextFrame(); ok || !errors.Is(err, io.EOF) {
		t.Fatalf("TryNextFrame after Close = (%v, %v), want (false, EOF)", ok, err)
	}
}

func TestFlightStreamReaderWaitNextFrameWakeErrorCancelAndClose(t *testing.T) {
	t.Parallel()

	r := NewRouter(nil, nil, nil)

	t.Run("wakes_on_append_and_done", func(t *testing.T) {
		t.Parallel()
		fCtx, fCancel := context.WithCancel(context.Background())
		defer fCancel()
		flight := newStreamFlight(fCtx, fCancel, 10, time.Now(), time.Now)
		rd := newFlightStreamReader(r, context.Background(), "k1", flight, nil)
		defer rd.Close()

		waitErr := make(chan error, 1)
		go func() {
			waitErr <- rd.WaitNextFrame(context.Background())
		}()

		testkit.Eventually(t, time.Second, "flight notifyCh armed", func() bool {
			flight.mu.Lock()
			hasWaiter := flight.notifyCh != nil
			flight.mu.Unlock()
			return hasWaiter
		})

		if err := flight.appendFrame([]byte{0x11, 0x22}); err != nil {
			t.Fatalf("appendFrame: %v", err)
		}
		if err := <-waitErr; err != nil {
			t.Fatalf("WaitNextFrame after append: %v", err)
		}
		pkt, ok, err := rd.TryNextFrame()
		if err != nil || !ok || !bytes.Equal(pkt, []byte{0x11, 0x22}) {
			t.Fatalf("TryNextFrame = (%x, %v, %v), want 1122", pkt, ok, err)
		}

		waitDone := make(chan error, 1)
		go func() {
			waitDone <- rd.WaitNextFrame(context.Background())
		}()
		testkit.Eventually(t, time.Second, "flight notifyCh armed for done", func() bool {
			flight.mu.Lock()
			hasWaiter := flight.notifyCh != nil
			flight.mu.Unlock()
			return hasWaiter
		})
		flight.markDone(nil)
		if err := <-waitDone; err != nil {
			t.Fatalf("WaitNextFrame after clean done: %v", err)
		}
		if _, ok, err := rd.TryNextFrame(); ok || !errors.Is(err, io.EOF) {
			t.Fatalf("expected EOF after clean done, got ok=%v err=%v", ok, err)
		}
	})

	t.Run("wakes_on_upstream_error", func(t *testing.T) {
		t.Parallel()
		fCtx, fCancel := context.WithCancel(context.Background())
		defer fCancel()
		flight := newStreamFlight(fCtx, fCancel, 10, time.Now(), time.Now)
		rd := newFlightStreamReader(r, context.Background(), "k2", flight, nil)
		defer rd.Close()

		sentinel := errors.New("upstream synth failed")
		waitErr := make(chan error, 1)
		go func() {
			waitErr <- rd.WaitNextFrame(context.Background())
		}()
		testkit.Eventually(t, time.Second, "flight notifyCh armed for error", func() bool {
			flight.mu.Lock()
			hasWaiter := flight.notifyCh != nil
			flight.mu.Unlock()
			return hasWaiter
		})
		flight.markDone(sentinel)
		if err := <-waitErr; !errors.Is(err, sentinel) {
			t.Fatalf("WaitNextFrame error = %v, want %v", err, sentinel)
		}
	})

	t.Run("ctx_cancel_and_close", func(t *testing.T) {
		t.Parallel()
		fCtx, fCancel := context.WithCancel(context.Background())
		defer fCancel()
		flight := newStreamFlight(fCtx, fCancel, 10, time.Now(), time.Now)
		rd := newFlightStreamReader(r, context.Background(), "k3", flight, nil)

		cCtx, cancel := context.WithCancel(context.Background())
		waitErr := make(chan error, 1)
		go func() {
			waitErr <- rd.WaitNextFrame(cCtx)
		}()
		testkit.Eventually(t, time.Second, "flight notifyCh armed for cancel", func() bool {
			flight.mu.Lock()
			hasWaiter := flight.notifyCh != nil
			flight.mu.Unlock()
			return hasWaiter
		})
		cancel()
		if err := <-waitErr; !errors.Is(err, context.Canceled) {
			t.Fatalf("WaitNextFrame on ctx cancel = %v, want context.Canceled", err)
		}

		waitClose := make(chan error, 1)
		go func() {
			waitClose <- rd.WaitNextFrame(context.Background())
		}()
		testkit.Eventually(t, time.Second, "flight notifyCh armed for close", func() bool {
			flight.mu.Lock()
			hasWaiter := flight.notifyCh != nil
			flight.mu.Unlock()
			return hasWaiter
		})
		rd.Close()
		if err := <-waitClose; !errors.Is(err, context.Canceled) {
			t.Fatalf("WaitNextFrame on Close = %v, want context.Canceled", err)
		}
	})
}

func TestRescaledFlightStreamWaitNextFrameAndCancel(t *testing.T) {
	t.Parallel()

	r := NewRouter(nil, nil, []RouterOption{WithRouterOpusRescaler(fakeIdentityOpusRescaler{})})

	t.Run("success_and_repeat_call", func(t *testing.T) {
		t.Parallel()
		fCtx, fCancel := context.WithCancel(context.Background())
		defer fCancel()
		flight := newStreamFlight(fCtx, fCancel, 10, time.Now(), time.Now)
		route := resolvedRoute{
			flightKey: "rf1",
			start:     time.Now(),
			norm:      SynthesisRequest{Provider: ProviderOpenJTalk, VolumePercent: 80},
			synthReq:  SynthesisRequest{Provider: ProviderOpenJTalk, VolumePercent: 100},
		}
		rs := newRescaledFlightStream(r, context.Background(), route, flight, false)
		defer rs.Close()

		waitCh := make(chan error, 1)
		go func() {
			waitCh <- rs.WaitNextFrame(context.Background())
		}()

		flight.setBlob(testkit.MakeOpusLE32(2))
		flight.markDone(nil)
		close(flight.done)

		if err := <-waitCh; err != nil {
			t.Fatalf("WaitNextFrame: %v", err)
		}
		if err := rs.WaitNextFrame(context.Background()); err != nil {
			t.Fatalf("second WaitNextFrame: %v", err)
		}
		if total, done := rs.TotalFrames(); !done || total != 2 {
			t.Fatalf("TotalFrames = (%d, %v), want (2, true)", total, done)
		}
		pkt, ok, err := rs.TryNextFrame()
		if err != nil || !ok || len(pkt) == 0 {
			t.Fatalf("TryNextFrame = (%x, %v, %v)", pkt, ok, err)
		}
	})

	t.Run("upstream_error_and_close", func(t *testing.T) {
		t.Parallel()
		fCtx, fCancel := context.WithCancel(context.Background())
		defer fCancel()
		flight := newStreamFlight(fCtx, fCancel, 10, time.Now(), time.Now)
		route := resolvedRoute{
			flightKey: "rf2",
			start:     time.Now(),
			norm:      SynthesisRequest{Provider: ProviderOpenJTalk, VolumePercent: 80},
			synthReq:  SynthesisRequest{Provider: ProviderOpenJTalk, VolumePercent: 100},
		}
		rs := newRescaledFlightStream(r, context.Background(), route, flight, false)
		defer rs.Close()

		sentinel := errors.New("canonical failed")
		flight.markDone(sentinel)
		close(flight.done)

		if err := rs.WaitNextFrame(context.Background()); !errors.Is(err, sentinel) {
			t.Fatalf("WaitNextFrame error = %v, want %v", err, sentinel)
		}
		if !errors.Is(rs.UpstreamErr(), sentinel) {
			t.Fatalf("UpstreamErr = %v, want %v", rs.UpstreamErr(), sentinel)
		}
	})

	t.Run("ctx_cancel_while_waiting", func(t *testing.T) {
		t.Parallel()
		fCtx, fCancel := context.WithCancel(context.Background())
		defer fCancel()
		flight := newStreamFlight(fCtx, fCancel, 10, time.Now(), time.Now)
		route := resolvedRoute{flightKey: "rf3", start: time.Now()}
		rs := newRescaledFlightStream(r, context.Background(), route, flight, false)
		defer rs.Close()

		cCtx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := rs.WaitNextFrame(cCtx); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	})
}

func TestStreamingRescaleStreamWaitNextFramePumpAndSyncFallback(t *testing.T) {
	t.Parallel()

	r := NewRouter(nil, nil, nil)

	t.Run("batch_pump_wakes_waiter_and_flushes", func(t *testing.T) {
		t.Parallel()
		fCtx, fCancel := context.WithCancel(context.Background())
		defer fCancel()
		flight := newStreamFlight(fCtx, fCancel, 10, time.Now(), time.Now)
		inner := newFlightStreamReader(r, context.Background(), "sr1", flight, nil)
		rescaler := &fakeBatchFrameRescaler{prefix: 0xAA, flushPkt: []byte{0xFF}}
		srs := newStreamingRescaleStream(context.Background(), inner, rescaler, nil, nil)
		defer srs.Close()

		if err := flight.appendFrame([]byte{0x01, 0x02}); err != nil {
			t.Fatalf("append frame 1: %v", err)
		}
		if err := srs.WaitPrebuffer(context.Background(), 1); err != nil {
			t.Fatalf("WaitPrebuffer: %v", err)
		}
		if srs.BufferedFrames() != 1 {
			t.Fatalf("BufferedFrames = %d, want 1", srs.BufferedFrames())
		}
		pkt, ok, err := srs.TryNextFrame()
		if err != nil || !ok || !bytes.Equal(pkt, []byte{0xAA, 0x01, 0x02}) {
			t.Fatalf("frame 1 = (%x, %v, %v)", pkt, ok, err)
		}

		waitCh := make(chan error, 1)
		go func() {
			waitCh <- srs.WaitNextFrame(context.Background())
		}()
		testkit.Eventually(t, time.Second, "streamingRescaleStream notifyCh armed", func() bool {
			srs.mu.Lock()
			hasWaiter := srs.notifyCh != nil
			srs.mu.Unlock()
			return hasWaiter
		})

		if err := flight.appendFrame([]byte{0x03, 0x04}); err != nil {
			t.Fatalf("append frame 2: %v", err)
		}
		if err := <-waitCh; err != nil {
			t.Fatalf("WaitNextFrame for frame 2: %v", err)
		}
		pkt, ok, err = srs.TryNextFrame()
		if err != nil || !ok || !bytes.Equal(pkt, []byte{0xAA, 0x03, 0x04}) {
			t.Fatalf("frame 2 = (%x, %v, %v)", pkt, ok, err)
		}

		waitFlush := make(chan error, 1)
		go func() {
			waitFlush <- srs.WaitNextFrame(context.Background())
		}()
		flight.markDone(nil)
		close(flight.done)
		if err := <-waitFlush; err != nil {
			t.Fatalf("WaitNextFrame for flush: %v", err)
		}
		pkt, ok, err = srs.TryNextFrame()
		if err != nil || !ok || !bytes.Equal(pkt, []byte{0xFF}) {
			t.Fatalf("flush frame = (%x, %v, %v), want FF", pkt, ok, err)
		}
		if _, ok, err := srs.TryNextFrame(); ok || !errors.Is(err, io.EOF) {
			t.Fatalf("expected EOF after flush, got ok=%v err=%v", ok, err)
		}
		testkit.Eventually(t, time.Second, "rescaler closed", func() bool { return rescaler.closed.Load() >= 1 })
	})

	t.Run("sync_fallback_delegates_WaitNextFrame_and_reports_errors", func(t *testing.T) {
		t.Parallel()
		inner := newReadyOpusStream(testkit.MakeOpusLE32(1), time.Now())
		var reported error
		sentinel := errors.New("flush failed")
		rescaler := &fakeSyncOnlyRescaler{flushErr: sentinel}
		srs := newStreamingRescaleStream(context.Background(), inner, rescaler, nil, func(err error) {
			reported = err
		})
		defer srs.Close()

		if err := srs.WaitNextFrame(context.Background()); err != nil {
			t.Fatalf("sync WaitNextFrame: %v", err)
		}
		if _, ok, err := srs.TryNextFrame(); err != nil || !ok {
			t.Fatalf("sync frame 1 = (%v, %v)", ok, err)
		}
		if _, ok, err := srs.TryNextFrame(); ok || !errors.Is(err, sentinel) {
			t.Fatalf("expected flush error %v, got ok=%v err=%v", sentinel, ok, err)
		}
		if !errors.Is(reported, sentinel) {
			t.Fatalf("leader error callback got %v, want %v", reported, sentinel)
		}
		if rescaler.closed.Load() != 1 {
			t.Fatalf("expected rescaler closed once, got %d", rescaler.closed.Load())
		}
	})
}
