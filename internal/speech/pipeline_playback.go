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

	streamSynth, useStreaming := p.synth.(StreamingSynthesizer)
	prebufFrames := p.effectivePrebufferFrames()

	type chainedNextChunk struct {
		res    prefetchedChunk
		prov   *utteranceOpusProvider
		stream *sessionOpusProvider
		queued bool
	}

	var (
		wg         sync.WaitGroup
		readyCh    chan prefetchedChunk
		prefetchCh chan struct{}
		chained    *chainedNextChunk
	)
	cleanupChained := func() {
		if chained == nil {
			return
		}
		if chained.queued && chained.stream != nil {
			chained.stream.QueueNextUtterance(nil)
		}
		if chained.prov != nil {
			chained.prov.Close()
		} else {
			chained.res.closeStream()
		}
		chained = nil
	}
	defer func() {
		cleanupChained()
		sess.mu.Lock()
		sess.synthCancel = nil
		sess.preStartCancel = nil
		sess.mu.Unlock()
		preStartCancel()
		taskCancel()
		wg.Wait()
		if readyCh != nil {
			for rem := range readyCh {
				rem.closeStream()
			}
		}
	}()

	synthesizeOne := func(openCtx, prebufCtx context.Context, chunkReq SynthesisRequest) prefetchedChunk {
		if useStreaming {
			st, cacheHit, err := streamSynth.SynthesizeStream(openCtx, chunkReq)
			if err != nil {
				return prefetchedChunk{err: err}
			}
			if err := st.WaitPrebuffer(prebufCtx, prebufFrames); err != nil {
				st.Close()
				return prefetchedChunk{err: err}
			}
			return prefetchedChunk{
				stream:   st,
				cacheHit: cacheHit,
			}
		}
		opusBlob, cacheHit, err := p.synth.Synthesize(prebufCtx, chunkReq)
		return prefetchedChunk{
			opusBlob: opusBlob,
			cacheHit: cacheHit,
			err:      err,
		}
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

	startPrefetchWorker := func() {
		if len(chunks) < 2 || readyCh != nil {
			return
		}
		readyCh = make(chan prefetchedChunk, 1)
		prefetchCh = make(chan struct{}, len(chunks))
		wg.Go(func() {
			defer close(readyCh)
			for idx := 1; idx < len(chunks); idx++ {
				select {
				case <-prefetchCh:
				case <-taskCtx.Done():
					return
				}
				if taskCtx.Err() != nil || sess.skipGen.Load() != startSkipGen {
					return
				}
				chunkReq := task.Request
				chunkReq.Text = chunks[idx]
				res := synthesizeOne(taskCtx, taskCtx, chunkReq)
				select {
				case readyCh <- res:
				case <-taskCtx.Done():
					res.closeStream()
					return
				}
				if res.err != nil {
					return
				}
			}
		})
	}

	for idx, chunkText := range chunks {
		activeCtx := taskCtx
		if idx == 0 {
			activeCtx = preStartCtx
		}
		if activeCtx.Err() != nil {
			cleanupChained()
			if requeueIfDraining(activeCtx.Err()) {
				return nil
			}
			return activeCtx.Err()
		}
		if sess.skipGen.Load() != startSkipGen {
			cleanupChained()
			return nil
		}

		chunkReq := task.Request
		chunkReq.Text = chunkText

		var (
			res             prefetchedChunk
			prov            *utteranceOpusProvider
			stream          *sessionOpusProvider
			alreadyAttached bool
		)
		if chained != nil {
			res = chained.res
			prov = chained.prov
			stream = chained.stream
			alreadyAttached = chained.queued
			chained = nil
		} else if idx == 0 {
			// Synthesize chunk 0 directly on the playOne goroutine: open upstream with taskCtx
			// (so post-commit BeginDrain cannot abort in-flight slices) while gating prebuffer wait
			// on preStartCtx (so pre-commit BeginDrain cancels and requeues cleanly).
			res = synthesizeOne(taskCtx, preStartCtx, chunkReq)
		} else {
			select {
			case <-activeCtx.Done():
				return activeCtx.Err()
			case got, ok := <-readyCh:
				if !ok {
					if sess.skipGen.Load() != startSkipGen {
						return nil
					}
					return activeCtx.Err()
				}
				res = got
			}
		}

		releaseCurrent := func() {
			if alreadyAttached && stream != nil {
				stream.QueueNextUtterance(nil)
			}
			if prov != nil {
				prov.Close()
			} else {
				res.closeStream()
			}
		}

		if sess.skipGen.Load() != startSkipGen {
			releaseCurrent()
			return nil
		}
		if res.err != nil {
			releaseCurrent()
			if requeueIfDraining(res.err) {
				return nil
			}
			return fmt.Errorf("synthesize: %w", res.err)
		}

		if !alreadyAttached {
			stream = p.waitForVoiceReady(activeCtx, sess)
			if stream == nil {
				releaseCurrent()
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
				releaseCurrent()
				return nil
			}
			startedPlayback = true
			startPrefetchWorker()
		}

		var (
			streamedLive   bool
			bufferedFrames int
		)
		if res.stream != nil {
			frames, finished := res.stream.TotalFrames()
			streamedLive = !finished
			bufferedFrames = frames
		}
		p.logger.Debug("playing tts utterance",
			slog.String("guild_id", sess.guildID.String()),
			slog.String("provider", chunkReq.Provider),
			slog.Bool("cache_hit", res.cacheHit),
			slog.Bool("streamed", streamedLive),
			slog.Int("buffered_frames", bufferedFrames),
			slog.Int("bytes", len(res.opusBlob)),
			slog.Bool("chained", alreadyAttached),
		)

		if !alreadyAttached {
			if prov == nil {
				if res.stream != nil {
					prov = newStreamingUtteranceOpusProvider(res.stream)
				} else {
					prov = newUtteranceOpusProvider(res.opusBlob)
				}
			}
			prov.MarkPlaybackStarted(time.Now())
			stream.SetUtterance(prov)
		}

		hasNext := prefetchCh != nil && idx+1 < len(chunks)
		isFinalChunk := idx == len(chunks)-1
		var (
			nextLead    time.Duration
			onPrefetch  func()
			nextReadyCh <-chan prefetchedChunk
			onNextReady func(prefetchedChunk)
		)
		if hasNext {
			effSpeed := chunkReq.SpeedScale
			if chunkReq.SpeedBoostMultiplier > 1.0 && utf8.RuneCountInString(chunks[idx+1]) >= minBurstBoostRunes {
				effSpeed = ClampSpeedScale(effSpeed * chunkReq.SpeedBoostMultiplier)
			}
			nextLead = prefetchLeadForChunk(chunkReq.Provider, useStreaming, chunks[idx+1], effSpeed)
			onPrefetch = func() {
				select {
				case prefetchCh <- struct{}{}:
				default:
				}
			}
			nextReadyCh = readyCh
			curStream := stream
			onNextReady = func(got prefetchedChunk) {
				c := &chainedNextChunk{res: got}
				if got.err == nil && sess.skipGen.Load() == startSkipGen && sess.getStream() == curStream && !curStream.closed.Load() {
					var nextProv *utteranceOpusProvider
					if got.stream != nil {
						nextProv = newStreamingUtteranceOpusProvider(got.stream)
					} else {
						nextProv = newUtteranceOpusProvider(got.opusBlob)
					}
					nextProv.MarkPlaybackStarted(time.Now())
					c.prov = nextProv
					c.stream = curStream
					c.queued = curStream.QueueNextUtterance(nextProv)
				}
				chained = c
			}
		} else if isFinalChunk && !p.draining.Load() {
			if nextCb := p.getOnNextQueuedTask(); nextCb != nil {
				if useStreaming {
					nextLead = streamingChunkPrefetchLead
				} else {
					nextLead = chunkPrefetchLead
				}
				onPrefetch = func() {
					if p.draining.Load() || sess.skipGen.Load() != startSkipGen {
						return
					}
					if nextTask, ok := sess.queue.Peek(); ok {
						go nextCb(sess.guildID, nextTask)
					}
				}
			}
		}

		if err := p.waitChunkPlayback(taskCtx, sess, startSkipGen, chunkReq.Provider, chunkText, res, prov, nextLead, onPrefetch, nextReadyCh, onNextReady); err != nil {
			return err
		}

		if sess.skipGen.Load() != startSkipGen {
			return nil
		}

		// Non-final chunks of the same message transition seamlessly without a 160ms sleep or
		// SpeakingFlagNone reset (the TTS audio already includes natural post_phoneme_length).
		if !isFinalChunk {
			continue
		}

		// Final chunk: allow audioSender to transmit 5x 20ms silence frames (0xF8, 0xFF, 0xFE)
		// and SpeakingFlagNone before finishing. During deploy drain on the final chunk,
		// additionally wait for SpeakingFlagNone confirmation + jitter tail.
		if p.draining.Load() {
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

		checkInterval := min(consumerCap, upstreamCap) / 4
		if checkInterval < 20*time.Millisecond {
			checkInterval = 20 * time.Millisecond
		}
		if checkInterval > 500*time.Millisecond {
			checkInterval = 500 * time.Millisecond
		}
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

	for {
		select {
		case <-taskCtx.Done():
			prov.Skip()
			prov.Close()
			return taskCtx.Err()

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
				prov.Skip()
				prov.Close()
				return fmt.Errorf("speech: playback timed out after %s without audio consumption (voice/DAVE may be stalled)", consumerCap)
			}
			if upstreamCh != nil {
				if _, upDone := res.stream.TotalFrames(); !upDone {
					lastUp := time.Unix(0, res.stream.LastUpstreamProgressUnixNano())
					if lastUp.Before(playbackStartedAt) {
						lastUp = playbackStartedAt
					}
					if now.Sub(lastUp) > upstreamCap {
						prov.Skip()
						prov.Close()
						return fmt.Errorf("speech: streaming synthesis stalled for %s without new frames", upstreamCap)
					}
				}
			}

		case <-maxTimerCh:
			prov.Skip()
			prov.Close()
			return fmt.Errorf("speech: streaming playback timed out after %s max duration", p.effectiveMaxPlaybackDuration())

		case <-pbTimerCh:
			prov.Skip()
			prov.Close()
			return fmt.Errorf("speech: playback timed out after %s (voice/DAVE may be stalled)", bufferedWait)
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
