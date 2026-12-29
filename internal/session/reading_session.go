package session

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

const (
	maxRecentActors   = 512
	maxRecentTextHash = 512
	maxSeenMsgHashes  = 128
	dictCacheTTL      = 5 * time.Second
)

type actorKey struct {
	platform string
	id       string
}

// ReadingSessionMetrics tracks privacy-safe counters (zero message text) for observability and testing.
type ReadingSessionMetrics struct {
	Enqueued        int64
	Played          int64
	DroppedNoClient int64
	DroppedFiltered int64
	DroppedCooldown int64
	DroppedDedup    int64
	DroppedQueueCap int64
	DroppedWaitTTL  int64
	ModCancelled    int64
	SynthErrors     int64
}

type queuedUtterance struct {
	msg        InboundMessage
	chunks     []string
	enqueuedAt time.Time
}

// ReadingSessionConfig configures a platform-agnostic ReadingSession.
type ReadingSessionConfig struct {
	Key         SessionKey
	WorkspaceID string
	Mode        SessionMode
	Synth       speech.Synthesizer
	Sink        AudioSink
	Resolver    SpeakerResolver
	Store       store.WorkspaceStore
	Policy      QueuePolicy
	Now         func() time.Time
	Logger      *slog.Logger
}

// ReadingSession orchestrates text normalization (PR #80 URLPolicyStrip), Pre-TTS Shedding
// (bounded normal + priority queues, wait TTL, per-actor cooldown, SHA-256 burst dedup),
// speaker resolution, canonical TTS synthesis, AudioSink playback, and moderation cancellation.
//
// Privacy invariant: RawText and DisplayName are NEVER logged or persisted.
type ReadingSession struct {
	key         SessionKey
	workspaceID string
	mode        SessionMode
	synth       speech.Synthesizer
	streamSynth speech.StreamingSynthesizer
	sink        AudioSink
	resolver    SpeakerResolver
	store       store.WorkspaceStore
	nowFn       func() time.Time
	logger      *slog.Logger

	mu             sync.Mutex
	policy         QueuePolicy
	normalQueue    []queuedUtterance
	priorityQueue  []queuedUtterance
	actorLastAt    map[actorKey]time.Time
	textHashLastAt map[[32]byte]time.Time
	seenMsgRing    []string
	seenMsgHead    int
	seenMsgCount   int
	seenMsgSet     map[string]struct{}
	signalCh       chan struct{}
	closed         bool
	draining       bool
	started        bool

	currentSeq    uint64
	currentSource string
	currentMsgID  string
	currentActor  string
	currentStop   context.CancelFunc

	dictMu      sync.Mutex
	dictRules   []speech.DictRule
	dictFetched time.Time
	dictWSID    string

	ctx    context.Context
	cancel context.CancelFunc
	doneCh chan struct{}

	seqGen atomic.Uint64

	enqueued        atomic.Int64
	played          atomic.Int64
	droppedNoClient atomic.Int64
	droppedFiltered atomic.Int64
	droppedCooldown atomic.Int64
	droppedDedup    atomic.Int64
	droppedQueueCap atomic.Int64
	droppedWaitTTL  atomic.Int64
	modCancelled    atomic.Int64
	synthErrors     atomic.Int64
}

func normalizeQueuePolicy(pol QueuePolicy) QueuePolicy {
	if pol.MaxQueueSize <= 0 {
		pol = DefaultLivestreamQueuePolicy()
	}
	if pol.PriorityQueueSize <= 0 {
		pol.PriorityQueueSize = 5
	}
	if pol.WaitTTL <= 0 {
		pol.WaitTTL = 15 * time.Second
	}
	if pol.PriorityWaitTTL <= 0 {
		pol.PriorityWaitTTL = 60 * time.Second
	}
	if pol.BurstShortRuneCutoff <= 0 {
		pol.BurstShortRuneCutoff = 20
	}
	return pol
}

// NewReadingSession constructs a ReadingSession ready to be started via Start().
func NewReadingSession(cfg ReadingSessionConfig) *ReadingSession {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	pol := normalizeQueuePolicy(cfg.Policy)
	var ss speech.StreamingSynthesizer
	if cfg.Synth != nil {
		ss, _ = cfg.Synth.(speech.StreamingSynthesizer)
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &ReadingSession{
		key:            cfg.Key,
		workspaceID:    cfg.WorkspaceID,
		mode:           cfg.Mode,
		synth:          cfg.Synth,
		streamSynth:    ss,
		sink:           cfg.Sink,
		resolver:       cfg.Resolver,
		store:          cfg.Store,
		nowFn:          nowFn,
		logger:         logger.With(slog.String("component", "reading-session"), slog.String("session_key", string(cfg.Key))),
		policy:         pol,
		actorLastAt:    make(map[actorKey]time.Time),
		textHashLastAt: make(map[[32]byte]time.Time),
		seenMsgRing:    make([]string, maxSeenMsgHashes),
		seenMsgSet:     make(map[string]struct{}, maxSeenMsgHashes),
		signalCh:       make(chan struct{}, 1),
		ctx:            ctx,
		cancel:         cancel,
		doneCh:         make(chan struct{}),
	}
}

// Start launches the single per-session worker goroutine. Calling Start multiple times is a no-op.
func (s *ReadingSession) Start() {
	s.mu.Lock()
	if s.started || s.closed {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.mu.Unlock()
	go s.runLoop()
}

// UpdatePolicy replaces the session's live queue/filter policy without restarting the worker.
func (s *ReadingSession) UpdatePolicy(pol QueuePolicy) {
	pol = normalizeQueuePolicy(pol)
	s.mu.Lock()
	s.policy = pol
	s.mu.Unlock()
}

// InvalidateDictCache forces the next Enqueue to reload compiled workspace dictionary rules.
func (s *ReadingSession) InvalidateDictCache() {
	s.dictMu.Lock()
	s.dictFetched = time.Time{}
	s.dictRules = nil
	s.dictWSID = ""
	s.dictMu.Unlock()
}

// SeedUtteranceSeq initializes the monotonic utterance sequence counter (used during deploy handoff).
func (s *ReadingSession) SeedUtteranceSeq(nextSeq uint64) {
	for {
		cur := s.seqGen.Load()
		if cur >= nextSeq {
			return
		}
		if s.seqGen.CompareAndSwap(cur, nextSeq) {
			return
		}
	}
}

// CurrentUtteranceSeq returns the latest allocated utterance sequence number.
func (s *ReadingSession) CurrentUtteranceSeq() uint64 {
	return s.seqGen.Load()
}

// SeenMsgHashes returns a chronological snapshot of SHA-256 hex hashes of recently processed
// SourceMessageIDs for privacy-safe deploy handoff deduplication (zero raw text).
func (s *ReadingSession) SeenMsgHashes() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seenMsgCount == 0 {
		return nil
	}
	out := make([]string, s.seenMsgCount)
	first := min(s.seenMsgCount, len(s.seenMsgRing)-s.seenMsgHead)
	copy(out[:first], s.seenMsgRing[s.seenMsgHead:s.seenMsgHead+first])
	if first < s.seenMsgCount {
		copy(out[first:], s.seenMsgRing[:s.seenMsgCount-first])
	}
	return out
}

// SeedSeenMsgHashes populates the SourceMessageID hash dedup ring from a deploy handoff snapshot.
func (s *ReadingSession) SeedSeenMsgHashes(hashes []string) {
	if s == nil || len(hashes) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, h := range hashes {
		if h == "" {
			continue
		}
		s.recordSeenMsgHashLocked(h)
	}
}

func (s *ReadingSession) recordSeenMsgHashLocked(h string) {
	if _, exists := s.seenMsgSet[h]; exists {
		return
	}
	if len(s.seenMsgRing) == 0 {
		s.seenMsgRing = make([]string, maxSeenMsgHashes)
		s.seenMsgSet = make(map[string]struct{}, maxSeenMsgHashes)
	}
	if s.seenMsgCount < len(s.seenMsgRing) {
		idx := (s.seenMsgHead + s.seenMsgCount) % len(s.seenMsgRing)
		s.seenMsgRing[idx] = h
		s.seenMsgCount++
	} else {
		oldest := s.seenMsgRing[s.seenMsgHead]
		delete(s.seenMsgSet, oldest)
		s.seenMsgRing[s.seenMsgHead] = h
		s.seenMsgHead = (s.seenMsgHead + 1) % len(s.seenMsgRing)
	}
	s.seenMsgSet[h] = struct{}{}
}

func hashSourceMessageID(source, msgID string) string {
	if msgID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(source + "\x00" + msgID))
	return hex.EncodeToString(sum[:16]) // 128-bit hex prefix: compact & collision-resistant for 128-entry ring
}

// Metrics returns a point-in-time snapshot of privacy-safe session counters.
func (s *ReadingSession) Metrics() ReadingSessionMetrics {
	return ReadingSessionMetrics{
		Enqueued:        s.enqueued.Load(),
		Played:          s.played.Load(),
		DroppedNoClient: s.droppedNoClient.Load(),
		DroppedFiltered: s.droppedFiltered.Load(),
		DroppedCooldown: s.droppedCooldown.Load(),
		DroppedDedup:    s.droppedDedup.Load(),
		DroppedQueueCap: s.droppedQueueCap.Load(),
		DroppedWaitTTL:  s.droppedWaitTTL.Load(),
		ModCancelled:    s.modCancelled.Load(),
		SynthErrors:     s.synthErrors.Load(),
	}
}

func (s *ReadingSession) loadDictRules(ctx context.Context, workspaceID string, now time.Time) []speech.DictRule {
	if s.store == nil || workspaceID == "" {
		return nil
	}
	s.dictMu.Lock()
	if s.dictWSID == workspaceID && !s.dictFetched.IsZero() && now.Sub(s.dictFetched) < dictCacheTTL {
		rules := s.dictRules
		s.dictMu.Unlock()
		return rules
	}
	s.dictMu.Unlock()

	entries, err := s.store.ListWorkspaceDictEntries(ctx, workspaceID)
	if err != nil {
		s.logger.Warn("workspace dict load failed", slog.Any("err", err))
		return nil
	}
	rules := compileWorkspaceDictRules(entries)
	s.dictMu.Lock()
	s.dictWSID = workspaceID
	s.dictRules = rules
	s.dictFetched = now
	s.dictMu.Unlock()
	return rules
}

// Enqueue normalizes msg and enqueues it for Pre-TTS Shedding playback.
// Returns true if accepted into a queue, false if dropped (no connected client, filtered, deduped, or full).
func (s *ReadingSession) Enqueue(ctx context.Context, msg InboundMessage) bool {
	if s == nil || s.sink == nil {
		return false
	}
	// Sleep-Safe guard: when no OBS/audio client is attached, skip normalization & synthesis at 0 CPU.
	if s.sink.ActiveClientCount() <= 0 {
		s.droppedNoClient.Add(1)
		return false
	}

	s.mu.Lock()
	if s.closed || s.draining {
		s.mu.Unlock()
		return false
	}
	pol := s.policy
	s.mu.Unlock()

	now := msg.ReceivedAt
	if now.IsZero() {
		now = s.nowFn().UTC()
		msg.ReceivedAt = now
	}
	if msg.WorkspaceID == "" {
		msg.WorkspaceID = s.workspaceID
	}

	rules := s.loadDictRules(ctx, msg.WorkspaceID, now)

	sanOpts := pol.SanitizeOptions
	sanOpts.EmoteSpans = msg.EmoteSpans
	chunks := speech.ChunkLivestreamTextWithRules(msg.RawText, rules, pol.MaxChunkRunes, pol.MaxMessageChunks, sanOpts)
	if len(chunks) == 0 {
		s.droppedFiltered.Add(1)
		return false
	}

	// Scrub untrusted raw inputs before retaining in the bounded queue (privacy & heap hygiene).
	msg.RawText = ""
	msg.EmoteSpans = nil
	if !pol.CaptionEnabled {
		msg.Actor.DisplayName = ""
	}

	// Hash all normalized spoken chunks for burst dedup so raw chat text is never retained in memory maps.
	textDigest := hashSpokenChunks(chunks)
	msgHash := hashSourceMessageID(msg.Source, msg.SourceMessageID)
	aKey := actorKey{platform: msg.Actor.Platform, id: msg.Actor.ExternalID}
	if aKey.platform == "" {
		aKey.platform = msg.Source
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.draining {
		return false
	}
	if msgHash != "" {
		if _, dup := s.seenMsgSet[msgHash]; dup {
			s.droppedDedup.Add(1)
			return false
		}
	}

	// Normal viewer messages obey per-actor cooldown and short burst dedup; priority (superchat/broadcaster) bypasses.
	if msg.Priority == 0 {
		if pol.UserCooldown > 0 && aKey.id != "" {
			if last, ok := s.actorLastAt[aKey]; ok && now.Sub(last) < pol.UserCooldown {
				s.droppedCooldown.Add(1)
				return false
			}
		}
		if pol.BurstDedupWindow > 0 {
			if last, ok := s.textHashLastAt[textDigest]; ok && now.Sub(last) < pol.BurstDedupWindow {
				s.droppedDedup.Add(1)
				return false
			}
		}
		if len(s.normalQueue) >= pol.MaxQueueSize {
			s.droppedQueueCap.Add(1)
			return false
		}
		if pol.UserCooldown > 0 && aKey.id != "" {
			if len(s.actorLastAt) >= maxRecentActors {
				pruneActorTimeMap(s.actorLastAt, now.Add(-pol.UserCooldown), maxRecentActors)
			}
			s.actorLastAt[aKey] = now
		}
		if pol.BurstDedupWindow > 0 {
			if len(s.textHashLastAt) >= maxRecentTextHash {
				pruneHashTimeMap(s.textHashLastAt, now.Add(-pol.BurstDedupWindow), maxRecentTextHash)
			}
			s.textHashLastAt[textDigest] = now
		}
		s.normalQueue = append(s.normalQueue, queuedUtterance{msg: msg, chunks: chunks, enqueuedAt: now})
	} else {
		if len(s.priorityQueue) >= pol.PriorityQueueSize {
			// Evict oldest priority item in-place so backing capacity stays bounded and GC releases strings.
			copy(s.priorityQueue, s.priorityQueue[1:])
			s.priorityQueue[len(s.priorityQueue)-1] = queuedUtterance{msg: msg, chunks: chunks, enqueuedAt: now}
			s.droppedQueueCap.Add(1)
		} else {
			s.priorityQueue = append(s.priorityQueue, queuedUtterance{msg: msg, chunks: chunks, enqueuedAt: now})
		}
	}

	if msgHash != "" {
		s.recordSeenMsgHashLocked(msgHash)
	}
	s.enqueued.Add(1)
	select {
	case s.signalCh <- struct{}{}:
	default:
	}
	return true
}

// ApplyModeration removes matching queued utterances and cancels active playback immediately.
func (s *ReadingSession) ApplyModeration(ev ModerationEvent) int {
	if s == nil {
		return 0
	}
	matches := func(msg InboundMessage) bool {
		if ev.Source != "" && msg.Source != ev.Source {
			return false
		}
		if ev.ClearAll {
			return true
		}
		if ev.TargetMessageID != "" && msg.SourceMessageID == ev.TargetMessageID {
			return true
		}
		if ev.TargetActorID != "" && msg.Actor.ExternalID == ev.TargetActorID {
			return true
		}
		return false
	}

	var (
		removed    int
		cancelSeq  uint64
		cancelFunc context.CancelFunc
	)

	s.mu.Lock()
	s.normalQueue, removed = filterQueue(s.normalQueue, matches)
	var pRemoved int
	s.priorityQueue, pRemoved = filterQueue(s.priorityQueue, matches)
	removed += pRemoved

	if s.currentSeq > 0 {
		sourceOK := ev.Source == "" || s.currentSource == ev.Source
		matchCur := sourceOK && (ev.ClearAll ||
			(ev.TargetMessageID != "" && s.currentMsgID == ev.TargetMessageID) ||
			(ev.TargetActorID != "" && s.currentActor == ev.TargetActorID))
		if matchCur {
			cancelSeq = s.currentSeq
			cancelFunc = s.currentStop
			removed++
		}
	}
	s.mu.Unlock()

	if removed > 0 {
		s.modCancelled.Add(int64(removed))
	}
	if cancelFunc != nil {
		cancelFunc()
	}
	if cancelSeq > 0 && s.sink != nil {
		s.sink.CancelCurrent(cancelSeq)
	}
	return removed
}

// Drain stops starting new queued utterances and waits for any currently playing utterance to complete
// until ctx expires (used by Priority 20 deploy handoff).
func (s *ReadingSession) Drain(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if !s.started {
		s.draining = true
		s.closed = true
		s.mu.Unlock()
		return nil
	}
	s.draining = true
	clear(s.normalQueue)
	clear(s.priorityQueue)
	s.normalQueue = nil
	s.priorityQueue = nil
	s.mu.Unlock()

	select {
	case s.signalCh <- struct{}{}:
	default:
	}

	select {
	case <-s.doneCh:
		return nil
	case <-ctx.Done():
		s.cancel()
		return ctx.Err()
	}
}

// Close immediately cancels active playback, clears queues, and waits for the worker goroutine to exit.
func (s *ReadingSession) Close(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	started := s.started
	s.closed = true
	s.draining = true
	clear(s.normalQueue)
	clear(s.priorityQueue)
	s.normalQueue = nil
	s.priorityQueue = nil
	stopCur := s.currentStop
	s.mu.Unlock()

	if stopCur != nil {
		stopCur()
	}
	s.cancel()
	if !started {
		return nil
	}
	select {
	case <-s.doneCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *ReadingSession) runLoop() {
	defer close(s.doneCh)
	for {
		item, pending, ok := s.popNext()
		if !ok {
			select {
			case <-s.ctx.Done():
				return
			case <-s.signalCh:
				s.mu.Lock()
				done := (s.closed || s.draining) && len(s.priorityQueue) == 0 && len(s.normalQueue) == 0
				s.mu.Unlock()
				if done {
					return
				}
				continue
			}
		}

		// Re-check Sleep-Safe client presence right before synthesis.
		if s.sink == nil || s.sink.ActiveClientCount() <= 0 {
			s.droppedNoClient.Add(1)
			continue
		}

		s.playItem(item, pending)

		s.mu.Lock()
		draining := s.draining || s.closed
		s.mu.Unlock()
		if draining {
			return
		}
	}
}

func popFrontQueue(q *[]queuedUtterance) (queuedUtterance, bool) {
	s := *q
	if len(s) == 0 {
		return queuedUtterance{}, false
	}
	item := s[0]
	copy(s, s[1:])
	s[len(s)-1] = queuedUtterance{}
	*q = s[:len(s)-1]
	return item, true
}

func (s *ReadingSession) popNext() (queuedUtterance, int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.nowFn().UTC()

	for len(s.priorityQueue) > 0 {
		item, _ := popFrontQueue(&s.priorityQueue)
		if s.policy.PriorityWaitTTL > 0 && now.Sub(item.enqueuedAt) > s.policy.PriorityWaitTTL {
			s.droppedWaitTTL.Add(1)
			continue
		}
		return item, len(s.priorityQueue) + len(s.normalQueue), true
	}

	for len(s.normalQueue) > 0 {
		item, _ := popFrontQueue(&s.normalQueue)
		if s.policy.WaitTTL > 0 && now.Sub(item.enqueuedAt) > s.policy.WaitTTL {
			s.droppedWaitTTL.Add(1)
			continue
		}
		return item, len(s.priorityQueue) + len(s.normalQueue), true
	}

	return queuedUtterance{}, 0, false
}

func (s *ReadingSession) playItem(item queuedUtterance, pending int) {
	if s.synth == nil || s.sink == nil {
		return
	}
	// Register active utterance BEFORE calling resolver so moderation arriving mid-Resolve cancels immediately.
	seq := s.seqGen.Add(1)
	uttCtx, uttCancel := context.WithCancel(s.ctx)
	s.mu.Lock()
	pol := s.policy
	s.currentSeq = seq
	s.currentSource = item.msg.Source
	s.currentMsgID = item.msg.SourceMessageID
	s.currentActor = item.msg.Actor.ExternalID
	s.currentStop = uttCancel
	s.mu.Unlock()
	defer func() {
		uttCancel()
		s.mu.Lock()
		if s.currentSeq == seq {
			s.currentSeq = 0
			s.currentSource = ""
			s.currentMsgID = ""
			s.currentActor = ""
			s.currentStop = nil
		}
		s.mu.Unlock()
	}()

	needsRescale := s.sink.NeedsServerVolumeRescale()
	var (
		baseReq speech.SynthesisRequest
		credit  string
		volPct  = 100
		err     error
	)
	if s.resolver != nil {
		baseReq, credit, volPct, err = s.resolver.Resolve(uttCtx, item.msg, needsRescale)
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				s.synthErrors.Add(1)
				s.logger.Warn("speaker resolve failed", slog.Any("err", err))
			}
			return
		}
	} else {
		baseReq = speech.NormalizeRequest(speech.SynthesisRequest{
			Provider:      speech.ProviderVoicevox,
			StyleID:       speech.DefaultStyleID,
			SpeedScale:    pol.DefaultSpeedScale,
			VolumePercent: 100,
		})
		credit = "VOICEVOX"
	}

	boost := livestreamBurstSpeedBoost(pending)
	for i, chunk := range item.chunks {
		if uttCtx.Err() != nil {
			return
		}
		if i > 0 {
			// Allocate a unique monotonic utterance_seq per chunk so OBS clients never see colliding
			// utterance_start/utterance_end pairs or reset frame_seq on chunk 1+.
			seq = s.seqGen.Add(1)
			s.mu.Lock()
			s.currentSeq = seq
			s.mu.Unlock()
		}
		req := baseReq
		req.Text = chunk
		req.PreferBuffered = pol.PreferBuffered
		// Protect short-phrase cache hit rates by suppressing dynamic burst speed multipliers on <=20 rune utterances.
		if utf8.RuneCountInString(chunk) > pol.BurstShortRuneCutoff {
			req.SpeedBoostMultiplier = boost
		} else {
			req.SpeedBoostMultiplier = 1.0
		}

		var stream speech.OpusStream
		if s.streamSynth != nil {
			st, _, sErr := s.streamSynth.SynthesizeStream(uttCtx, req)
			if sErr != nil {
				if !errors.Is(sErr, context.Canceled) {
					s.synthErrors.Add(1)
					s.logger.Warn("livestream synthesis failed", slog.Uint64("utterance_seq", seq), slog.Any("err", sErr))
				}
				return
			}
			if wErr := st.WaitPrebuffer(uttCtx, 1); wErr != nil {
				st.Close()
				if !errors.Is(wErr, context.Canceled) {
					s.synthErrors.Add(1)
					s.logger.Warn("livestream prebuffer failed", slog.Uint64("utterance_seq", seq), slog.Any("err", wErr))
				}
				return
			}
			stream = st
		} else {
			blob, _, sErr := s.synth.Synthesize(uttCtx, req)
			if sErr != nil {
				if !errors.Is(sErr, context.Canceled) {
					s.synthErrors.Add(1)
					s.logger.Warn("livestream synthesis failed", slog.Uint64("utterance_seq", seq), slog.Any("err", sErr))
				}
				return
			}
			stream = speech.NewStaticOpusStream(blob)
		}

		meta := UtteranceMeta{
			UtteranceSeq:    seq,
			WorkspaceID:     item.msg.WorkspaceID,
			SessionKey:      s.key,
			Source:          item.msg.Source,
			SourceMessageID: item.msg.SourceMessageID,
			ActorExternalID: item.msg.Actor.ExternalID,
			Provider:        req.Provider,
			StyleID:         req.StyleID,
			VoiceID:         req.VoiceID,
			VolumePercent:   volPct,
			CreditLabel:     credit,
		}
		if pol.CaptionEnabled && i == 0 {
			meta.CaptionText = chunk
			meta.CaptionAuthor = item.msg.Actor.DisplayName
		}

		playErr := s.sink.PlayStream(uttCtx, meta, stream)
		stream.Close()
		if playErr != nil {
			if !errors.Is(playErr, context.Canceled) {
				s.logger.Warn("audio sink playback error", slog.Uint64("utterance_seq", seq), slog.Any("err", playErr))
			}
			return
		}
	}
	s.played.Add(1)
}

func livestreamBurstSpeedBoost(pending int) float64 {
	switch {
	case pending >= 6:
		return 1.22 // ~1.40x over 1.15x base
	case pending >= 3:
		return 1.13 // ~1.30x over 1.15x base
	default:
		return 1.0
	}
}

func hashSpokenChunks(chunks []string) [32]byte {
	if len(chunks) == 1 {
		return sha256.Sum256([]byte(chunks[0]))
	}
	return sha256.Sum256([]byte(strings.Join(chunks, "\x1f")))
}

func compileWorkspaceDictRules(entries []store.WorkspaceDictEntry) []speech.DictRule {
	rules := make([]speech.DictRule, 0, len(entries))
	for _, e := range entries {
		rule, err := speech.ValidateAndCompileDictEntry(store.DictEntry{
			GuildID:     e.WorkspaceID,
			EntryID:     e.EntryID,
			Pattern:     e.Pattern,
			IsRegex:     e.IsRegex,
			Replacement: e.Replacement,
			Priority:    e.Priority,
			CreatedBy:   e.CreatedBy,
			UpdatedAt:   e.UpdatedAt,
		})
		if err == nil {
			rules = append(rules, rule)
		}
	}
	return rules
}

func filterQueue(q []queuedUtterance, drop func(InboundMessage) bool) ([]queuedUtterance, int) {
	if len(q) == 0 {
		return q, 0
	}
	out := q[:0]
	removed := 0
	for _, item := range q {
		if drop(item.msg) {
			removed++
			continue
		}
		out = append(out, item)
	}
	clear(q[len(out):])
	return out, removed
}

func pruneActorTimeMap(m map[actorKey]time.Time, cutoff time.Time, maxCap int) {
	for k, ts := range m {
		if ts.Before(cutoff) {
			delete(m, k)
		}
	}
	// Hard cap against massive viewer raids inside a single cooldown window.
	if len(m) >= maxCap {
		var oldestKey actorKey
		var oldestTS time.Time
		first := true
		for k, ts := range m {
			if first || ts.Before(oldestTS) {
				oldestKey = k
				oldestTS = ts
				first = false
			}
		}
		if !first {
			delete(m, oldestKey)
		}
	}
}

func pruneHashTimeMap(m map[[32]byte]time.Time, cutoff time.Time, maxCap int) {
	for k, ts := range m {
		if ts.Before(cutoff) {
			delete(m, k)
		}
	}
	if len(m) >= maxCap {
		var oldestKey [32]byte
		var oldestTS time.Time
		first := true
		for k, ts := range m {
			if first || ts.Before(oldestTS) {
				oldestKey = k
				oldestTS = ts
				first = false
			}
		}
		if !first {
			delete(m, oldestKey)
		}
	}
}
