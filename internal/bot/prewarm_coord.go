package bot

import (
	"context"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/speech"
)

const (
	maxPrewarmStylesPerBatch = 2
	pendingPredictionTTL     = 30 * time.Second
	maxPendingPredictions    = 256
	vcJoinRateLimitMax       = 2
	vcJoinRateLimitWindow    = 5 * time.Second
	typingDebounceWindow     = 15 * time.Second
	maxTypingDebounceEntries = 512
)

type pendingPredictionKey struct {
	guildID  snowflake.ID
	provider string
	styleKey string
}

type pendingPredictionEntry struct {
	source    string
	expiresAt time.Time
}

type typingDebounceKey struct {
	guildID snowflake.ID
	userID  snowflake.ID
}

type prewarmCoordinator struct {
	pipeline         *speech.Pipeline
	prewarm          *speech.PrewarmTracker
	voicevox         *speech.VoicevoxClient
	chibi            *speech.ChibiProvider
	residency        *speech.ResidencyController
	telemetry        *speech.TelemetryCollector
	singleEngineMode bool
	logger           *slog.Logger
	nowFn            func() time.Time

	// specSem bounds concurrent background speculative prewarms (vc_join/typing/voice_change) to 1
	// so bursts never pile up while explicit /join prewarms across different guilds remain concurrent.
	specSem chan struct{}

	prewarmMu     sync.Mutex
	prewarmSeq    uint64
	guildPrewarms map[snowflake.ID]map[uint64]context.CancelFunc

	rateMu         sync.Mutex
	vcJoinHistory  map[snowflake.ID][]time.Time
	typingDebounce map[typingDebounceKey]time.Time

	pendingMu          sync.Mutex
	pendingPredictions map[pendingPredictionKey]pendingPredictionEntry
}

func newPrewarmCoordinator(
	pipeline *speech.Pipeline,
	prewarm *speech.PrewarmTracker,
	voicevox *speech.VoicevoxClient,
	chibi *speech.ChibiProvider,
	residency *speech.ResidencyController,
	telemetry *speech.TelemetryCollector,
	singleEngineMode bool,
	logger *slog.Logger,
	nowFn func() time.Time,
) *prewarmCoordinator {
	if nowFn == nil {
		nowFn = time.Now
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &prewarmCoordinator{
		pipeline:           pipeline,
		prewarm:            prewarm,
		voicevox:           voicevox,
		chibi:              chibi,
		residency:          residency,
		telemetry:          telemetry,
		singleEngineMode:   singleEngineMode,
		logger:             logger,
		nowFn:              nowFn,
		specSem:            make(chan struct{}, 1),
		guildPrewarms:      make(map[snowflake.ID]map[uint64]context.CancelFunc),
		vcJoinHistory:      make(map[snowflake.ID][]time.Time),
		typingDebounce:     make(map[typingDebounceKey]time.Time),
		pendingPredictions: make(map[pendingPredictionKey]pendingPredictionEntry),
	}
}

func (c *prewarmCoordinator) beginPrewarmContext(guildID snowflake.ID) (context.Context, func(), bool) {
	c.prewarmMu.Lock()
	if c.pipeline.ActiveSessionCount() == 0 {
		c.prewarmMu.Unlock()
		return nil, nil, false
	}
	if _, _, connected := c.pipeline.MonitoredChannels(guildID); !connected {
		c.prewarmMu.Unlock()
		return nil, nil, false
	}
	pCtx, pCancel := context.WithTimeout(context.Background(), prewarmCallTimeout)
	c.prewarmSeq++
	id := c.prewarmSeq
	if c.guildPrewarms[guildID] == nil {
		c.guildPrewarms[guildID] = make(map[uint64]context.CancelFunc)
	}
	c.guildPrewarms[guildID][id] = pCancel
	c.prewarmMu.Unlock()

	cleanup := func() {
		pCancel()
		c.prewarmMu.Lock()
		if m := c.guildPrewarms[guildID]; m != nil {
			delete(m, id)
			if len(m) == 0 {
				delete(c.guildPrewarms, guildID)
			}
		}
		c.prewarmMu.Unlock()
	}
	return pCtx, cleanup, true
}

func (c *prewarmCoordinator) cancelGuildPrewarms(guildID snowflake.ID) {
	c.prewarmMu.Lock()
	m := c.guildPrewarms[guildID]
	delete(c.guildPrewarms, guildID)
	cancels := make([]context.CancelFunc, 0, len(m))
	for _, fn := range m {
		cancels = append(cancels, fn)
	}
	c.prewarmMu.Unlock()
	for _, fn := range cancels {
		fn()
	}

	c.rateMu.Lock()
	delete(c.vcJoinHistory, guildID)
	for k := range c.typingDebounce {
		if k.guildID == guildID {
			delete(c.typingDebounce, k)
		}
	}
	c.rateMu.Unlock()

	c.pendingMu.Lock()
	for k := range c.pendingPredictions {
		if k.guildID == guildID {
			delete(c.pendingPredictions, k)
		}
	}
	c.pendingMu.Unlock()
}

func (c *prewarmCoordinator) cancelAllPrewarms() {
	c.prewarmMu.Lock()
	var cancels []context.CancelFunc
	for gid, m := range c.guildPrewarms {
		for _, fn := range m {
			cancels = append(cancels, fn)
		}
		delete(c.guildPrewarms, gid)
	}
	c.prewarmMu.Unlock()
	for _, fn := range cancels {
		fn()
	}

	c.rateMu.Lock()
	clear(c.vcJoinHistory)
	clear(c.typingDebounce)
	c.rateMu.Unlock()

	c.pendingMu.Lock()
	clear(c.pendingPredictions)
	c.pendingMu.Unlock()
}

// AllowTypingPrewarm enforces a per-(guild, user) 15s debounce on TYPING_START before spawning work.
func (c *prewarmCoordinator) AllowTypingPrewarm(guildID, userID snowflake.ID) bool {
	if c == nil || guildID == 0 || userID == 0 {
		return false
	}
	now := c.nowFn().UTC()
	key := typingDebounceKey{guildID: guildID, userID: userID}

	c.rateMu.Lock()
	if last, ok := c.typingDebounce[key]; ok && now.Sub(last) < typingDebounceWindow {
		c.rateMu.Unlock()
		c.telemetry.RecordPrewarmSkippedCooldown(speech.PrewarmSourceTyping)
		return false
	}
	if len(c.typingDebounce) >= maxTypingDebounceEntries {
		cutoff := now.Add(-typingDebounceWindow)
		for k, ts := range c.typingDebounce {
			if ts.Before(cutoff) {
				delete(c.typingDebounce, k)
			}
		}
		if len(c.typingDebounce) >= maxTypingDebounceEntries {
			clear(c.typingDebounce)
		}
	}
	c.typingDebounce[key] = now
	c.rateMu.Unlock()
	return true
}

// AllowVCJoinPrewarm enforces a per-guild rate limit of at most 2 VC-state prewarms per 5s window.
func (c *prewarmCoordinator) AllowVCJoinPrewarm(guildID snowflake.ID) bool {
	if c == nil || guildID == 0 {
		return false
	}
	now := c.nowFn().UTC()
	cutoff := now.Add(-vcJoinRateLimitWindow)

	c.rateMu.Lock()
	hist := c.vcJoinHistory[guildID]
	kept := hist[:0]
	for _, ts := range hist {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= vcJoinRateLimitMax {
		c.vcJoinHistory[guildID] = kept
		c.rateMu.Unlock()
		c.telemetry.RecordPrewarmSkippedGuard(speech.PrewarmSourceVCJoin)
		return false
	}
	c.vcJoinHistory[guildID] = append(kept, now)
	c.rateMu.Unlock()
	return true
}

func (c *prewarmCoordinator) checkEngineGuard(source, targetProvider string) bool {
	enforceSingle := c.singleEngineMode && (c.residency == nil || c.residency.ShouldEnforceSingleEngine())
	switch targetProvider {
	case speech.ProviderVoicevox:
		if c.voicevox == nil {
			return false
		}
		if enforceSingle && c.chibi != nil && c.chibi.IsLoaded() {
			c.telemetry.RecordPrewarmSkippedGuard(source)
			return false
		}
		if source != speech.PrewarmSourceQueueNext && c.voicevox.IsBusy() {
			c.telemetry.RecordPrewarmSkippedGuard(source)
			return false
		}
		return true
	case speech.ProviderChibi:
		if c.chibi == nil {
			return false
		}
		if enforceSingle && c.voicevox != nil && c.voicevox.IsAwake() {
			c.telemetry.RecordPrewarmSkippedGuard(source)
			return false
		}
		if source != speech.PrewarmSourceQueueNext && c.chibi.IsBusy() {
			c.telemetry.RecordPrewarmSkippedGuard(source)
			return false
		}
		return true
	default:
		return false
	}
}

func isBackgroundSpeculativeSource(source string) bool {
	switch source {
	case speech.PrewarmSourceVCJoin, speech.PrewarmSourceTyping, speech.PrewarmSourceVoiceChange:
		return true
	default:
		return false
	}
}

func (c *prewarmCoordinator) tryAcquireSpeculativeSlot(source string) (func(), bool) {
	if !isBackgroundSpeculativeSource(source) {
		return func() {}, true
	}
	select {
	case c.specSem <- struct{}{}:
		return func() { <-c.specSem }, true
	default:
		c.telemetry.RecordPrewarmSkippedGuard(source)
		return nil, false
	}
}

func styleKeyForRequest(provider string, styleID int) string {
	if provider == speech.ProviderVoicevox {
		return strconv.Itoa(styleID)
	}
	return ""
}

func (c *prewarmCoordinator) recordPendingPrediction(guildID snowflake.ID, provider, styleKey, source string) {
	if c == nil || guildID == 0 || provider == "" || source == "" {
		return
	}
	now := c.nowFn().UTC()
	exp := now.Add(pendingPredictionTTL)
	key := pendingPredictionKey{
		guildID:  guildID,
		provider: provider,
		styleKey: styleKey,
	}

	c.pendingMu.Lock()
	if len(c.pendingPredictions) >= maxPendingPredictions {
		for k, v := range c.pendingPredictions {
			if !v.expiresAt.After(now) {
				delete(c.pendingPredictions, k)
			}
		}
		if len(c.pendingPredictions) >= maxPendingPredictions {
			var (
				oldestKey pendingPredictionKey
				oldestExp time.Time
				hasOldest bool
			)
			for k, v := range c.pendingPredictions {
				if !hasOldest || v.expiresAt.Before(oldestExp) {
					oldestKey = k
					oldestExp = v.expiresAt
					hasOldest = true
				}
			}
			if hasOldest {
				delete(c.pendingPredictions, oldestKey)
			}
		}
	}
	c.pendingPredictions[key] = pendingPredictionEntry{
		source:    source,
		expiresAt: exp,
	}
	c.pendingMu.Unlock()
}

// ObserveSynthesis checks whether a real queued utterance matches a recent prewarm prediction,
// consuming the entry 1-to-1 so prewarm hit rates are strictly bounded to <= 100%.
func (c *prewarmCoordinator) ObserveSynthesis(guildID snowflake.ID, req speech.SynthesisRequest) bool {
	if c == nil || guildID == 0 {
		return false
	}
	if req.Provider != speech.ProviderVoicevox && req.Provider != speech.ProviderChibi {
		return false
	}
	now := c.nowFn().UTC()
	key := pendingPredictionKey{
		guildID:  guildID,
		provider: req.Provider,
		styleKey: styleKeyForRequest(req.Provider, req.StyleID),
	}

	c.pendingMu.Lock()
	entry, ok := c.pendingPredictions[key]
	if ok {
		delete(c.pendingPredictions, key)
	}
	c.pendingMu.Unlock()

	if !ok || !entry.expiresAt.After(now) {
		return false
	}
	c.telemetry.RecordPrewarmHit(entry.source)
	return true
}

func (c *prewarmCoordinator) runChibiPrewarm(guildID snowflake.ID, source string) bool {
	if c == nil || c.chibi == nil {
		return false
	}
	if source == "" {
		source = speech.PrewarmSourceJoinPredict
	}
	if c.chibi.IsLoaded() {
		c.telemetry.RecordPrewarmSkippedCooldown(source)
		return false
	}
	if !c.checkEngineGuard(source, speech.ProviderChibi) {
		return false
	}
	releaseSlot, ok := c.tryAcquireSpeculativeSlot(source)
	if !ok {
		return false
	}
	defer releaseSlot()

	pCtx, cleanup, ok := c.beginPrewarmContext(guildID)
	if !ok {
		return false
	}
	defer cleanup()

	c.telemetry.RecordPrewarmAttempt(source)
	if err := c.chibi.Prewarm(pCtx); err != nil {
		if pCtx.Err() == nil {
			c.telemetry.RecordPrewarmError(source)
		}
		c.logger.Debug("chibi prewarm failed",
			slog.String("guild_id", guildID.String()),
			slog.String("source", source),
			slog.Any("err", err),
		)
		return false
	}
	c.recordPendingPrediction(guildID, speech.ProviderChibi, "", source)
	return true
}

func (c *prewarmCoordinator) runVoicevoxPrewarm(guildID snowflake.ID, source string, styleIDs []int) bool {
	if c == nil || c.voicevox == nil || len(styleIDs) == 0 {
		return false
	}
	if source == "" {
		source = speech.PrewarmSourceJoinPredict
	}

	// Deduplicate and bound batch size to at most 2 distinct styles.
	unique := make([]int, 0, min(len(styleIDs), maxPrewarmStylesPerBatch))
	for _, sid := range styleIDs {
		dup := false
		for _, prev := range unique {
			if prev == sid {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		unique = append(unique, sid)
		if len(unique) >= maxPrewarmStylesPerBatch {
			break
		}
	}
	if len(unique) == 0 {
		return false
	}

	if !c.checkEngineGuard(source, speech.ProviderVoicevox) {
		return false
	}

	leases := make([]speech.PrewarmLease, 0, len(unique))
	acquiredIDs := make([]int, 0, len(unique))
	for _, sid := range unique {
		if lease, ok := c.prewarm.TryAcquirePrewarm(sid); ok {
			leases = append(leases, lease)
			acquiredIDs = append(acquiredIDs, sid)
		}
	}
	if len(acquiredIDs) == 0 {
		c.telemetry.RecordPrewarmSkippedCooldown(source)
		return false
	}
	rollbackAll := func() {
		for _, lease := range leases {
			c.prewarm.Rollback(lease)
		}
	}

	releaseSlot, ok := c.tryAcquireSpeculativeSlot(source)
	if !ok {
		rollbackAll()
		return false
	}
	defer releaseSlot()

	pCtx, cleanup, ok := c.beginPrewarmContext(guildID)
	if !ok {
		rollbackAll()
		return false
	}
	defer cleanup()

	for range acquiredIDs {
		c.telemetry.RecordPrewarmAttempt(source)
	}
	// Always mark prewarms as unclaimed so voicevox-go applies VV_UNCLAIMED_PREWARM_TTL
	// if nobody speaks afterward and never evicts MinDwell-protected active slots of other VCs.
	const unclaimed = true
	if err := c.voicevox.Prewarm(pCtx, acquiredIDs, unclaimed); err != nil {
		rollbackAll()
		if pCtx.Err() == nil {
			c.telemetry.RecordPrewarmError(source)
		}
		c.logger.Debug("voicevox prewarm failed",
			slog.String("guild_id", guildID.String()),
			slog.String("source", source),
			slog.Any("style_ids", acquiredIDs),
			slog.Bool("unclaimed", unclaimed),
			slog.Any("err", err),
		)
		return false
	}
	for _, sid := range acquiredIDs {
		c.recordPendingPrediction(guildID, speech.ProviderVoicevox, strconv.Itoa(sid), source)
	}
	return true
}

func (c *prewarmCoordinator) runJoinPrewarm(guildID snowflake.ID, styleID int) {
	c.runVoicevoxPrewarm(guildID, speech.PrewarmSourceJoinPredict, []int{styleID})
}
