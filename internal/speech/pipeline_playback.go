package speech

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/disgoorg/disgo/voice"
)

func (p *Pipeline) runSessionWorker(ctx context.Context, sess *guildSession) {
	for {
		task, ok := sess.queue.WaitOrStop(ctx, p.drainCh)
		if !ok {
			return
		}
		// Evaluate remaining queued messages once per message so all chunks share the same speed boost.
		pending := sess.queue.Len()
		task.Request.SpeedBoostMultiplier = BurstSpeedBoostMultiplier(pending)
		if err := p.playOne(ctx, sess, task); err != nil && !errors.Is(err, context.Canceled) {
			p.logger.Error("tts playback failed",
				slog.String("guild_id", sess.guildID.String()),
				slog.Any("err", err),
			)
		}
		if p.draining.Load() {
			return
		}
	}
}

type prefetchedChunk struct {
	opusBlob []byte
	cacheHit bool
	err      error
}

func (p *Pipeline) playOne(ctx context.Context, sess *guildSession, task UtteranceTask) error {
	chunks := task.Chunks
	if len(chunks) == 0 && task.Request.Text != "" {
		chunks = []string{task.Request.Text}
	}
	if len(chunks) == 0 {
		return nil
	}
	startSkipGen := sess.skipGen.Load()

	taskCtx, taskCancel := context.WithCancel(WithTelemetryGuildID(ctx, sess.guildID.String()))
	preStartCtx, preStartCancel := context.WithCancel(taskCtx)
	sess.mu.Lock()
	sess.synthCancel = taskCancel
	sess.preStartCancel = preStartCancel
	sess.mu.Unlock()
	if p.draining.Load() {
		preStartCancel()
	}

	var wg sync.WaitGroup
	defer func() {
		sess.mu.Lock()
		sess.synthCancel = nil
		sess.preStartCancel = nil
		sess.mu.Unlock()
		preStartCancel()
		taskCancel()
		wg.Wait()
	}()

	var (
		ready      <-chan prefetchedChunk
		prefetchCh chan struct{}
	)
	if len(chunks) >= 2 {
		ch := make(chan prefetchedChunk, 1)
		prefetchCh = make(chan struct{}, len(chunks))
		ready = ch
		wg.Go(func() {
			defer close(ch)
			for idx, chunkText := range chunks {
				if idx > 0 {
					select {
					case <-prefetchCh:
					case <-taskCtx.Done():
						return
					}
				}
				synthCtx := taskCtx
				if idx == 0 {
					synthCtx = preStartCtx
				}
				if synthCtx.Err() != nil || sess.skipGen.Load() != startSkipGen {
					return
				}
				chunkReq := task.Request
				chunkReq.Text = chunkText
				opusBlob, cacheHit, err := p.synth.Synthesize(synthCtx, chunkReq)
				res := prefetchedChunk{
					opusBlob: opusBlob,
					cacheHit: cacheHit,
					err:      err,
				}
				select {
				case ch <- res:
				case <-synthCtx.Done():
					return
				}
				if err != nil {
					return
				}
			}
		})
	}

	startedPlayback := false
	requeueIfDraining := func(err error) bool {
		if startedPlayback || !p.draining.Load() || ctx.Err() != nil || sess.skipGen.Load() != startSkipGen {
			return false
		}
		if err != nil && !errors.Is(err, context.Canceled) && preStartCtx.Err() == nil {
			return false
		}
		sess.queue.PushFront(task)
		return true
	}

	for idx, chunkText := range chunks {
		activeCtx := taskCtx
		if idx == 0 {
			activeCtx = preStartCtx
		}
		if activeCtx.Err() != nil {
			if requeueIfDraining(activeCtx.Err()) {
				return nil
			}
			return activeCtx.Err()
		}
		if sess.skipGen.Load() != startSkipGen {
			return nil
		}

		chunkReq := task.Request
		chunkReq.Text = chunkText

		var res prefetchedChunk
		if ready != nil {
			select {
			case <-activeCtx.Done():
				if requeueIfDraining(activeCtx.Err()) {
					return nil
				}
				return activeCtx.Err()
			case got, ok := <-ready:
				if !ok {
					if sess.skipGen.Load() != startSkipGen {
						return nil
					}
					if requeueIfDraining(activeCtx.Err()) {
						return nil
					}
					return activeCtx.Err()
				}
				res = got
			}
		} else {
			res.opusBlob, res.cacheHit, res.err = p.synth.Synthesize(activeCtx, chunkReq)
		}

		if sess.skipGen.Load() != startSkipGen {
			return nil
		}
		if res.err != nil {
			if requeueIfDraining(res.err) {
				return nil
			}
			return fmt.Errorf("synthesize: %w", res.err)
		}

		stream := p.waitForVoiceReady(activeCtx, sess)
		if stream == nil {
			if requeueIfDraining(activeCtx.Err()) {
				return nil
			}
			if activeCtx.Err() != nil {
				return activeCtx.Err()
			}
			return errors.New("speech: voice opus stream not attached")
		}

		if idx == 0 {
			// Commit point: detach preStartCancel under sess.mu before checking p.draining.
			// Once committed, ALL chunks of this message play through to completion before drain returns.
			sess.mu.Lock()
			sess.preStartCancel = nil
			sess.mu.Unlock()
			if requeueIfDraining(nil) {
				return nil
			}
			startedPlayback = true
		}

		p.logger.Debug("playing tts utterance",
			slog.String("guild_id", sess.guildID.String()),
			slog.String("provider", chunkReq.Provider),
			slog.Bool("cache_hit", res.cacheHit),
			slog.Int("bytes", len(res.opusBlob)),
		)

		prov := newUtteranceOpusProvider(res.opusBlob)
		stream.SetUtterance(prov)

		// Just-in-time prefetch for chunk idx+1: wait until ~chunkPrefetchLead before chunk idx
		// finishes playing so early /skip avoids wasting CPU on unplayed chunks while preserving
		// zero inter-chunk gaps.
		var (
			prefetchTimer *time.Timer
			prefetchOnce  sync.Once
		)
		triggerNextPrefetch := func() {
			if prefetchCh == nil || idx+1 >= len(chunks) {
				return
			}
			prefetchOnce.Do(func() {
				select {
				case prefetchCh <- struct{}{}:
				default:
				}
			})
		}
		if prefetchCh != nil && idx+1 < len(chunks) {
			estDur := time.Duration(CountLE32OpusFrames(res.opusBlob)) * voice.OpusFrameSizeMs * time.Millisecond
			if estDur <= chunkPrefetchLead {
				triggerNextPrefetch()
			} else {
				prefetchTimer = time.AfterFunc(estDur-chunkPrefetchLead, triggerNextPrefetch)
			}
		}

		pbTimeout := defaultPlaybackTimeout(res.opusBlob)
		if p.playbackTimeoutFn != nil {
			pbTimeout = p.playbackTimeoutFn(res.opusBlob)
		}
		pbTimer := time.NewTimer(pbTimeout)
		select {
		case <-taskCtx.Done():
			pbTimer.Stop()
			if prefetchTimer != nil {
				prefetchTimer.Stop()
			}
			prov.Skip()
			return taskCtx.Err()
		case <-prov.Done():
			pbTimer.Stop()
			if prefetchTimer != nil {
				prefetchTimer.Stop()
			}
			if sess.skipGen.Load() == startSkipGen {
				triggerNextPrefetch()
			}
		case <-pbTimer.C:
			if prefetchTimer != nil {
				prefetchTimer.Stop()
			}
			prov.Skip()
			prov.Close()
			return fmt.Errorf("speech: playback timed out after %s (voice/DAVE may be stalled)", pbTimeout)
		}

		if sess.skipGen.Load() != startSkipGen {
			return nil
		}

		// Allow audioSender to transmit 5x 20ms silence frames (0xF8, 0xFF, 0xFE)
		// and SpeakingFlagNone before swapping or finishing. During deploy drain on the
		// final chunk, additionally wait for SpeakingFlagNone confirmation + jitter tail.
		isFinalChunk := idx == len(chunks)-1
		if isFinalChunk && p.draining.Load() {
			if err := p.waitDrainSilenceFlush(taskCtx, sess, stream); err != nil {
				return err
			}
			continue
		}

		grace := p.silenceFn()
		if grace > 0 {
			t := time.NewTimer(grace)
			select {
			case <-taskCtx.Done():
				t.Stop()
				return taskCtx.Err()
			case <-t.C:
			}
		}
	}
	return nil
}

func (p *Pipeline) waitDrainSilenceFlush(ctx context.Context, sess *guildSession, stream *sessionOpusProvider) error {
	conn := sess.getConn()
	if conn != nil && conn.UDP() != nil && stream != nil {
		maxWait := max(p.silenceFn(), 500*time.Millisecond)
		t := time.NewTimer(maxWait)
		select {
		case <-stream.SilenceFlushed():
			t.Stop()
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	} else if grace := p.silenceFn(); grace > 0 {
		t := time.NewTimer(grace)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
	if p.drainTailFn != nil {
		if tail := p.drainTailFn(); tail > 0 {
			t := time.NewTimer(tail)
			select {
			case <-ctx.Done():
				t.Stop()
				return ctx.Err()
			case <-t.C:
			}
		}
	}
	return nil
}

func (p *Pipeline) waitForVoiceReady(ctx context.Context, sess *guildSession) *sessionOpusProvider {
	checkState := func() (stream *sessionOpusProvider, ready bool, waitMore bool, davePending bool) {
		// Snapshot moving/awaitingHandoff, stream, and conn atomically under p.mu.RLock (lock order: p.mu -> sess.mu)
		// so a concurrent forced move or 4006 recovery cannot interleave moving=true + setStream(nil) in between.
		p.mu.RLock()
		transitioning := sess.moving || sess.awaitingHandoff
		st := sess.getStream()
		conn := sess.getConn()
		p.mu.RUnlock()
		if transitioning {
			return nil, false, true, false
		}
		if st == nil {
			return nil, false, false, false
		}
		if conn != nil && conn.UDP() != nil && !isVoiceConnReady(conn) {
			return nil, false, true, true
		}
		return st, true, false, false
	}

	if st, ok, _, _ := checkState(); ok {
		return st
	}
	maxWait := p.voiceReadyWait
	if maxWait <= 0 {
		maxWait = defaultVoiceReadyWait
	}
	deadline := time.Now().Add(maxWait)
	daveBackoff := 15 * time.Millisecond
	const maxDaveBackoff = 50 * time.Millisecond

	for {
		// Subscribe BEFORE checking state so a concurrent notifyReady() cannot be missed.
		waitCh := sess.readyWaitCh()
		st, ok, waitMore, davePending := checkState()
		if ok {
			return st
		}
		if !waitMore {
			return nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}

		if !davePending {
			// Waiting for moving/awaitingHandoff to finish: block purely on channel notify (0 polling).
			timer := time.NewTimer(remaining)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil
			case <-waitCh:
				timer.Stop()
				daveBackoff = 15 * time.Millisecond
			case <-timer.C:
				st, ok, _, _ := checkState()
				if ok {
					return st
				}
				return nil
			}
			continue
		}

		// Waiting for DAVE handshake completion: backoff 15ms -> 30ms -> 50ms to reduce CGO calls.
		sleepDur := min(daveBackoff, remaining)
		timer := time.NewTimer(sleepDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-waitCh:
			timer.Stop()
		case <-timer.C:
			if daveBackoff < maxDaveBackoff {
				daveBackoff = min(daveBackoff*2, maxDaveBackoff)
			}
		}
	}
	if st, ok, _, _ := checkState(); ok {
		return st
	}
	return nil
}
