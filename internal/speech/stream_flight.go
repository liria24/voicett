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

var (
	closedSignalCh = func() chan struct{} {
		ch := make(chan struct{})
		close(ch)
		return ch
	}()
	errEmptyOpusStream = errors.New("speech: empty opus stream")
)

type streamPrebufferSetterKey struct{}

func withStreamPrebufferSetter(ctx context.Context, fn func(int)) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, streamPrebufferSetterKey{}, fn)
}

func streamPrebufferSetterFromContext(ctx context.Context) func(int) {
	if ctx == nil {
		return nil
	}
	fn, _ := ctx.Value(streamPrebufferSetterKey{}).(func(int))
	return fn
}

func bindCloseOnContextCancel(ctx context.Context, mu *sync.Mutex, closed *atomic.Bool, dst *func() bool, onCancel func()) {
	if ctx == nil || ctx.Done() == nil {
		return
	}
	stop := context.AfterFunc(ctx, onCancel)
	mu.Lock()
	if closed.Load() {
		mu.Unlock()
		stop()
		return
	}
	*dst = stop
	mu.Unlock()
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

// NewStaticOpusStream wraps a completed 4-byte LE length-prefixed Opus blob as an OpusStream.
func NewStaticOpusStream(blob []byte) OpusStream {
	return newReadyOpusStream(blob, time.Now())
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
		return errEmptyOpusStream
	}
	return nil
}

func (s *readyOpusStream) TryNextFrame() ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, false, io.EOF
	}
	frame, nextOffset, err := readNextLE32OpusFrame(s.raw, s.offset)
	s.offset = nextOffset
	if err != nil {
		return nil, false, err
	}
	return frame, true, nil
}

func (s *readyOpusStream) drainRawLE32() ([]byte, bool, <-chan struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.offset >= len(s.raw) {
		return nil, true, closedSignalCh, nil
	}
	chunk := s.raw[s.offset:len(s.raw):len(s.raw)]
	s.offset = len(s.raw)
	return chunk, true, closedSignalCh, nil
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

// OpusFrameWaiter is optionally implemented by OpusStream types to block until the next unread
// frame is buffered (or the stream finishes/errors) without polling timers.
type OpusFrameWaiter interface {
	WaitNextFrame(ctx context.Context) error
}

func (s *readyOpusStream) WaitNextFrame(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return context.Canceled
	}
	return nil
}

func (s *readyOpusStream) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

var (
	_ OpusStream      = (*readyOpusStream)(nil)
	_ OpusFrameWaiter = (*readyOpusStream)(nil)
)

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
		ctx:     ctx,
		cancel:  cancel,
		waiters: 1,
		done:    make(chan struct{}),
		start:   start,
		nowFn:   nowFn,
		raw:     make([]byte, 0, initialStreamBufCap(runeCount)),
	}
	f.lastProgressNano.Store(start.UnixNano())
	return f
}

func (f *streamFlight) waitChLocked() <-chan struct{} {
	if f.doneClosed {
		return closedSignalCh
	}
	if f.notifyCh == nil {
		f.notifyCh = make(chan struct{})
	}
	return f.notifyCh
}

func (f *streamFlight) broadcastLocked() chan struct{} {
	ch := f.notifyCh
	f.notifyCh = nil
	return ch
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
		ch = f.broadcastLocked()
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
	ch := f.broadcastLocked()
	f.mu.Unlock()

	if ch != nil {
		close(ch)
	}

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
	ch := f.broadcastLocked()
	f.mu.Unlock()

	if ch != nil {
		close(ch)
	}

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
	ch := f.broadcastLocked()
	f.mu.Unlock()
	if ch != nil {
		close(ch)
	}
}

func (f *streamFlight) snapshotResult() ([]byte, error) {
	f.mu.Lock()
	raw := f.raw
	err := f.err
	f.mu.Unlock()
	return raw, err
}

// followerTelemetry records a coalesced follower's outcome at most once, passed explicitly
// to whichever outermost stream owns follower lifecycle reporting.
type followerTelemetry struct {
	router   *Router
	flight   *streamFlight
	guildID  string
	provider string
	start    time.Time

	logged atomic.Bool
}

func newFollowerTelemetry(r *Router, f *streamFlight, guildID, provider string, start time.Time) *followerTelemetry {
	return &followerTelemetry{
		router:   r,
		flight:   f,
		guildID:  guildID,
		provider: provider,
		start:    start,
	}
}

func (ft *followerTelemetry) record(err error, raw []byte, audioMs int64) {
	if ft == nil || !ft.logged.CompareAndSwap(false, true) {
		return
	}
	wallMs := ft.router.nowFn().Sub(ft.start).Milliseconds()
	if err != nil {
		if isBenignWaiterCancel(ft.flight, err) {
			return
		}
		ft.router.telemetry.RecordForGuild(ft.guildID, ft.provider, false, err, wallMs, nil, nil)
		return
	}
	var sink *SynthesisMetrics
	if len(raw) == 0 && audioMs > 0 {
		sink = &SynthesisMetrics{AudioMs: audioMs}
	}
	ft.router.telemetry.RecordForGuild(ft.guildID, ft.provider, true, nil, wallMs, sink, raw)
}

// flightStreamReader reads frames from a shared streamFlight starting at offset 0 and guarantees
// waiter release on Close() or context cancellation via context.AfterFunc.
type flightStreamReader struct {
	router    *Router
	flightKey string
	flight    *streamFlight
	follower  *followerTelemetry

	closeOnce sync.Once
	closed    atomic.Bool
	closedCh  chan struct{}

	mu            sync.Mutex
	stopAfterFunc func() bool
	offset        int
	framesRead    int
	committed     bool
}

func newFlightStreamReader(
	r *Router,
	ctx context.Context,
	flightKey string,
	f *streamFlight,
	follower *followerTelemetry,
) *flightStreamReader {
	rd := &flightStreamReader{
		router:    r,
		flightKey: flightKey,
		flight:    f,
		follower:  follower,
		closedCh:  make(chan struct{}),
	}
	bindCloseOnContextCancel(ctx, &rd.mu, &rd.closed, &rd.stopAfterFunc, rd.Close)
	return rd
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
		effMin := f.effectivePrebufferTarget(minFrames)
		var notifyCh <-chan struct{}
		if !done && frames < effMin {
			notifyCh = f.waitChLocked()
		}
		f.mu.Unlock()

		if done {
			if err != nil {
				r.follower.record(err, nil, 0)
				return err
			}
			if frames == 0 {
				r.follower.record(errEmptyOpusStream, nil, 0)
				return errEmptyOpusStream
			}
			r.mu.Lock()
			r.committed = true
			r.mu.Unlock()
			r.follower.record(nil, rawSnap, 0)
			return nil
		}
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
		frame, nextOffset, err := readNextLE32OpusFrame(f.raw, r.offset)
		r.offset = nextOffset
		if err != nil {
			f.mu.Unlock()
			r.mu.Unlock()
			return nil, false, err
		}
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
	framesRead := r.framesRead
	r.mu.Unlock()

	if err != nil {
		r.follower.record(err, nil, 0)
		return nil, false, err
	}
	r.follower.record(nil, nil, int64(max(framesRead, totalFrames)*opusFrameDurationMs))
	return nil, false, io.EOF
}

// drainRawLE32 atomically snapshots all unread LE32 bytes from the flight without copying,
// returning (chunk, done, waitCh, err). When chunk is empty and !done, waitCh closes on the
// next upstream append or completion.
func (r *flightStreamReader) drainRawLE32() ([]byte, bool, <-chan struct{}, error) {
	if r.closed.Load() {
		return nil, true, closedSignalCh, nil
	}
	r.mu.Lock()
	if r.closed.Load() {
		r.mu.Unlock()
		return nil, true, closedSignalCh, nil
	}

	f := r.flight
	f.mu.Lock()
	if r.offset < len(f.raw) {
		chunk := f.raw[r.offset:len(f.raw):len(f.raw)]
		r.offset = len(f.raw)
		r.framesRead = f.frames
		done := f.doneClosed
		f.mu.Unlock()
		r.mu.Unlock()
		return chunk, done, nil, nil
	}
	done := f.doneClosed
	err := f.err
	var waitCh <-chan struct{}
	if !done {
		waitCh = f.waitChLocked()
	}
	f.mu.Unlock()
	r.mu.Unlock()

	if !done {
		return nil, false, waitCh, nil
	}
	return nil, true, closedSignalCh, err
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

func (r *flightStreamReader) WaitNextFrame(ctx context.Context) error {
	for {
		if r.closed.Load() {
			return context.Canceled
		}
		if err := ctx.Err(); err != nil {
			return err
		}

		r.mu.Lock()
		offset := r.offset
		r.mu.Unlock()

		f := r.flight
		f.mu.Lock()
		hasUnread := offset < len(f.raw)
		done := f.doneClosed
		err := f.err
		var notifyCh <-chan struct{}
		if !hasUnread && !done {
			notifyCh = f.waitChLocked()
		}
		f.mu.Unlock()

		if hasUnread {
			return nil
		}
		if done {
			if err != nil {
				return err
			}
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

func (r *flightStreamReader) Close() {
	r.closeOnce.Do(func() {
		r.closed.Store(true)
		r.mu.Lock()
		stop := r.stopAfterFunc
		r.stopAfterFunc = nil
		committed := r.committed
		framesRead := r.framesRead
		r.mu.Unlock()
		if stop != nil {
			stop()
		}
		if r.follower != nil && committed {
			f := r.flight
			f.mu.Lock()
			done := f.doneClosed
			fErr := f.err
			f.mu.Unlock()
			if done && fErr != nil {
				r.follower.record(fErr, nil, 0)
			} else {
				r.follower.record(nil, nil, int64(framesRead*opusFrameDurationMs))
			}
		}
		close(r.closedCh)
		r.router.releaseFlightWaiter(r.flightKey, r.flight)
	})
}

var (
	_ OpusStream      = (*flightStreamReader)(nil)
	_ OpusFrameWaiter = (*flightStreamReader)(nil)
)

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
	bindCloseOnContextCancel(ctx, &s.mu, &s.closed, &s.stopAfterFunc, s.Close)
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
			return errEmptyOpusStream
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
		s.finish(nil, errEmptyOpusStream)
		return errEmptyOpusStream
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

func (s *rescaledFlightStream) WaitNextFrame(ctx context.Context) error {
	return s.WaitPrebuffer(ctx, 1)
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

var (
	_ OpusStream      = (*rescaledFlightStream)(nil)
	_ OpusFrameWaiter = (*rescaledFlightStream)(nil)
)

type rawLE32ChunkDrainer interface {
	drainRawLE32() (chunk []byte, done bool, waitCh <-chan struct{}, err error)
}

type chunkOpusFrameRescaler interface {
	OpusFrameRescaler
	RescaleLE32Chunk(inLE32 []byte, dstLE32 []byte) ([]byte, int, error)
}

func appendLE32OpusFrame(dst, pkt []byte) []byte {
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], uint32(len(pkt)))
	dst = append(dst, hdr[:]...)
	dst = append(dst, pkt...)
	return dst
}

// streamingRescaleStream wraps an OpusStream (a live canonical vol100 streamFlight reader
// or a cached readyOpusStream) and rescales Opus slices off the 20ms playback hot path into
// a flat LE32 []byte buffer via batch CGO calls, keeping TryNextFrame() zero-CGO and zero-alloc
// while preserving cross-guild canonical vol100 cache sharing and leader/follower telemetry.
type streamingRescaleStream struct {
	inner              OpusStream
	follower           *followerTelemetry
	onLeaderRescaleErr func(error)

	closeOnce       sync.Once
	closed          atomic.Bool
	closedCh        chan struct{}
	committed       atomic.Bool
	leaderErrLogged atomic.Bool

	mu            sync.Mutex
	stopAfterFunc func() bool
	rescaler      OpusFrameRescaler
	notifyCh      chan struct{}
	outRaw        []byte
	outOffset     int
	outFrames     int
	framesEmitted int
	pumpStarted   bool
	pumpRunning   bool
	flushed       bool
	rescaleErr    error
}

func newStreamingRescaleStream(
	ctx context.Context,
	inner OpusStream,
	rescaler OpusFrameRescaler,
	follower *followerTelemetry,
	onLeaderRescaleErr func(error),
) *streamingRescaleStream {
	s := &streamingRescaleStream{
		inner:              inner,
		follower:           follower,
		onLeaderRescaleErr: onLeaderRescaleErr,
		closedCh:           make(chan struct{}),
		rescaler:           rescaler,
	}
	bindCloseOnContextCancel(ctx, &s.mu, &s.closed, &s.stopAfterFunc, s.Close)
	return s
}

func (s *streamingRescaleStream) reportRescaleError(err error) {
	if err == nil {
		return
	}
	if s.follower != nil {
		s.follower.record(err, nil, 0)
		return
	}
	if s.onLeaderRescaleErr != nil && s.leaderErrLogged.CompareAndSwap(false, true) {
		s.onLeaderRescaleErr(err)
	}
}

// BufferedFrames returns the number of already-rescaled unread frames ready for zero-CGO playback.
func (s *streamingRescaleStream) BufferedFrames() int {
	s.mu.Lock()
	avail := s.outFrames - s.framesEmitted
	s.mu.Unlock()
	if avail < 0 {
		return 0
	}
	return avail
}

func (s *streamingRescaleStream) finishPumpAndCloseRescaler() {
	s.mu.Lock()
	s.pumpRunning = false
	rescaler := s.rescaler
	s.rescaler = nil
	s.mu.Unlock()
	if rescaler != nil {
		rescaler.Close()
	}
}

func (s *streamingRescaleStream) waitChLocked() <-chan struct{} {
	if s.notifyCh == nil {
		s.notifyCh = make(chan struct{})
	}
	return s.notifyCh
}

func (s *streamingRescaleStream) broadcastLocked() {
	if s.notifyCh != nil {
		close(s.notifyCh)
		s.notifyCh = nil
	}
}

func (s *streamingRescaleStream) pumpBatchOnce(drainer rawLE32ChunkDrainer, batchRescaler chunkOpusFrameRescaler) (<-chan struct{}, bool) {
	if s.closed.Load() {
		return nil, true
	}
	chunk, done, waitCh, upErr := drainer.drainRawLE32()
	if len(chunk) > 0 {
		rescaled, nFrames, rErr := batchRescaler.RescaleLE32Chunk(chunk, nil)
		s.mu.Lock()
		if !s.closed.Load() && len(rescaled) > 0 {
			if len(s.outRaw) == 0 {
				s.outRaw = rescaled
			} else {
				s.outRaw = append(s.outRaw, rescaled...)
			}
			s.outFrames += nFrames
		}
		if rErr != nil {
			s.rescaleErr = rErr
			s.broadcastLocked()
			s.mu.Unlock()
			s.reportRescaleError(rErr)
			return nil, true
		}
		if len(rescaled) > 0 {
			s.broadcastLocked()
		}
		s.mu.Unlock()
		return nil, false
	}
	if upErr != nil {
		s.mu.Lock()
		s.rescaleErr = upErr
		s.broadcastLocked()
		s.mu.Unlock()
		s.follower.record(upErr, nil, 0)
		return nil, true
	}
	if done {
		flushedPkt, fErr := batchRescaler.Flush()
		s.mu.Lock()
		s.flushed = true
		if fErr != nil {
			s.rescaleErr = fErr
			s.broadcastLocked()
			s.mu.Unlock()
			s.reportRescaleError(fErr)
			return nil, true
		}
		if !s.closed.Load() && len(flushedPkt) > 0 {
			s.outRaw = appendLE32OpusFrame(s.outRaw, flushedPkt)
			s.outFrames++
		}
		s.broadcastLocked()
		s.mu.Unlock()
		return nil, true
	}
	return waitCh, false
}

func (s *streamingRescaleStream) runPump(drainer rawLE32ChunkDrainer, batchRescaler chunkOpusFrameRescaler, waitCh <-chan struct{}) {
	defer s.finishPumpAndCloseRescaler()
	for {
		if waitCh != nil {
			select {
			case <-s.closedCh:
				return
			case <-waitCh:
			}
		}
		for {
			if s.closed.Load() {
				return
			}
			nextWait, finished := s.pumpBatchOnce(drainer, batchRescaler)
			if finished {
				return
			}
			if nextWait != nil {
				waitCh = nextWait
				break
			}
		}
	}
}

func (s *streamingRescaleStream) WaitPrebuffer(ctx context.Context, minFrames int) error {
	if s.closed.Load() {
		return context.Canceled
	}
	err := s.inner.WaitPrebuffer(ctx, minFrames)
	if err != nil {
		if s.follower != nil {
			if upErr := s.inner.UpstreamErr(); (upErr != nil && errors.Is(err, upErr)) || errors.Is(err, errEmptyOpusStream) {
				s.follower.record(err, nil, 0)
			}
		}
		return err
	}

	drainer, okDrain := s.inner.(rawLE32ChunkDrainer)
	s.mu.Lock()
	batchRescaler, okBatch := s.rescaler.(chunkOpusFrameRescaler)
	canPump := okDrain && okBatch && !s.closed.Load() && !s.pumpStarted && !s.flushed && s.rescaleErr == nil
	if canPump {
		s.pumpStarted = true
		s.pumpRunning = true
	}
	s.mu.Unlock()

	if canPump {
		for {
			waitCh, finished := s.pumpBatchOnce(drainer, batchRescaler)
			if finished || s.closed.Load() {
				s.finishPumpAndCloseRescaler()
				break
			}
			if waitCh != nil {
				go s.runPump(drainer, batchRescaler, waitCh)
				break
			}
		}
	}
	s.mu.Lock()
	rErr := s.rescaleErr
	s.mu.Unlock()
	if rErr != nil {
		return rErr
	}
	if s.closed.Load() {
		return context.Canceled
	}
	s.committed.Store(true)
	return nil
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
	if s.outOffset < len(s.outRaw) {
		frame, nextOffset, err := readNextLE32OpusFrame(s.outRaw, s.outOffset)
		s.outOffset = nextOffset
		if err != nil {
			s.mu.Unlock()
			return nil, false, err
		}
		s.framesEmitted++
		s.mu.Unlock()
		return frame, true, nil
	}
	if s.rescaleErr != nil {
		err := s.rescaleErr
		s.mu.Unlock()
		return nil, false, err
	}
	if s.flushed {
		emitted := s.framesEmitted
		s.mu.Unlock()
		s.follower.record(nil, nil, int64(emitted*opusFrameDurationMs))
		return nil, false, io.EOF
	}
	if s.pumpStarted {
		s.mu.Unlock()
		return nil, false, nil
	}

	// Synchronous fallback when WaitPrebuffer was bypassed (unit tests) or rescaler does not support batch chunks.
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
					s.outFrames++
					s.framesEmitted++
				}
				emitted := s.framesEmitted
				s.mu.Unlock()
				if rescaler != nil {
					rescaler.Close()
				}
				s.follower.record(nil, nil, int64(emitted*opusFrameDurationMs))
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
				s.follower.record(err, nil, 0)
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
			for _, extra := range outPkts[1:] {
				s.outRaw = appendLE32OpusFrame(s.outRaw, extra)
			}
			s.outFrames += len(outPkts)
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

func (s *streamingRescaleStream) WaitNextFrame(ctx context.Context) error {
	for {
		if s.closed.Load() {
			return context.Canceled
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		if s.outOffset < len(s.outRaw) || s.flushed || s.rescaleErr != nil {
			err := s.rescaleErr
			s.mu.Unlock()
			return err
		}
		if !s.pumpStarted {
			s.mu.Unlock()
			if w, ok := s.inner.(OpusFrameWaiter); ok {
				return w.WaitNextFrame(ctx)
			}
			return s.inner.WaitPrebuffer(ctx, 1)
		}
		notifyCh := s.waitChLocked()
		s.mu.Unlock()

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.closedCh:
			return context.Canceled
		case <-notifyCh:
		}
	}
}

func (s *streamingRescaleStream) Close() {
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		close(s.closedCh)
		s.mu.Lock()
		stop := s.stopAfterFunc
		s.stopAfterFunc = nil
		s.outRaw = nil
		s.outOffset = 0
		s.broadcastLocked()
		var rescaler OpusFrameRescaler
		if !s.pumpRunning {
			rescaler = s.rescaler
			s.rescaler = nil
		}
		emitted := s.framesEmitted
		rescaleErr := s.rescaleErr
		s.mu.Unlock()

		if stop != nil {
			stop()
		}
		if rescaler != nil {
			rescaler.Close()
		}
		if s.follower != nil && s.committed.Load() {
			if rescaleErr != nil {
				s.follower.record(rescaleErr, nil, 0)
			} else if upErr := s.inner.UpstreamErr(); upErr != nil {
				s.follower.record(upErr, nil, 0)
			} else {
				s.follower.record(nil, nil, int64(emitted*opusFrameDurationMs))
			}
		}
		s.inner.Close()
	})
}

var (
	_ OpusStream           = (*streamingRescaleStream)(nil)
	_ OpusFrameWaiter      = (*streamingRescaleStream)(nil)
	_ bufferedFrameCounter = (*streamingRescaleStream)(nil)
)
