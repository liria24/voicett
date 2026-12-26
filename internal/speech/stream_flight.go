package speech

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

var closedSignalCh = func() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}()

func trimBytesCap(out []byte) []byte {
	if cap(out) > len(out)*3/2 && cap(out)-len(out) > 4096 {
		trimmed := make([]byte, len(out))
		copy(trimmed, out)
		return trimmed
	}
	return out
}

func initialStreamBufCap(runeCount int) int {
	est := runeCount * 640
	if est < 4096 {
		return 4096
	}
	if est > 65536 {
		return 65536
	}
	return est
}

// readyOpusStream serves an already-complete 4-byte LE length-prefixed Opus blob via OpusStream.
type readyOpusStream struct {
	raw       []byte
	frames    int
	startedAt int64
	mu        sync.Mutex
	offset    int
	closed    bool
}

func newReadyOpusStream(blob []byte, now time.Time) *readyOpusStream {
	if now.IsZero() {
		now = time.Now()
	}
	return &readyOpusStream{
		raw:       blob,
		frames:    CountLE32OpusFrames(blob),
		startedAt: now.UnixNano(),
	}
}

func (s *readyOpusStream) WaitPrebuffer(ctx context.Context, _ int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	closed := s.closed
	frames := s.frames
	s.mu.Unlock()
	if closed {
		return context.Canceled
	}
	if frames == 0 {
		return errors.New("speech: empty opus stream")
	}
	return nil
}

func (s *readyOpusStream) TryNextFrame() ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, false, io.EOF
	}
	if s.offset >= len(s.raw) {
		return nil, false, io.EOF
	}
	if s.offset+4 > len(s.raw) {
		s.offset = len(s.raw)
		return nil, false, io.ErrUnexpectedEOF
	}
	pktLen := int(binary.LittleEndian.Uint32(s.raw[s.offset : s.offset+4]))
	s.offset += 4
	if pktLen <= 0 || pktLen > maxOpusPacketBytes || s.offset+pktLen > len(s.raw) {
		s.offset = len(s.raw)
		return nil, false, io.ErrUnexpectedEOF
	}
	frame := s.raw[s.offset : s.offset+pktLen : s.offset+pktLen]
	s.offset += pktLen
	return frame, true, nil
}

func (s *readyOpusStream) UpstreamDone() <-chan struct{} {
	return closedSignalCh
}

func (s *readyOpusStream) UpstreamErr() error {
	return nil
}

func (s *readyOpusStream) TotalFrames() (int, bool) {
	return s.frames, true
}

func (s *readyOpusStream) LastUpstreamProgressUnixNano() int64 {
	return s.startedAt
}

func (s *readyOpusStream) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

var _ OpusStream = (*readyOpusStream)(nil)

// streamFlight coalesces concurrent synthesis misses into a single backend flight whose frames
// are stored in a single flat LE32 []byte buffer so concurrent guild readers can stream live
// from offset 0 without per-frame heap allocations.
type streamFlight struct {
	ctx               context.Context
	cancel            context.CancelFunc
	waiters           int // guarded by Router.flightsMu
	done              chan struct{}
	start             time.Time
	nowFn             func() time.Time
	finished          atomic.Bool
	canceledByWaiters atomic.Bool
	prebufferReached  atomic.Bool
	prebufferTarget   atomic.Int32
	ttfbMs            atomic.Int64
	lastProgressNano  atomic.Int64

	mu         sync.Mutex
	raw        []byte
	frames     int
	doneClosed bool
	err        error
	notifyCh   chan struct{}
}

func newStreamFlight(ctx context.Context, cancel context.CancelFunc, runeCount int, start time.Time, nowFn func() time.Time) *streamFlight {
	f := &streamFlight{
		ctx:      ctx,
		cancel:   cancel,
		waiters:  1,
		done:     make(chan struct{}),
		start:    start,
		nowFn:    nowFn,
		raw:      make([]byte, 0, initialStreamBufCap(runeCount)),
		notifyCh: make(chan struct{}),
	}
	f.lastProgressNano.Store(start.UnixNano())
	return f
}

func (f *streamFlight) setPrebufferTarget(target int) {
	if target <= 0 {
		return
	}
	f.prebufferTarget.Store(int32(target))
	f.mu.Lock()
	frames := f.frames
	var ch chan struct{}
	if !f.doneClosed {
		ch = f.notifyCh
		f.notifyCh = make(chan struct{})
	}
	f.mu.Unlock()
	if ch != nil {
		close(ch)
	}
	if frames >= target && f.prebufferReached.CompareAndSwap(false, true) {
		f.ttfbMs.Store(max(f.nowFn().Sub(f.start).Milliseconds(), 0))
	}
}

func (f *streamFlight) effectivePrebufferTarget(fallback int) int {
	if t := int(f.prebufferTarget.Load()); t > 0 {
		if fallback > 0 && fallback < t {
			return fallback
		}
		return t
	}
	return fallback
}

func (f *streamFlight) appendFrame(pkt []byte) error {
	if len(pkt) == 0 || len(pkt) > maxOpusPacketBytes {
		return errors.New("speech: invalid opus frame length")
	}
	now := f.nowFn()
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], uint32(len(pkt)))

	f.mu.Lock()
	if f.doneClosed || f.finished.Load() {
		f.mu.Unlock()
		return context.Canceled
	}
	f.raw = append(f.raw, hdr[:]...)
	f.raw = append(f.raw, pkt...)
	f.frames++
	frames := f.frames
	f.lastProgressNano.Store(now.UnixNano())
	ch := f.notifyCh
	f.notifyCh = make(chan struct{})
	f.mu.Unlock()

	close(ch)

	target := f.effectivePrebufferTarget(streamPrebufferFrames)
	if frames >= target && f.prebufferReached.CompareAndSwap(false, true) {
		f.ttfbMs.Store(max(now.Sub(f.start).Milliseconds(), 0))
	}
	return nil
}

func (f *streamFlight) setBlob(blob []byte) {
	now := f.nowFn()
	frames := CountLE32OpusFrames(blob)

	f.mu.Lock()
	if f.doneClosed || f.finished.Load() {
		f.mu.Unlock()
		return
	}
	f.raw = blob
	f.frames = frames
	f.lastProgressNano.Store(now.UnixNano())
	ch := f.notifyCh
	f.notifyCh = make(chan struct{})
	f.mu.Unlock()

	close(ch)

	if frames > 0 && f.prebufferReached.CompareAndSwap(false, true) {
		f.ttfbMs.Store(max(now.Sub(f.start).Milliseconds(), 0))
	}
}

func (f *streamFlight) finalizeBuffer(err error) ([]byte, int) {
	now := f.nowFn()
	f.finished.Store(true)

	f.mu.Lock()
	if err == nil && len(f.raw) > 0 {
		f.raw = trimBytesCap(f.raw)
		f.raw = f.raw[:len(f.raw):len(f.raw)]
	}
	raw := f.raw
	frames := f.frames
	if err == nil && frames > 0 && f.prebufferReached.CompareAndSwap(false, true) {
		f.ttfbMs.Store(max(now.Sub(f.start).Milliseconds(), 0))
	}
	f.mu.Unlock()
	return raw, frames
}

func (f *streamFlight) markDone(err error) {
	f.mu.Lock()
	f.err = err
	f.doneClosed = true
	ch := f.notifyCh
	f.mu.Unlock()
	close(ch)
}

func (f *streamFlight) snapshotResult() ([]byte, error) {
	f.mu.Lock()
	raw := f.raw
	err := f.err
	f.mu.Unlock()
	return raw, err
}

// flightStreamReader reads frames from a shared streamFlight starting at offset 0 and guarantees
// waiter release on Close() or context cancellation via context.AfterFunc.
type flightStreamReader struct {
	router            *Router
	flightKey         string
	flight            *streamFlight
	joined            bool
	externalTelemetry bool
	guildID           string
	provider          string
	start             time.Time

	closeOnce sync.Once
	closed    atomic.Bool
	closedCh  chan struct{}

	mu             sync.Mutex
	stopAfterFunc  func() bool
	offset         int
	framesRead     int
	committed      bool
	followerLogged bool
}

func newFlightStreamReader(
	r *Router,
	ctx context.Context,
	flightKey string,
	f *streamFlight,
	joined bool,
	guildID string,
	provider string,
	start time.Time,
) *flightStreamReader {
	rd := &flightStreamReader{
		router:    r,
		flightKey: flightKey,
		flight:    f,
		joined:    joined,
		guildID:   guildID,
		provider:  provider,
		start:     start,
		closedCh:  make(chan struct{}),
	}
	if ctx != nil && ctx.Done() != nil {
		stop := context.AfterFunc(ctx, rd.Close)
		rd.mu.Lock()
		if rd.closed.Load() {
			rd.mu.Unlock()
			stop()
		} else {
			rd.stopAfterFunc = stop
			rd.mu.Unlock()
		}
	}
	return rd
}

func (r *flightStreamReader) emitFollowerTelemetry(err error, raw []byte, audioMs int64) {
	wallMs := r.router.nowFn().Sub(r.start).Milliseconds()
	if err != nil {
		if isBenignWaiterCancel(r.flight, err) {
			return
		}
		r.router.telemetry.RecordForGuild(r.guildID, r.provider, false, err, wallMs, nil, nil)
		return
	}
	var sink *SynthesisMetrics
	if len(raw) == 0 && audioMs > 0 {
		sink = &SynthesisMetrics{AudioMs: audioMs}
	}
	r.router.telemetry.RecordForGuild(r.guildID, r.provider, true, nil, wallMs, sink, raw)
}

func (r *flightStreamReader) recordFollowerOutcome(err error, raw []byte, audioMs int64) {
	if !r.joined {
		return
	}
	r.mu.Lock()
	if r.followerLogged {
		r.mu.Unlock()
		return
	}
	r.followerLogged = true
	r.mu.Unlock()

	r.emitFollowerTelemetry(err, raw, audioMs)
}

func (r *flightStreamReader) WaitPrebuffer(ctx context.Context, minFrames int) error {
	if minFrames <= 0 {
		minFrames = 1
	}
	for {
		if r.closed.Load() {
			return context.Canceled
		}
		if err := ctx.Err(); err != nil {
			return err
		}

		f := r.flight
		f.mu.Lock()
		frames := f.frames
		done := f.doneClosed
		err := f.err
		var rawSnap []byte
		if done && err == nil {
			rawSnap = f.raw
		}
		notifyCh := f.notifyCh
		f.mu.Unlock()

		if done {
			if err != nil {
				r.recordFollowerOutcome(err, nil, 0)
				return err
			}
			if frames == 0 {
				emptyErr := errors.New("speech: empty opus stream")
				r.recordFollowerOutcome(emptyErr, nil, 0)
				return emptyErr
			}
			if r.externalTelemetry {
				r.mu.Lock()
				r.committed = true
				r.mu.Unlock()
				return nil
			}
			r.recordFollowerOutcome(nil, rawSnap, 0)
			return nil
		}
		effMin := f.effectivePrebufferTarget(minFrames)
		if frames >= effMin {
			// Defer follower telemetry until stream completion/error/Close so mid-stream failures
			// and actual played/streamed audio duration are recorded accurately.
			r.mu.Lock()
			r.committed = true
			r.mu.Unlock()
			return nil
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.closedCh:
			return context.Canceled
		case <-notifyCh:
		}
	}
}

func (r *flightStreamReader) TryNextFrame() ([]byte, bool, error) {
	if r.closed.Load() {
		return nil, false, io.EOF
	}
	r.mu.Lock()
	if r.closed.Load() {
		r.mu.Unlock()
		return nil, false, io.EOF
	}

	f := r.flight
	f.mu.Lock()
	if r.offset < len(f.raw) {
		if r.offset+4 > len(f.raw) {
			r.offset = len(f.raw)
			f.mu.Unlock()
			r.mu.Unlock()
			return nil, false, io.ErrUnexpectedEOF
		}
		pktLen := int(binary.LittleEndian.Uint32(f.raw[r.offset : r.offset+4]))
		r.offset += 4
		if pktLen <= 0 || pktLen > maxOpusPacketBytes || r.offset+pktLen > len(f.raw) {
			r.offset = len(f.raw)
			f.mu.Unlock()
			r.mu.Unlock()
			return nil, false, io.ErrUnexpectedEOF
		}
		frame := f.raw[r.offset : r.offset+pktLen : r.offset+pktLen]
		r.offset += pktLen
		r.framesRead++
		f.mu.Unlock()
		r.mu.Unlock()
		return frame, true, nil
	}
	done := f.doneClosed
	err := f.err
	totalFrames := f.frames
	f.mu.Unlock()

	if !done {
		r.mu.Unlock()
		return nil, false, nil
	}

	shouldLog := r.joined && !r.followerLogged && !r.externalTelemetry
	framesRead := r.framesRead
	if shouldLog {
		r.followerLogged = true
	}
	r.mu.Unlock()

	if err != nil {
		if shouldLog {
			r.emitFollowerTelemetry(err, nil, 0)
		}
		return nil, false, err
	}
	if shouldLog {
		r.emitFollowerTelemetry(nil, nil, int64(max(framesRead, totalFrames)*opusFrameDurationMs))
	}
	return nil, false, io.EOF
}

func (r *flightStreamReader) UpstreamDone() <-chan struct{} {
	return r.flight.done
}

func (r *flightStreamReader) UpstreamErr() error {
	f := r.flight
	f.mu.Lock()
	err := f.err
	f.mu.Unlock()
	return err
}

func (r *flightStreamReader) TotalFrames() (int, bool) {
	f := r.flight
	f.mu.Lock()
	frames := f.frames
	done := f.doneClosed
	f.mu.Unlock()
	return frames, done
}

func (r *flightStreamReader) LastUpstreamProgressUnixNano() int64 {
	return r.flight.lastProgressNano.Load()
}

func (r *flightStreamReader) Close() {
	r.closeOnce.Do(func() {
		r.closed.Store(true)
		r.mu.Lock()
		stop := r.stopAfterFunc
		r.stopAfterFunc = nil
		shouldLog := r.joined && r.committed && !r.followerLogged && !r.externalTelemetry
		framesRead := r.framesRead
		if shouldLog {
			r.followerLogged = true
		}
		r.mu.Unlock()
		if stop != nil {
			stop()
		}
		if shouldLog {
			f := r.flight
			f.mu.Lock()
			done := f.doneClosed
			fErr := f.err
			f.mu.Unlock()
			if done && fErr != nil {
				r.emitFollowerTelemetry(fErr, nil, 0)
			} else {
				r.emitFollowerTelemetry(nil, nil, int64(framesRead*opusFrameDurationMs))
			}
		}
		close(r.closedCh)
		r.router.releaseFlightWaiter(r.flightKey, r.flight)
	})
}

var _ OpusStream = (*flightStreamReader)(nil)

// rescaledFlightStream wraps a canonical vol100 streamFlight for non-100% guilds so
// Router.SynthesizeStream never blocks synchronously before returning an OpusStream.
// WaitPrebuffer awaits the canonical flight and rescales in-process (~1.5ms) while honoring
// preStartCtx cancellation during Gateway Session Handoff BeginDrain().
type rescaledFlightStream struct {
	router *Router
	route  resolvedRoute
	flight *streamFlight
	joined bool

	closeOnce   sync.Once
	releaseOnce sync.Once
	closed      atomic.Bool
	closedCh    chan struct{}

	mu            sync.Mutex
	stopAfterFunc func() bool
	ready         *readyOpusStream
	doneCh        chan struct{}
	doneClosed    bool
	err           error
	totalFrames   int
	lastProgress  atomic.Int64
}

func newRescaledFlightStream(
	r *Router,
	ctx context.Context,
	route resolvedRoute,
	f *streamFlight,
	joined bool,
) *rescaledFlightStream {
	s := &rescaledFlightStream{
		router:   r,
		route:    route,
		flight:   f,
		joined:   joined,
		closedCh: make(chan struct{}),
		doneCh:   make(chan struct{}),
	}
	s.lastProgress.Store(route.start.UnixNano())
	if ctx != nil && ctx.Done() != nil {
		stop := context.AfterFunc(ctx, s.Close)
		s.mu.Lock()
		if s.closed.Load() {
			s.mu.Unlock()
			stop()
		} else {
			s.stopAfterFunc = stop
			s.mu.Unlock()
		}
	}
	return s
}

func (s *rescaledFlightStream) releaseFlightWaiterOnce() {
	s.releaseOnce.Do(func() {
		s.router.releaseFlightWaiter(s.route.flightKey, s.flight)
	})
}

func (s *rescaledFlightStream) finish(blob []byte, err error) {
	now := s.router.nowFn()
	s.lastProgress.Store(now.UnixNano())

	s.mu.Lock()
	if s.doneClosed {
		s.mu.Unlock()
		return
	}
	if err == nil {
		ready := newReadyOpusStream(blob, now)
		if s.closed.Load() {
			ready.Close()
		}
		s.ready = ready
		s.totalFrames = ready.frames
	} else {
		s.err = err
	}
	s.doneClosed = true
	close(s.doneCh)
	s.mu.Unlock()
}

func (s *rescaledFlightStream) WaitPrebuffer(ctx context.Context, _ int) error {
	if s.closed.Load() {
		return context.Canceled
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	if s.doneClosed {
		err := s.err
		frames := s.totalFrames
		s.mu.Unlock()
		if err != nil {
			return err
		}
		if frames == 0 {
			return errors.New("speech: empty opus stream")
		}
		return nil
	}
	s.mu.Unlock()

	select {
	case <-s.flight.done:
	case <-ctx.Done():
		return ctx.Err()
	case <-s.closedCh:
		return context.Canceled
	}

	s.releaseFlightWaiterOnce()
	raw, fErr := s.flight.snapshotResult()
	if fErr != nil {
		if s.joined && !isBenignWaiterCancel(s.flight, fErr) {
			s.router.telemetry.RecordForGuild(s.route.guildID, s.route.synthReq.Provider, false, fErr, s.router.nowFn().Sub(s.route.start).Milliseconds(), nil, nil)
		}
		s.finish(nil, fErr)
		return fErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.closed.Load() {
		return context.Canceled
	}
	if s.joined {
		s.router.telemetry.RecordForGuild(s.route.guildID, s.route.synthReq.Provider, true, nil, s.router.nowFn().Sub(s.route.start).Milliseconds(), nil, raw)
	}

	rescaled, _, err := s.router.rescaleOrFallbackDirect(ctx, s.route, raw, s.joined)
	if err != nil {
		s.finish(nil, err)
		return err
	}
	if CountLE32OpusFrames(rescaled) == 0 {
		emptyErr := errors.New("speech: empty opus stream")
		s.finish(nil, emptyErr)
		return emptyErr
	}
	s.finish(rescaled, nil)
	if s.closed.Load() {
		return context.Canceled
	}
	return nil
}

func (s *rescaledFlightStream) TryNextFrame() ([]byte, bool, error) {
	if s.closed.Load() {
		return nil, false, io.EOF
	}
	s.mu.Lock()
	ready := s.ready
	done := s.doneClosed
	err := s.err
	s.mu.Unlock()

	if ready != nil {
		return ready.TryNextFrame()
	}
	if !done {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return nil, false, io.EOF
}

func (s *rescaledFlightStream) UpstreamDone() <-chan struct{} {
	return s.doneCh
}

func (s *rescaledFlightStream) UpstreamErr() error {
	s.mu.Lock()
	err := s.err
	s.mu.Unlock()
	return err
}

func (s *rescaledFlightStream) TotalFrames() (int, bool) {
	s.mu.Lock()
	frames := s.totalFrames
	done := s.doneClosed
	s.mu.Unlock()
	return frames, done
}

func (s *rescaledFlightStream) LastUpstreamProgressUnixNano() int64 {
	if p := s.flight.lastProgressNano.Load(); p > s.lastProgress.Load() {
		return p
	}
	return s.lastProgress.Load()
}

func (s *rescaledFlightStream) Close() {
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		s.mu.Lock()
		stop := s.stopAfterFunc
		s.stopAfterFunc = nil
		ready := s.ready
		s.mu.Unlock()
		if stop != nil {
			stop()
		}
		if ready != nil {
			ready.Close()
		}
		s.finish(nil, context.Canceled)
		close(s.closedCh)
		s.releaseFlightWaiterOnce()
	})
}

var _ OpusStream = (*rescaledFlightStream)(nil)

// streamingRescaleStream wraps an OpusStream (a live canonical vol100 streamFlight reader
// or a cached readyOpusStream) and rescales Opus packets frame-by-frame inside TryNextFrame(),
// eliminating full-utterance wait latency while preserving 100% cross-guild canonical vol100
// synthesis and cache sharing and accurate leader/follower telemetry.
type streamingRescaleStream struct {
	inner              OpusStream
	flightReader       *flightStreamReader
	onLeaderRescaleErr func(error)

	closeOnce       sync.Once
	closed          atomic.Bool
	committed       atomic.Bool
	leaderErrLogged atomic.Bool

	mu            sync.Mutex
	stopAfterFunc func() bool
	rescaler      OpusFrameRescaler
	pending       [][]byte
	framesEmitted int
	flushed       bool
	rescaleErr    error
}

func newStreamingRescaleStream(
	ctx context.Context,
	inner OpusStream,
	rescaler OpusFrameRescaler,
	onLeaderRescaleErr func(error),
) *streamingRescaleStream {
	rd, _ := inner.(*flightStreamReader)
	if rd != nil {
		rd.externalTelemetry = true
	}
	s := &streamingRescaleStream{
		inner:              inner,
		flightReader:       rd,
		onLeaderRescaleErr: onLeaderRescaleErr,
		rescaler:           rescaler,
	}
	if ctx != nil && ctx.Done() != nil {
		stop := context.AfterFunc(ctx, s.Close)
		s.mu.Lock()
		if s.closed.Load() {
			s.mu.Unlock()
			stop()
		} else {
			s.stopAfterFunc = stop
			s.mu.Unlock()
		}
	}
	return s
}

func (s *streamingRescaleStream) reportRescaleError(err error) {
	if err == nil {
		return
	}
	if s.flightReader != nil && s.flightReader.joined {
		s.flightReader.recordFollowerOutcome(err, nil, 0)
		return
	}
	if s.onLeaderRescaleErr != nil && s.leaderErrLogged.CompareAndSwap(false, true) {
		s.onLeaderRescaleErr(err)
	}
}

func (s *streamingRescaleStream) WaitPrebuffer(ctx context.Context, minFrames int) error {
	if s.closed.Load() {
		return context.Canceled
	}
	err := s.inner.WaitPrebuffer(ctx, minFrames)
	if err == nil {
		s.committed.Store(true)
	}
	return err
}

func (s *streamingRescaleStream) TryNextFrame() ([]byte, bool, error) {
	if s.closed.Load() {
		return nil, false, io.EOF
	}
	s.mu.Lock()
	if s.closed.Load() {
		s.mu.Unlock()
		return nil, false, io.EOF
	}
	if len(s.pending) > 0 {
		pkt := s.pending[0]
		s.pending[0] = nil
		s.pending = s.pending[1:]
		s.framesEmitted++
		s.mu.Unlock()
		return pkt, true, nil
	}
	if s.rescaleErr != nil {
		err := s.rescaleErr
		s.mu.Unlock()
		return nil, false, err
	}
	if s.flushed {
		s.mu.Unlock()
		return nil, false, io.EOF
	}

	for {
		rawPkt, ok, err := s.inner.TryNextFrame()
		if !ok {
			if errors.Is(err, io.EOF) {
				s.flushed = true
				var (
					flushedPkt []byte
					fErr       error
				)
				rescaler := s.rescaler
				s.rescaler = nil
				if rescaler != nil {
					flushedPkt, fErr = rescaler.Flush()
				}
				if fErr != nil {
					s.rescaleErr = fErr
					s.mu.Unlock()
					if rescaler != nil {
						rescaler.Close()
					}
					s.reportRescaleError(fErr)
					return nil, false, fErr
				}
				if len(flushedPkt) > 0 {
					s.framesEmitted++
				}
				emitted := s.framesEmitted
				s.mu.Unlock()
				if rescaler != nil {
					rescaler.Close()
				}
				if s.flightReader != nil && s.flightReader.joined {
					s.flightReader.recordFollowerOutcome(nil, nil, int64(emitted*opusFrameDurationMs))
				}
				if len(flushedPkt) > 0 {
					return flushedPkt, true, nil
				}
				return nil, false, io.EOF
			}
			if err != nil {
				s.rescaleErr = err
				rescaler := s.rescaler
				s.rescaler = nil
				s.mu.Unlock()
				if rescaler != nil {
					rescaler.Close()
				}
				if s.flightReader != nil && s.flightReader.joined {
					s.flightReader.recordFollowerOutcome(err, nil, 0)
				}
				return nil, false, err
			}
			s.mu.Unlock()
			return nil, false, nil
		}

		if s.rescaler == nil {
			s.mu.Unlock()
			return nil, false, io.EOF
		}
		outPkts, rErr := s.rescaler.RescaleFrame(rawPkt)
		if rErr != nil {
			s.rescaleErr = rErr
			rescaler := s.rescaler
			s.rescaler = nil
			s.mu.Unlock()
			if rescaler != nil {
				rescaler.Close()
			}
			s.reportRescaleError(rErr)
			return nil, false, rErr
		}
		if len(outPkts) > 0 {
			if len(outPkts) > 1 {
				s.pending = append(s.pending, outPkts[1:]...)
			}
			s.framesEmitted++
			s.mu.Unlock()
			return outPkts[0], true, nil
		}
	}
}

func (s *streamingRescaleStream) UpstreamDone() <-chan struct{} {
	return s.inner.UpstreamDone()
}

func (s *streamingRescaleStream) UpstreamErr() error {
	s.mu.Lock()
	rErr := s.rescaleErr
	s.mu.Unlock()
	if rErr != nil {
		return rErr
	}
	return s.inner.UpstreamErr()
}

func (s *streamingRescaleStream) TotalFrames() (int, bool) {
	return s.inner.TotalFrames()
}

func (s *streamingRescaleStream) LastUpstreamProgressUnixNano() int64 {
	return s.inner.LastUpstreamProgressUnixNano()
}

func (s *streamingRescaleStream) Close() {
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		s.mu.Lock()
		stop := s.stopAfterFunc
		s.stopAfterFunc = nil
		s.pending = nil
		rescaler := s.rescaler
		s.rescaler = nil
		emitted := s.framesEmitted
		rescaleErr := s.rescaleErr
		s.mu.Unlock()

		if stop != nil {
			stop()
		}
		if rescaler != nil {
			rescaler.Close()
		}
		if s.flightReader != nil && s.flightReader.joined && s.committed.Load() {
			if rescaleErr != nil {
				s.flightReader.recordFollowerOutcome(rescaleErr, nil, 0)
			} else if upErr := s.flightReader.UpstreamErr(); upErr != nil {
				s.flightReader.recordFollowerOutcome(upErr, nil, 0)
			} else {
				s.flightReader.recordFollowerOutcome(nil, nil, int64(emitted*opusFrameDurationMs))
			}
		}
		s.inner.Close()
	})
}

var _ OpusStream = (*streamingRescaleStream)(nil)
