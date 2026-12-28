package speech

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
	"unicode/utf8"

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
	stream   OpusStream
	cacheHit bool
	err      error
}

func (c prefetchedChunk) closeStream() {
	if c.stream != nil {
		c.stream.Close()
	}
}

func prefetchLeadForChunk(provider string, streamingSynth bool, nextChunkText string, speedScale float64) time.Duration {
	if streamingSynth && provider == ProviderVoicevox {
		return streamingChunkPrefetchLead
	}
	if provider == ProviderOpenJTalk {
		return chunkPrefetchLead
	}
	effSpeed := ClampSpeedScale(speedScale)
	nextRunes := utf8.RuneCountInString(nextChunkText)
	est := 1500*time.Millisecond + time.Duration(float64(nextRunes)*60.0/effSpeed)*time.Millisecond
	if est < chunkPrefetchLead {
		return chunkPrefetchLead
	}
	if est > maxNonStreamingPrefetchLead {
		return maxNonStreamingPrefetchLead
	}
	return est
}

func (p *Pipeline) effectivePrebufferFrames() int {
	if p.prebufferFrames > 0 {
		return p.prebufferFrames
	}
	return streamPrebufferFrames
}

func (p *Pipeline) effectiveConsumerStallTimeout() time.Duration {
	if p.consumerStallTimeout > 0 {
		return p.consumerStallTimeout
	}
	vrw := p.voiceReadyWait
	if vrw <= 0 {
		vrw = defaultVoiceReadyWait
	}
	return max(vrw+5*time.Second, defaultMinConsumerStallTimeout)
}

func (p *Pipeline) effectiveUpstreamStallTimeout() time.Duration {
	if p.upstreamStallTimeout > 0 {
		return p.upstreamStallTimeout
	}
	return defaultUpstreamStallTimeout
}

func (p *Pipeline) effectiveMaxPlaybackDuration() time.Duration {
	if p.maxPlaybackDuration > 0 {
		return p.maxPlaybackDuration
	}
	return defaultMaxChunkPlaybackDuration
}

func newChunkOpusProvider(res prefetchedChunk) *utteranceOpusProvider {
	if res.stream != nil {
		return newStreamingUtteranceOpusProvider(res.stream)
	}
	return newUtteranceOpusProvider(res.opusBlob)
}

type chainedNextChunk struct {
	res    prefetchedChunk
	prov   *utteranceOpusProvider
	stream *sessionOpusProvider
	queued bool
}

func (c *chainedNextChunk) release() {
	if c == nil {
		return
	}
	if c.queued && c.stream != nil {
		c.stream.QueueNextUtterance(nil)
	}
	if c.prov != nil {
		c.prov.Close()
	} else {
		c.res.closeStream()
	}
}

// utterancePrefetcher manages single-slot lookahead synthesis and zero-gap chunk chaining
// for multi-chunk utterances while ensuring every prefetched stream is closed on skip/cancel.
type utterancePrefetcher struct {
	p            *Pipeline
	sess         *guildSession
	baseReq      SynthesisRequest
	chunks       []string
	startSkipGen uint64
	taskCtx      context.Context
	streamSynth  StreamingSynthesizer
	useStreaming bool
	prebufFrames int

	wg         sync.WaitGroup
	readyCh    chan prefetchedChunk
	prefetchCh chan struct{}
	chained    *chainedNextChunk
}

func newUtterancePrefetcher(p *Pipeline, sess *guildSession, task UtteranceTask, chunks []string, startSkipGen uint64, taskCtx context.Context) *utterancePrefetcher {
	streamSynth, useStreaming := p.synth.(StreamingSynthesizer)
	return &utterancePrefetcher{
		p:            p,
		sess:         sess,
		baseReq:      task.Request,
		chunks:       chunks,
		startSkipGen: startSkipGen,
		taskCtx:      taskCtx,
		streamSynth:  streamSynth,
		useStreaming: useStreaming,
		prebufFrames: p.effectivePrebufferFrames(),
	}
}

func (pf *utterancePrefetcher) synthesize(openCtx, prebufCtx context.Context, chunkText string) prefetchedChunk {
	req := pf.baseReq
	req.Text = chunkText
	if pf.useStreaming {
		st, cacheHit, err := pf.streamSynth.SynthesizeStream(openCtx, req)
		if err != nil {
			return prefetchedChunk{err: err}
		}
		if err := st.WaitPrebuffer(prebufCtx, pf.prebufFrames); err != nil {
			st.Close()
			return prefetchedChunk{err: err}
		}
		return prefetchedChunk{stream: st, cacheHit: cacheHit}
	}
	opusBlob, cacheHit, err := pf.p.synth.Synthesize(prebufCtx, req)
	return prefetchedChunk{opusBlob: opusBlob, cacheHit: cacheHit, err: err}
}

func (pf *utterancePrefetcher) startWorker() {
	if len(pf.chunks) < 2 || pf.readyCh != nil {
		return
	}
	pf.readyCh = make(chan prefetchedChunk, 1)
	pf.prefetchCh = make(chan struct{}, len(pf.chunks))
	pf.wg.Go(func() {
		defer close(pf.readyCh)
		for idx := 1; idx < len(pf.chunks); idx++ {
			select {
			case <-pf.prefetchCh:
			case <-pf.taskCtx.Done():
				return
			}
			if pf.taskCtx.Err() != nil || pf.sess.skipGen.Load() != pf.startSkipGen {
				return
			}
			res := pf.synthesize(pf.taskCtx, pf.taskCtx, pf.chunks[idx])
			select {
			case pf.readyCh <- res:
			case <-pf.taskCtx.Done():
				res.closeStream()
				return
			}
			if res.err != nil {
				return
			}
		}
	})
}

func (pf *utterancePrefetcher) triggerNext() {
	select {
	case pf.prefetchCh <- struct{}{}:
	default:
	}
}

func (pf *utterancePrefetcher) stageChained(got prefetchedChunk, curStream *sessionOpusProvider) {
	c := &chainedNextChunk{res: got}
	if got.err == nil && pf.sess.skipGen.Load() == pf.startSkipGen && pf.sess.getStream() == curStream && !curStream.closed.Load() {
		nextProv := newChunkOpusProvider(got)
		nextProv.MarkPlaybackStarted(time.Now())
		c.prov = nextProv
		c.stream = curStream
		c.queued = curStream.QueueNextUtterance(nextProv)
	}
	pf.chained = c
}

func (pf *utterancePrefetcher) takeChained() *chainedNextChunk {
	c := pf.chained
	pf.chained = nil
	return c
}

var errChunkSkipped = errors.New("speech: chunk skipped")

func (pf *utterancePrefetcher) cleanupChained() {
	pf.chained.release()
	pf.chained = nil
}

func (pf *utterancePrefetcher) waitAndDrain() {
	pf.wg.Wait()
	if pf.readyCh != nil {
		for rem := range pf.readyCh {
			rem.closeStream()
		}
	}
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

	pf := newUtterancePrefetcher(p, sess, task, chunks, startSkipGen, taskCtx)
	defer func() {
		pf.cleanupChained()
		sess.mu.Lock()
		sess.synthCancel = nil
		sess.preStartCancel = nil
		sess.mu.Unlock()
		preStartCancel()
		taskCancel()
		pf.waitAndDrain()
	}()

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
			pf.cleanupChained()
			if requeueIfDraining(activeCtx.Err()) {
				return nil
			}
			return activeCtx.Err()
		}
		if sess.skipGen.Load() != startSkipGen {
			pf.cleanupChained()
			return nil
		}

		cur, err := pf.acquireChunk(idx, chunkText, activeCtx, preStartCtx)
		if err != nil {
			if errors.Is(err, errChunkSkipped) || sess.skipGen.Load() != startSkipGen {
				return nil
			}
			return err
		}
		if cur == nil || sess.skipGen.Load() != startSkipGen {
			cur.release()
			return nil
		}
		if cur.res.err != nil {
			cur.release()
			if requeueIfDraining(cur.res.err) {
				return nil
			}
			return fmt.Errorf("synthesize: %w", cur.res.err)
		}

		if !cur.queued {
			cur.stream = p.waitForVoiceReady(activeCtx, sess)
			if cur.stream == nil {
				cur.release()
				if requeueIfDraining(activeCtx.Err()) {
					return nil
				}
				if activeCtx.Err() != nil {
					return activeCtx.Err()
				}
				return errors.New("speech: voice opus stream not attached")
			}
		}

		if idx == 0 {
			// Commit point: detach preStartCancel under sess.mu before checking p.draining.
			// Once committed, ALL chunks of this message play through to completion before drain returns.
			sess.mu.Lock()
			sess.preStartCancel = nil
			sess.mu.Unlock()
			if requeueIfDraining(nil) {
				cur.release()
				return nil
			}
			startedPlayback = true
			pf.startWorker()
		}

		p.logPlayingChunk(sess, task.Request.Provider, cur)
		if !cur.queued {
			if cur.prov == nil {
				cur.prov = newChunkOpusProvider(cur.res)
			}
			cur.prov.MarkPlaybackStarted(time.Now())
			cur.stream.SetUtterance(cur.prov)
		}

		isFinalChunk := idx == len(chunks)-1
		nextLead, onPrefetch, nextReadyCh, onNextReady := p.prepareNextChunkPrefetch(sess, task.Request, chunks, idx, startSkipGen, pf, cur.stream)
		if err := p.waitChunkPlayback(taskCtx, sess, startSkipGen, task.Request.Provider, chunkText, cur.res, cur.prov, nextLead, onPrefetch, nextReadyCh, onNextReady); err != nil {
			return err
		}
		if sess.skipGen.Load() != startSkipGen {
			return nil
		}
		if !isFinalChunk {
			// Non-final chunks transition seamlessly without a 160ms sleep or SpeakingFlagNone reset.
			continue
		}

		// Final chunk: allow audioSender to transmit 5x 20ms silence frames and SpeakingFlagNone.
		if p.draining.Load() {
			if err := p.waitDrainSilenceFlush(taskCtx, sess, cur.stream); err != nil {
				return err
			}
			continue
		}
		if grace := p.silenceFn(); grace > 0 && !sleepCtx(taskCtx, grace) {
			return taskCtx.Err()
		}
	}
	return nil
}

func (pf *utterancePrefetcher) acquireChunk(idx int, chunkText string, activeCtx, preStartCtx context.Context) (*chainedNextChunk, error) {
	if c := pf.takeChained(); c != nil {
		return c, nil
	}
	if idx == 0 {
		// Synthesize chunk 0 directly on the playOne goroutine: open upstream with taskCtx
		// (so post-commit BeginDrain cannot abort in-flight slices) while gating prebuffer wait
		// on preStartCtx (so pre-commit BeginDrain cancels and requeues cleanly).
		return &chainedNextChunk{res: pf.synthesize(pf.taskCtx, preStartCtx, chunkText)}, nil
	}
	select {
	case <-activeCtx.Done():
		return nil, activeCtx.Err()
	case got, ok := <-pf.readyCh:
		if !ok {
			if pf.sess.skipGen.Load() != pf.startSkipGen {
				return nil, errChunkSkipped
			}
			return nil, activeCtx.Err()
		}
		return &chainedNextChunk{res: got}, nil
	}
}

func (p *Pipeline) logPlayingChunk(sess *guildSession, provider string, cur *chainedNextChunk) {
	var (
		streamedLive   bool
		bufferedFrames int
	)
	if cur.res.stream != nil {
		frames, finished := cur.res.stream.TotalFrames()
		streamedLive = !finished
		bufferedFrames = frames
	}
	p.logger.Debug("playing tts utterance",
		slog.String("guild_id", sess.guildID.String()),
		slog.String("provider", provider),
		slog.Bool("cache_hit", cur.res.cacheHit),
		slog.Bool("streamed", streamedLive),
		slog.Int("buffered_frames", bufferedFrames),
		slog.Int("bytes", len(cur.res.opusBlob)),
		slog.Bool("chained", cur.queued),
	)
}

func (p *Pipeline) prepareNextChunkPrefetch(
	sess *guildSession,
	baseReq SynthesisRequest,
	chunks []string,
	idx int,
	startSkipGen uint64,
	pf *utterancePrefetcher,
	curStream *sessionOpusProvider,
) (time.Duration, func(), <-chan prefetchedChunk, func(prefetchedChunk)) {
	if pf.prefetchCh != nil && idx+1 < len(chunks) {
		effSpeed := baseReq.SpeedScale
		if baseReq.SpeedBoostMultiplier > 1.0 && utf8.RuneCountInString(chunks[idx+1]) >= minBurstBoostRunes {
			effSpeed = ClampSpeedScale(effSpeed * baseReq.SpeedBoostMultiplier)
		}
		nextLead := prefetchLeadForChunk(baseReq.Provider, pf.useStreaming, chunks[idx+1], effSpeed)
		return nextLead, pf.triggerNext, pf.readyCh, func(got prefetchedChunk) {
			pf.stageChained(got, curStream)
		}
	}
	if idx == len(chunks)-1 && !p.draining.Load() {
		if nextCb := p.getOnNextQueuedTask(); nextCb != nil {
			nextLead := chunkPrefetchLead
			if pf.useStreaming {
				nextLead = streamingChunkPrefetchLead
			}
			return nextLead, func() {
				if p.draining.Load() || sess.skipGen.Load() != startSkipGen {
					return
				}
				if nextTask, ok := sess.queue.Peek(); ok {
					go nextCb(sess.guildID, nextTask)
				}
			}, nil, nil
		}
	}
	return 0, nil, nil, nil
}

func (p *Pipeline) waitChunkPlayback(
	taskCtx context.Context,
	sess *guildSession,
	startSkipGen uint64,
	provider string,
	chunkText string,
	res prefetchedChunk,
	prov *utteranceOpusProvider,
	nextLead time.Duration,
	onPrefetch func(),
	nextReadyCh <-chan prefetchedChunk,
	onNextReady func(prefetchedChunk),
) error {
	var (
		prefetchTimer   *time.Timer
		prefetchTimerCh <-chan time.Time
		prefetchSent    bool
		prefetchArmed   bool
	)
	stopPrefetchTimer := func() {
		if prefetchTimer != nil {
			prefetchTimer.Stop()
			prefetchTimer = nil
			prefetchTimerCh = nil
		}
	}
	defer stopPrefetchTimer()

	sendPrefetch := func() {
		if onPrefetch == nil || prefetchSent || sess.skipGen.Load() != startSkipGen {
			return
		}
		prefetchSent = true
		onPrefetch()
	}

	armPrefetchFromRemaining := func(remDur time.Duration) {
		if onPrefetch == nil || prefetchArmed || prefetchSent {
			return
		}
		prefetchArmed = true
		if remDur <= nextLead {
			sendPrefetch()
			return
		}
		prefetchTimer = time.NewTimer(remDur - nextLead)
		prefetchTimerCh = prefetchTimer.C
	}

	var (
		upstreamCh   <-chan struct{}
		pbTimer      *time.Timer
		pbTimerCh    <-chan time.Time
		maxTimer     *time.Timer
		maxTimerCh   <-chan time.Time
		stallTicker  *time.Ticker
		stallTickCh  <-chan time.Time
		consumerCap  time.Duration
		upstreamCap  time.Duration
		bufferedWait time.Duration
	)
	playbackStartedAt := time.Now()
	if res.stream != nil {
		upstreamCh = res.stream.UpstreamDone()
		consumerCap = p.effectiveConsumerStallTimeout()
		upstreamCap = p.effectiveUpstreamStallTimeout()
		maxCap := p.effectiveMaxPlaybackDuration()
		maxTimer = time.NewTimer(maxCap)
		maxTimerCh = maxTimer.C
		defer maxTimer.Stop()

		checkInterval := min(max(min(consumerCap, upstreamCap)/4, 20*time.Millisecond), 500*time.Millisecond)
		stallTicker = time.NewTicker(checkInterval)
		stallTickCh = stallTicker.C
		defer stallTicker.Stop()
	} else {
		estDur := time.Duration(CountLE32OpusFrames(res.opusBlob)) * voice.OpusFrameSizeMs * time.Millisecond
		armPrefetchFromRemaining(estDur)

		bufferedWait = defaultPlaybackTimeout(res.opusBlob)
		if p.playbackTimeoutFn != nil {
			bufferedWait = p.playbackTimeoutFn(res.opusBlob)
		}
		pbTimer = time.NewTimer(bufferedWait)
		pbTimerCh = pbTimer.C
		defer pbTimer.Stop()
	}

	abortProv := func(err error) error {
		prov.Skip()
		prov.Close()
		return err
	}

	for {
		select {
		case <-taskCtx.Done():
			return abortProv(taskCtx.Err())

		case <-prov.Done():
			if underruns := prov.UnderrunTicks(); underruns > 0 {
				p.logger.Warn("tts stream playback underrun",
					slog.String("guild_id", sess.guildID.String()),
					slog.String("provider", provider),
					slog.Int("chunk_runes", utf8.RuneCountInString(chunkText)),
					slog.Int64("underrun_ticks", underruns),
					slog.Int64("played_frames", prov.PlayedFrames()),
				)
				if obs, ok := p.synth.(UnderrunObserver); ok {
					obs.ObserveStreamUnderrun(provider)
				}
			}
			if streamErr := prov.StreamErr(); streamErr != nil && sess.skipGen.Load() == startSkipGen {
				return fmt.Errorf("stream playback: %w", streamErr)
			}
			sendPrefetch()
			return nil

		case got, ok := <-nextReadyCh:
			nextReadyCh = nil
			if ok && onNextReady != nil {
				onNextReady(got)
			}

		case <-upstreamCh:
			upstreamCh = nil
			if onPrefetch != nil && !prefetchArmed && res.stream.UpstreamErr() == nil {
				totalFrames, _ := res.stream.TotalFrames()
				remFrames := max(0, totalFrames-int(prov.PlayedFrames()))
				remDur := time.Duration(remFrames) * voice.OpusFrameSizeMs * time.Millisecond
				armPrefetchFromRemaining(remDur)
			}

		case <-prefetchTimerCh:
			prefetchTimerCh = nil
			sendPrefetch()

		case <-stallTickCh:
			now := time.Now()
			lastConsumed := time.Unix(0, prov.LastConsumedUnixNano())
			if now.Sub(lastConsumed) > consumerCap {
				return abortProv(fmt.Errorf("speech: playback timed out after %s without audio consumption (voice/DAVE may be stalled)", consumerCap))
			}
			if upstreamCh != nil {
				if _, upDone := res.stream.TotalFrames(); !upDone {
					lastUp := time.Unix(0, res.stream.LastUpstreamProgressUnixNano())
					if lastUp.Before(playbackStartedAt) {
						lastUp = playbackStartedAt
					}
					if now.Sub(lastUp) > upstreamCap {
						return abortProv(fmt.Errorf("speech: streaming synthesis stalled for %s without new frames", upstreamCap))
					}
				}
			}

		case <-maxTimerCh:
			return abortProv(fmt.Errorf("speech: streaming playback timed out after %s max duration", p.effectiveMaxPlaybackDuration()))

		case <-pbTimerCh:
			return abortProv(fmt.Errorf("speech: playback timed out after %s (voice/DAVE may be stalled)", bufferedWait))
		}
	}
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
	} else if grace := p.silenceFn(); grace > 0 && !sleepCtx(ctx, grace) {
		return ctx.Err()
	}
	if p.drainTailFn != nil {
		if tail := p.drainTailFn(); tail > 0 && !sleepCtx(ctx, tail) {
			return ctx.Err()
		}
	}
	return nil
}

func (p *Pipeline) waitForVoiceReady(ctx context.Context, sess *guildSession) *sessionOpusProvider {
	checkState := func() (stream *sessionOpusProvider, ready bool, waitMore bool, davePending bool) {
		// Snapshot phase, stream, and conn atomically under p.mu.RLock (lock order: p.mu -> sess.mu)
		// so a concurrent forced move or 4006 recovery cannot interleave connPhaseConnecting + setStream(nil) in between.
		p.mu.RLock()
		transitioning := sess.isTransitioning()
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
			// Waiting for phase transition to finish: block purely on channel notify (0 polling).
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
