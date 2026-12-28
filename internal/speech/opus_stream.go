package speech

import (
	"encoding/binary"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo/voice"
)

const (
	// maxStreamingUnderrunSilenceTicks emits up to 500ms (25 * 20ms) of Opus silence frames
	// during a brief mid-stream underrun to hold SpeakingFlagMicrophone steady before letting
	// resilientAudioSender drop to SpeakingFlagNone while waiting for the next slice.
	maxStreamingUnderrunSilenceTicks = 25
	// rebufferResumeFrames requires 120ms (6 * 20ms) of buffered frames (or upstream EOF)
	// before resuming speech after a streaming underrun so 1-frame bursts do not stutter.
	rebufferResumeFrames = 6
	// maxRebufferHoldTicks bounds underrun rebuffer hysteresis at 200ms (10 * 20ms) so slow
	// trickle streams still make forward progress instead of stalling indefinitely.
	maxRebufferHoldTicks = 10
)

// bufferedFrameCounter is an optional OpusStream extension reporting unread buffered frames
// directly (used by streamingRescaleStream for accurate underrun recovery hysteresis).
type bufferedFrameCounter interface {
	BufferedFrames() int
}

// utteranceOpusProvider reads 4-byte little-endian length-prefixed Opus frames directly
// from opusBlob (or progressively from an OpusStream) without allocating bytes.Reader or voice.OpusReader.
// Always returns plain io.EOF on normal completion or skip so disgo's defaultAudioSender
// emits 5 Opus silence frames and SpeakingFlagNone cleanly without log spam.
type utteranceOpusProvider struct {
	data   []byte
	offset int

	stream            OpusStream
	consecUnderruns   int
	rebuffering       bool
	rebufferHoldTicks int
	playedFrames      atomic.Int64
	underrunTicks     atomic.Int64
	lastConsumedNano  atomic.Int64
	streamErr         atomic.Pointer[error]

	done     chan struct{}
	doneOnce sync.Once
	skipped  atomic.Bool
}

func newUtteranceOpusProvider(opusBlob []byte) *utteranceOpusProvider {
	p := &utteranceOpusProvider{
		data: opusBlob,
		done: make(chan struct{}),
	}
	p.lastConsumedNano.Store(time.Now().UnixNano())
	return p
}

func newStreamingUtteranceOpusProvider(stream OpusStream) *utteranceOpusProvider {
	p := &utteranceOpusProvider{
		stream: stream,
		done:   make(chan struct{}),
	}
	p.lastConsumedNano.Store(time.Now().UnixNano())
	return p
}

func (p *utteranceOpusProvider) MarkPlaybackStarted(now time.Time) {
	p.lastConsumedNano.Store(now.UnixNano())
}

func (p *utteranceOpusProvider) PlayedFrames() int64 {
	return p.playedFrames.Load()
}

func (p *utteranceOpusProvider) UnderrunTicks() int64 {
	return p.underrunTicks.Load()
}

func (p *utteranceOpusProvider) LastConsumedUnixNano() int64 {
	return p.lastConsumedNano.Load()
}

func (p *utteranceOpusProvider) StreamErr() error {
	if ep := p.streamErr.Load(); ep != nil {
		return *ep
	}
	return nil
}

func (p *utteranceOpusProvider) emitUnderrunTick() ([]byte, error) {
	p.underrunTicks.Add(1)
	p.consecUnderruns++
	if p.consecUnderruns <= maxStreamingUnderrunSilenceTicks {
		return voice.SilenceAudioFrame, nil
	}
	return nil, nil
}

func (p *utteranceOpusProvider) ProvideOpusFrame() ([]byte, error) {
	p.lastConsumedNano.Store(time.Now().UnixNano())
	if p.skipped.Load() {
		if p.stream != nil {
			p.stream.Close()
		}
		p.markDone()
		return nil, io.EOF
	}
	if p.stream != nil {
		if p.rebuffering {
			total, upDone := p.stream.TotalFrames()
			if !upDone {
				avail := total - int(p.playedFrames.Load())
				if bc, ok := p.stream.(bufferedFrameCounter); ok {
					avail = bc.BufferedFrames()
				}
				if avail < rebufferResumeFrames && p.rebufferHoldTicks < maxRebufferHoldTicks {
					p.rebufferHoldTicks++
					return p.emitUnderrunTick()
				}
			}
			p.rebuffering = false
			p.rebufferHoldTicks = 0
		}

		frame, ok, err := p.stream.TryNextFrame()
		if ok {
			p.consecUnderruns = 0
			p.playedFrames.Add(1)
			return frame, nil
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				e := err
				p.streamErr.CompareAndSwap(nil, &e)
			}
			p.stream.Close()
			p.markDone()
			return nil, io.EOF
		}
		// Temporary underrun while upstream is still producing: never return io.EOF
		// (which would detach the utterance from sessionOpusProvider).
		p.rebuffering = true
		p.rebufferHoldTicks = 0
		return p.emitUnderrunTick()
	}
	frame, nextOffset, err := readNextLE32OpusFrame(p.data, p.offset)
	p.offset = nextOffset
	if err != nil {
		p.markDone()
		return nil, err
	}
	p.playedFrames.Add(1)
	return frame, nil
}

func (p *utteranceOpusProvider) Close() {
	p.skipped.Store(true)
	if p.stream != nil {
		p.stream.Close()
	}
	p.markDone()
}

func (p *utteranceOpusProvider) Skip() {
	p.skipped.Store(true)
	if p.stream != nil {
		p.stream.Close()
	}
}

func (p *utteranceOpusProvider) Done() <-chan struct{} {
	return p.done
}

func (p *utteranceOpusProvider) markDone() {
	p.doneOnce.Do(func() {
		close(p.done)
	})
}

// wakeableOpusProvider is an optional OpusFrameProvider extension allowing AudioSender
// to park at 0 Hz / 0 CGO calls while silent, wake immediately on SetUtterance, and exit
// promptly when the provider is closed locally (e.g. during handoff teardown).
type wakeableOpusProvider interface {
	voice.OpusFrameProvider
	Wake() <-chan struct{}
	Closed() <-chan struct{}
	HasUtterance() bool
}

// silenceFlushObserver is an optional OpusFrameProvider extension notified by AudioSender
// after the trailing 5x Opus silence frames and SpeakingFlagNone have been transmitted.
type silenceFlushObserver interface {
	NotifySilenceFlushed()
}

// sessionOpusProvider is registered once per voice.Conn and swaps active utteranceOpusProvider
// instances lock-free without tearing down or recreating disgo's audioSender goroutine between chunks.
type sessionOpusProvider struct {
	closed    atomic.Bool
	closeOnce sync.Once
	closedCh  chan struct{}
	current   atomic.Pointer[utteranceOpusProvider]
	next      atomic.Pointer[utteranceOpusProvider]
	wakeCh    chan struct{}

	flushMu   sync.Mutex
	flushedCh chan struct{}
	flushed   bool
}

func newSessionOpusProvider() *sessionOpusProvider {
	ch := make(chan struct{})
	close(ch)
	return &sessionOpusProvider{
		closedCh:  make(chan struct{}),
		wakeCh:    make(chan struct{}, 1),
		flushedCh: ch,
		flushed:   true,
	}
}

func (s *sessionOpusProvider) Wake() <-chan struct{} {
	return s.wakeCh
}

func (s *sessionOpusProvider) Closed() <-chan struct{} {
	return s.closedCh
}

func (s *sessionOpusProvider) HasUtterance() bool {
	return !s.closed.Load() && (s.current.Load() != nil || s.next.Load() != nil)
}

// SilenceFlushed returns a channel closed once the audio sender finishes emitting the 5x
// trailing Opus silence frames and SpeakingFlagNone for the most recent SetUtterance.
func (s *sessionOpusProvider) SilenceFlushed() <-chan struct{} {
	s.flushMu.Lock()
	ch := s.flushedCh
	s.flushMu.Unlock()
	return ch
}

// NotifySilenceFlushed signals that trailing silence frames and SpeakingFlagNone were sent
// once no active or chained utterance remains attached.
func (s *sessionOpusProvider) NotifySilenceFlushed() {
	s.flushMu.Lock()
	if (s.current.Load() != nil || s.next.Load() != nil) && !s.closed.Load() {
		s.flushMu.Unlock()
		return
	}
	if !s.flushed && s.flushedCh != nil {
		close(s.flushedCh)
		s.flushed = true
	}
	s.flushMu.Unlock()
}

func (s *sessionOpusProvider) ProvideOpusFrame() ([]byte, error) {
	for {
		if s.closed.Load() {
			return nil, io.EOF
		}
		cur := s.current.Load()
		if cur == nil {
			return nil, io.EOF
		}
		frame, err := cur.ProvideOpusFrame()
		if err == nil {
			return frame, nil
		}
		// Current utterance finished (io.EOF or malformed): check for a chained next chunk
		// of the same message to transition seamlessly at 0ms without SpeakingFlagNone gap.
		if next := s.next.Swap(nil); next != nil && !s.closed.Load() {
			if s.current.CompareAndSwap(cur, next) {
				next.MarkPlaybackStarted(time.Now())
				continue
			}
			next.Skip()
			next.Close()
			return nil, io.EOF
		}
		// Always detach errored/finished utterances to avoid 50 Hz error loops.
		s.current.CompareAndSwap(cur, nil)
		// Close race window where QueueNextUtterance stored next between our Swap and CAS.
		if late := s.next.Swap(nil); late != nil && !s.closed.Load() {
			if s.current.CompareAndSwap(nil, late) {
				late.MarkPlaybackStarted(time.Now())
				continue
			}
			late.Skip()
			late.Close()
		}
		return nil, io.EOF
	}
}

// QueueNextUtterance stages prov to play immediately after the currently active utterance
// completes without emitting inter-chunk silence frames or toggling SpeakingFlagNone.
// Returns true if prov was accepted into the next slot (or promoted), or false if no active
// utterance is running or the provider is closed (caller retains ownership of prov on false).
func (s *sessionOpusProvider) QueueNextUtterance(prov *utteranceOpusProvider) bool {
	if prov == nil {
		if old := s.next.Swap(nil); old != nil {
			old.Skip()
			old.Close()
		}
		return false
	}
	if s.closed.Load() {
		return false
	}
	s.flushMu.Lock()
	if s.closed.Load() || s.current.Load() == nil {
		s.flushMu.Unlock()
		return false
	}
	old := s.next.Swap(prov)
	s.flushMu.Unlock()
	if old != nil && old != prov {
		old.Skip()
		old.Close()
	}
	if s.closed.Load() {
		if s.next.CompareAndSwap(prov, nil) {
			return false
		}
	}
	if s.current.Load() == nil {
		if s.next.CompareAndSwap(prov, nil) {
			return false
		}
	}
	return true
}

func (s *sessionOpusProvider) SetUtterance(prov *utteranceOpusProvider) {
	if s.closed.Load() {
		if prov != nil {
			prov.Close()
		}
		return
	}
	s.flushMu.Lock()
	if prov != nil {
		if !s.flushed && s.flushedCh != nil {
			close(s.flushedCh)
		}
		s.flushedCh = make(chan struct{})
		s.flushed = false
	}
	oldNext := s.next.Swap(nil)
	old := s.current.Swap(prov)
	s.flushMu.Unlock()
	if s.closed.Load() && prov != nil && s.current.CompareAndSwap(prov, nil) {
		prov.Skip()
		prov.Close()
		s.NotifySilenceFlushed()
	} else if prov != nil {
		// Signal AFTER Swap so a sender parking after checking HasUtterance cannot miss the wakeup.
		select {
		case s.wakeCh <- struct{}{}:
		default:
		}
	}
	if oldNext != nil && oldNext != prov {
		oldNext.Skip()
		oldNext.Close()
	}
	if old != nil {
		old.Skip()
		old.Close()
	}
}

func (s *sessionOpusProvider) SkipCurrent() {
	if next := s.next.Swap(nil); next != nil {
		next.Skip()
		next.Close()
	}
	if cur := s.current.Load(); cur != nil {
		cur.Skip()
	}
}

func (s *sessionOpusProvider) Close() {
	s.closed.Store(true)
	if next := s.next.Swap(nil); next != nil {
		next.Skip()
		next.Close()
	}
	if cur := s.current.Swap(nil); cur != nil {
		cur.Skip()
		cur.Close()
	}
	s.NotifySilenceFlushed()
	s.closeOnce.Do(func() {
		close(s.closedCh)
	})
}

func defaultPlaybackTimeout(opusBlob []byte) time.Duration {
	frames := CountLE32OpusFrames(opusBlob)
	return time.Duration(frames)*voice.OpusFrameSizeMs*time.Millisecond + 15*time.Second
}

// readNextLE32OpusFrame reads the next 4-byte LE length-prefixed Opus packet from buf at offset.
// Returns (nil, offset, io.EOF) at end of buffer, or (nil, len(buf), io.ErrUnexpectedEOF) on corrupt framing.
func readNextLE32OpusFrame(buf []byte, offset int) ([]byte, int, error) {
	if offset >= len(buf) {
		return nil, offset, io.EOF
	}
	if offset+4 > len(buf) {
		return nil, len(buf), io.ErrUnexpectedEOF
	}
	pktLen := int(binary.LittleEndian.Uint32(buf[offset : offset+4]))
	offset += 4
	if pktLen <= 0 || pktLen > maxOpusPacketBytes || offset+pktLen > len(buf) {
		return nil, len(buf), io.ErrUnexpectedEOF
	}
	frame := buf[offset : offset+pktLen : offset+pktLen]
	return frame, offset + pktLen, nil
}

// CountLE32OpusFrames counts valid 4-byte LE length-prefixed Opus packets inside blob.
func CountLE32OpusFrames(blob []byte) int {
	offset := 0
	frames := 0
	for offset+4 <= len(blob) {
		pktLen := int(binary.LittleEndian.Uint32(blob[offset : offset+4]))
		offset += 4
		if pktLen <= 0 || pktLen > maxOpusPacketBytes || offset+pktLen > len(blob) {
			break
		}
		offset += pktLen
		frames++
	}
	return frames
}

// trimBytesCap releases excess backing-array capacity when significantly over-allocated
// so queued/cached Opus blobs do not pin multi-x headroom under GOMEMLIMIT=64MiB.
func trimBytesCap(out []byte) []byte {
	if cap(out) > len(out)*3/2 && cap(out)-len(out) > 4096 {
		trimmed := make([]byte, len(out))
		copy(trimmed, out)
		return trimmed
	}
	return out
}
