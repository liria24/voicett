package bot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/liria24/voicett/internal/obs"
	"github.com/liria24/voicett/internal/session"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
	"github.com/liria24/voicett/internal/streamsource"
)

const (
	// streamDrainCap bounds active livestream utterance draining during Priority 20 deploy handoff (C6).
	streamDrainCap = 15 * time.Second
	// streamSourceIdleGrace avoids thrashing Twitch EventSub WS on brief OBS scene reloads
	// while still guaranteeing zero idle network/CPU consumption when offline (Sleep-Safe).
	streamSourceIdleGrace = 30 * time.Second
	// maxRestoredStreams bounds retained NextSeq/SeenMsgHashes snapshots for reaped idle stream sessions (GO-04).
	maxRestoredStreams = 256
)

type managedStreamSession struct {
	sessionID   string
	workspaceID string
	vvmKey      string
	sink        *obs.OBSSink
	reading     *session.ReadingSession
}

type workspacePolicyConfig struct {
	URLPolicy       string  `json:"url_policy,omitempty"`
	FilterCommands  *bool   `json:"filter_commands,omitempty"`
	StripMentions   *bool   `json:"strip_mentions,omitempty"`
	FoldRuns        *bool   `json:"fold_runs,omitempty"`
	UserCooldownSec float64 `json:"user_cooldown_sec,omitempty"`
	WaitTTLSec      int     `json:"wait_ttl_sec,omitempty"`
}

// OBSHub returns the Bot's OBS Browser Source WebSocket Hub.
func (b *Bot) OBSHub() *obs.Hub {
	if b == nil {
		return nil
	}
	return b.obsHub
}

// EnsureStreamSession returns the active livestream ReadingSession + OBSSink for (sessionID, workspaceID),
// lazily creating and starting it and seeding any pending deploy handoff state (NextSeq, SeenMsgHashes).
func (b *Bot) EnsureStreamSession(ctx context.Context, sessionID, workspaceID string) (*session.ReadingSession, *obs.OBSSink) {
	if b == nil || sessionID == "" || b.shuttingDown.Load() {
		return nil, nil
	}

	b.streamMu.Lock()
	if existing, ok := b.streamSessions[sessionID]; ok {
		b.streamMu.Unlock()
		return existing.reading, existing.sink
	}
	b.streamMu.Unlock()

	vvmKey, pol := b.resolveStreamSessionDefaults(ctx, sessionID, workspaceID)
	sink := obs.NewOBSSink(b.obsHub, sessionID)

	var wsStore store.WorkspaceStore
	if b.store != nil {
		wsStore = b.store
	}
	resolver := session.NewWorkspaceSpeakerResolver(wsStore, sessionID, b.catalog)
	rs := session.NewReadingSession(session.ReadingSessionConfig{
		Key:         session.StreamSessionKey(workspaceID, sessionID),
		WorkspaceID: workspaceID,
		Mode:        session.SessionModeLivestream,
		Synth:       b.router,
		Sink:        sink,
		Resolver:    resolver,
		Store:       wsStore,
		Policy:      pol,
		Now:         func() time.Time { return b.nowFn() },
		Logger:      b.logger,
	})

	b.streamMu.Lock()
	if b.shuttingDown.Load() {
		b.streamMu.Unlock()
		return nil, nil
	}
	if existing, ok := b.streamSessions[sessionID]; ok {
		b.streamMu.Unlock()
		return existing.reading, existing.sink
	}
	if seed, hasSeed := b.restoredStreams[sessionID]; hasSeed {
		rs.SeedUtteranceSeq(seed.NextSeq)
		rs.SeedSeenMsgHashes(seed.SeenMsgHashes)
		delete(b.restoredStreams, sessionID)
	}
	ms := &managedStreamSession{
		sessionID:   sessionID,
		workspaceID: workspaceID,
		vvmKey:      vvmKey,
		sink:        sink,
		reading:     rs,
	}
	b.streamSessions[sessionID] = ms
	b.streamMu.Unlock()

	rs.Start()
	b.syncStreamDemand(ms, b.obsHub.ClientCount(sessionID))
	return rs, sink
}

// GetStreamSession returns an already-registered livestream ReadingSession if present.
func (b *Bot) GetStreamSession(sessionID string) *session.ReadingSession {
	if b == nil || sessionID == "" {
		return nil
	}
	b.streamMu.Lock()
	ms := b.streamSessions[sessionID]
	b.streamMu.Unlock()
	if ms == nil {
		return nil
	}
	return ms.reading
}

// RemoveStreamSession closes and unregisters a livestream session (e.g. on deletion or workspace teardown).
func (b *Bot) RemoveStreamSession(ctx context.Context, sessionID string) {
	if b == nil || sessionID == "" {
		return
	}
	b.streamMu.Lock()
	ms := b.streamSessions[sessionID]
	delete(b.streamSessions, sessionID)
	delete(b.restoredStreams, sessionID)
	b.streamMu.Unlock()

	if ms != nil {
		_ = ms.reading.Close(ctx)
		_ = ms.sink.Close(ctx)
		b.coordinator.RemoveStreamSession(session.StreamSessionKey(ms.workspaceID, ms.sessionID))
		if b.workspaceOBSClientCount(ms.workspaceID) == 0 {
			b.stopWorkspaceSources(ms.workspaceID)
		}
	}
}

// RefreshWorkspaceStreamSessions updates live policy and invalidates dictionary caches
// for all active ReadingSessions bound to workspaceID after Live API mutations.
func (b *Bot) RefreshWorkspaceStreamSessions(ctx context.Context, workspaceID string, invalidateDict bool) {
	if b == nil || workspaceID == "" {
		return
	}
	b.streamMu.Lock()
	var targets []*managedStreamSession
	for _, ms := range b.streamSessions {
		if ms.workspaceID == workspaceID {
			targets = append(targets, ms)
		}
	}
	b.streamMu.Unlock()

	for _, ms := range targets {
		vvmKey, pol := b.resolveStreamSessionDefaults(ctx, ms.sessionID, workspaceID)
		ms.reading.UpdatePolicy(pol)
		if invalidateDict {
			ms.reading.InvalidateDictCache()
		}
		b.streamMu.Lock()
		ms.vvmKey = vvmKey
		b.streamMu.Unlock()
		b.syncStreamDemand(ms, b.obsHub.ClientCount(ms.sessionID))
	}
}

func (b *Bot) resolveStreamSessionDefaults(ctx context.Context, sessionID, workspaceID string) (string, session.QueuePolicy) {
	pol := session.DefaultLivestreamQueuePolicy()
	req := speech.SynthesisRequest{
		Provider: speech.ProviderVoicevox,
		StyleID:  speech.DefaultStyleID,
	}
	if b.store != nil {
		if workspaceID != "" {
			if ws, _, err := b.store.GetWorkspace(ctx, workspaceID); err == nil {
				if ws.DefaultProvider != "" {
					req.Provider = ws.DefaultProvider
				}
				req.VoiceID = ws.DefaultVoiceID
				req.StyleID = ws.DefaultStyleID
				if ws.SpeedScale > 0 {
					pol.DefaultSpeedScale = ws.SpeedScale
				}
				if ws.MaxChars > 0 {
					pol.MaxChunkRunes = ws.MaxChars
				}
				applyWorkspacePolicyJSON(&pol, ws.PolicyJSON)
			}
		}
		if sessionID != "" {
			if ss, err := b.store.GetStreamSession(ctx, sessionID); err == nil && ss != nil {
				pol.CaptionEnabled = ss.CaptionEnabled
			}
		}
	}
	return session.VVMKeyForRequest(req), pol
}

func applyWorkspacePolicyJSON(pol *session.QueuePolicy, raw string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" {
		return
	}
	var cfg workspacePolicyConfig
	if err := json.Unmarshal([]byte(trimmed), &cfg); err != nil {
		return
	}
	switch strings.ToLower(strings.TrimSpace(cfg.URLPolicy)) {
	case "omit", "omit_counted":
		pol.SanitizeOptions.URLPolicy = speech.URLPolicyOmitCounted
	case "strip":
		pol.SanitizeOptions.URLPolicy = speech.URLPolicyStrip
	}
	if cfg.FilterCommands != nil {
		pol.SanitizeOptions.DropBotCommands = *cfg.FilterCommands
	}
	if cfg.StripMentions != nil {
		pol.SanitizeOptions.StripMentions = *cfg.StripMentions
	}
	if cfg.FoldRuns != nil {
		pol.SanitizeOptions.FoldLivestreamRuns = *cfg.FoldRuns
	}
	if cfg.UserCooldownSec >= 0 && cfg.UserCooldownSec <= 60 {
		pol.UserCooldown = time.Duration(cfg.UserCooldownSec * float64(time.Second))
	}
	if cfg.WaitTTLSec >= 5 && cfg.WaitTTLSec <= 60 {
		pol.WaitTTL = time.Duration(cfg.WaitTTLSec) * time.Second
	}
}

type managedStreamSource struct {
	key               string
	ownerAccountID    string
	configFingerprint string
	workspaces        map[string]struct{}
	source            streamsource.ChatSource
}

func bindingConfigFingerprint(raw string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(raw)))
	return hex.EncodeToString(sum[:])
}

func (b *Bot) handleOBSClientCountChanged(change obs.SessionClientChange) {
	if b == nil || change.SessionID == "" || b.shuttingDown.Load() {
		return
	}
	b.touchActivity()

	// OBS-02: Always read the current authoritative client count from obsHub rather than trusting
	// an earlier lock-released snapshot so out-of-order callbacks can never rewind demand state.
	liveCount := change.ClientCount
	if b.obsHub != nil {
		liveCount = b.obsHub.ClientCount(change.SessionID)
	}

	if liveCount > 0 {
		lCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, _ = b.EnsureStreamSession(lCtx, change.SessionID, change.WorkspaceID)
		cancel()
		if b.obsHub != nil {
			liveCount = b.obsHub.ClientCount(change.SessionID)
		}
	}

	b.streamMu.Lock()
	ms := b.streamSessions[change.SessionID]
	b.streamMu.Unlock()

	key := session.StreamSessionKey(change.WorkspaceID, change.SessionID)
	if ms != nil {
		b.syncStreamDemand(ms, liveCount)
	} else if liveCount <= 0 {
		b.coordinator.RemoveStreamSession(key)
	}

	if change.WorkspaceID == "" {
		return
	}
	if liveCount > 0 {
		gen := b.markWorkspaceDemand(change.WorkspaceID, true)
		go func(wsID string, expectedGen uint64) {
			rCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			b.reconcileWorkspaceSourcesWithGen(rCtx, wsID, expectedGen)
		}(change.WorkspaceID, gen)
	} else if b.workspaceOBSClientCount(change.WorkspaceID) == 0 {
		b.scheduleWorkspaceSourceStop(change.WorkspaceID)
	}
}

func (b *Bot) workspaceOBSClientCount(workspaceID string) int {
	if b == nil || b.obsHub == nil || workspaceID == "" {
		return 0
	}
	b.streamMu.Lock()
	var sids []string
	for sid, ms := range b.streamSessions {
		if ms.workspaceID == workspaceID {
			sids = append(sids, sid)
		}
	}
	b.streamMu.Unlock()
	total := 0
	for _, sid := range sids {
		total += b.obsHub.ClientCount(sid)
	}
	return total
}

func (b *Bot) hasWorkspaceStreamSessions(workspaceID string) bool {
	if b == nil || workspaceID == "" {
		return false
	}
	b.streamMu.Lock()
	defer b.streamMu.Unlock()
	for _, ms := range b.streamSessions {
		if ms.workspaceID == workspaceID {
			return true
		}
	}
	return false
}

func (b *Bot) markWorkspaceDemand(workspaceID string, active bool) uint64 {
	b.streamSourceMu.Lock()
	defer b.streamSourceMu.Unlock()
	if t := b.sourceStopTimers[workspaceID]; t != nil {
		t.Stop()
		delete(b.sourceStopTimers, workspaceID)
	}
	b.sourceGen[workspaceID]++
	b.workspaceDemand[workspaceID] = active
	return b.sourceGen[workspaceID]
}

func (b *Bot) scheduleWorkspaceSourceStop(workspaceID string) {
	if b == nil || workspaceID == "" || b.shuttingDown.Load() {
		return
	}
	hasSessions := b.hasWorkspaceStreamSessions(workspaceID)
	b.streamSourceMu.Lock()
	b.sourceGen[workspaceID]++
	stopGen := b.sourceGen[workspaceID]
	b.workspaceDemand[workspaceID] = false
	if prev := b.sourceStopTimers[workspaceID]; prev != nil {
		prev.Stop()
	}
	hasAttached := false
	for _, ms := range b.globalStreamSources {
		if _, ok := ms.workspaces[workspaceID]; ok {
			hasAttached = true
			break
		}
	}
	if !hasAttached && !hasSessions {
		delete(b.sourceStopTimers, workspaceID)
		b.streamSourceMu.Unlock()
		return
	}
	grace := b.streamIdleGrace
	if grace <= 0 {
		grace = streamSourceIdleGrace
	}
	b.sourceStopTimers[workspaceID] = time.AfterFunc(grace, func() {
		b.stopWorkspaceSourcesIfGen(workspaceID, stopGen, false)
	})
	b.streamSourceMu.Unlock()
}

func (b *Bot) reconcileWorkspaceSources(ctx context.Context, workspaceID string) {
	if b == nil || workspaceID == "" || b.shuttingDown.Load() {
		return
	}
	if b.workspaceOBSClientCount(workspaceID) == 0 {
		b.stopWorkspaceSources(workspaceID)
		return
	}
	gen := b.markWorkspaceDemand(workspaceID, true)
	b.reconcileWorkspaceSourcesWithGen(ctx, workspaceID, gen)
}

func (b *Bot) reconcileWorkspaceSourcesWithGen(ctx context.Context, workspaceID string, expectedGen uint64) {
	if b == nil || b.store == nil || workspaceID == "" || b.shuttingDown.Load() {
		return
	}
	// Sleep-Safe invariant: never connect external chat sources when no OBS client is attached.
	if b.workspaceOBSClientCount(workspaceID) == 0 {
		b.stopWorkspaceSourcesIfGen(workspaceID, expectedGen, true)
		return
	}

	ws, found, err := b.store.GetWorkspace(ctx, workspaceID)
	if err != nil || !found || strings.TrimSpace(ws.OwnerAccountID) == "" {
		b.stopWorkspaceSourcesIfGen(workspaceID, expectedGen, true)
		return
	}
	ownerAccountID := strings.TrimSpace(ws.OwnerAccountID)
	if banned, key := b.isStreamAccountBanned(ownerAccountID); banned {
		b.security.RecordBanBlocked(store.SubjectTypeStreamAccount, key, "stream_reconcile")
		b.stopWorkspaceSourcesIfGen(workspaceID, expectedGen, true)
		return
	}

	bindings, err := b.store.ListWorkspaceBindings(ctx, workspaceID)
	if err != nil {
		b.logger.Warn("failed to load workspace bindings for stream source reconcile",
			slog.String("workspace_id", workspaceID),
			slog.Any("err", err),
		)
		return
	}

	desired := make(map[string]store.WorkspaceBinding)
	for _, binding := range bindings {
		if !binding.Enabled || binding.Role != "source" {
			continue
		}
		extID := strings.TrimSpace(binding.ExternalID)
		if extID == "" {
			continue
		}
		switch binding.Platform {
		case "twitch", "youtube":
			if banned, key := b.isStreamSourceBanned(binding.Platform, extID); banned {
				b.security.RecordBanBlocked(store.SubjectTypeStreamSource, key, "stream_reconcile")
				continue
			}
			desired[binding.Platform+":"+extID] = binding
		}
	}

	var toStart []streamsource.ChatSource
	var toStop []streamsource.ChatSource

	b.streamSourceMu.Lock()
	// Abort if shutdown began OR a newer disconnect/reconcile superseded this SQLite read (#3).
	if b.shuttingDown.Load() || b.sourceGen[workspaceID] != expectedGen || !b.workspaceDemand[workspaceID] {
		b.streamSourceMu.Unlock()
		return
	}
	// Re-check bans inside streamSourceMu so a concurrent ban commit + teardown cannot race
	// with an in-flight SQLite read and leave a newly banned account/source polling.
	if ownerAccountID != "" {
		if banned, key := b.isStreamAccountBanned(ownerAccountID); banned {
			b.security.RecordBanBlocked(store.SubjectTypeStreamAccount, key, "stream_reconcile")
			clear(desired)
		}
	}
	for key, binding := range desired {
		if banned, bKey := b.isStreamSourceBanned(binding.Platform, strings.TrimSpace(binding.ExternalID)); banned {
			b.security.RecordBanBlocked(store.SubjectTypeStreamSource, bKey, "stream_reconcile")
			delete(desired, key)
		}
	}

	// Detach workspaceID from any global source no longer desired (or mismatched owner).
	for key, ms := range b.globalStreamSources {
		if _, attached := ms.workspaces[workspaceID]; !attached {
			continue
		}
		if _, keep := desired[key]; !keep || ms.ownerAccountID != ownerAccountID {
			delete(ms.workspaces, workspaceID)
			if len(ms.workspaces) == 0 {
				delete(b.globalStreamSources, key)
				toStop = append(toStop, ms.source)
			}
		}
	}

	// Attach or create global per-broadcaster source (strictly <= 1 WS/poller per broadcaster, #1).
	for key, binding := range desired {
		cfgFP := bindingConfigFingerprint(binding.ConfigJSON)
		if existing, exists := b.globalStreamSources[key]; exists {
			if existing.ownerAccountID != ownerAccountID {
				// Refuse cross-tenant attach to another owner's active broadcaster source (#1).
				b.logger.Warn("refused cross-owner stream source attach",
					slog.String("workspace_id", workspaceID),
					slog.String("source_key", key),
				)
				continue
			}
			// If config_json changed (e.g. broadcaster added/rotated a BYO YouTube API key),
			// recreate the source cleanly while preserving all attached workspaces for this owner.
			if existing.configFingerprint != cfgFP {
				wsSet := existing.workspaces
				wsSet[workspaceID] = struct{}{}
				toStop = append(toStop, existing.source)
				src := b.buildStreamSource(key, ownerAccountID, binding)
				if src != nil {
					b.globalStreamSources[key] = &managedStreamSource{
						key:               key,
						ownerAccountID:    ownerAccountID,
						configFingerprint: cfgFP,
						workspaces:        wsSet,
						source:            src,
					}
					toStart = append(toStart, src)
				} else {
					delete(b.globalStreamSources, key)
				}
				continue
			}
			existing.workspaces[workspaceID] = struct{}{}
			continue
		}
		src := b.buildStreamSource(key, ownerAccountID, binding)
		if src != nil {
			b.globalStreamSources[key] = &managedStreamSource{
				key:               key,
				ownerAccountID:    ownerAccountID,
				configFingerprint: cfgFP,
				workspaces:        map[string]struct{}{workspaceID: {}},
				source:            src,
			}
			toStart = append(toStart, src)
		}
	}
	b.streamSourceMu.Unlock()

	for _, src := range toStop {
		src.Stop()
	}
	for _, src := range toStart {
		src.Start(context.Background())
	}
}

func parseYouTubeBindingConfig(raw string) (apiKey string, googleAccountID string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" {
		return "", ""
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return "", ""
	}
	if v, ok := obj["api_key"].(string); ok {
		apiKey = strings.TrimSpace(v)
	}
	if v, ok := obj["google_account_id"].(string); ok {
		googleAccountID = strings.TrimSpace(v)
	}
	return apiKey, googleAccountID
}

func (b *Bot) buildStreamSource(sourceKey, ownerAccountID string, binding store.WorkspaceBinding) streamsource.ChatSource {
	if b.streamSourceFactory != nil {
		return b.streamSourceFactory(sourceKey, ownerAccountID, binding)
	}
	switch binding.Platform {
	case "twitch":
		if b.streamTokenClient == nil || strings.TrimSpace(b.cfg.TwitchClientID) == "" || ownerAccountID == "" {
			return nil
		}
		return streamsource.NewTwitchEventSubSource(streamsource.TwitchConfig{
			WorkspaceID:       "global:" + sourceKey,
			SessionKey:        session.StreamSessionKey("global", sourceKey),
			BroadcasterUserID: strings.TrimSpace(binding.ExternalID),
			ExpectedUserID:    ownerAccountID,
			TwitchClientID:    strings.TrimSpace(b.cfg.TwitchClientID),
			TokenProvider:     b.streamTokenClient,
			OnMessage: func(msg session.InboundMessage) {
				b.dispatchGlobalStreamMessage(sourceKey, msg)
			},
			OnModeration: func(mod session.ModerationEvent) {
				b.dispatchGlobalStreamModeration(sourceKey, mod)
			},
			Logger: b.logger,
			Now:    func() time.Time { return b.nowFn() },
		})

	case "youtube":
		apiKey, googleAccountID := parseYouTubeBindingConfig(binding.ConfigJSON)
		if apiKey == "" && (b.streamTokenClient == nil || ownerAccountID == "") {
			return nil
		}
		budget := b.cfg.YouTubeDailyQuotaBudget
		if b.cfg.YouTubeSharedQuotaDisabled {
			budget = -1
		}
		return streamsource.NewYouTubeLiveChatSource(streamsource.YouTubeConfig{
			WorkspaceID:      "global:" + sourceKey,
			SessionKey:       session.StreamSessionKey("global", sourceKey),
			ExternalID:       strings.TrimSpace(binding.ExternalID),
			ExpectedUserID:   ownerAccountID,
			GoogleAccountID:  googleAccountID,
			APIKey:           apiKey,
			TokenProvider:    b.streamTokenClient,
			QuotaStore:       b.store,
			DailyQuotaBudget: budget,
			OnMessage: func(msg session.InboundMessage) {
				b.dispatchGlobalStreamMessage(sourceKey, msg)
			},
			OnModeration: func(mod session.ModerationEvent) {
				b.dispatchGlobalStreamModeration(sourceKey, mod)
			},
			Logger: b.logger,
			Now:    func() time.Time { return b.nowFn() },
		})
	}
	return nil
}

func (b *Bot) subscribedWorkspacesForSource(sourceKey string) []string {
	b.streamSourceMu.Lock()
	ms := b.globalStreamSources[sourceKey]
	var wsIDs []string
	if ms != nil {
		wsIDs = make([]string, 0, len(ms.workspaces))
		for wsID := range ms.workspaces {
			wsIDs = append(wsIDs, wsID)
		}
	}
	b.streamSourceMu.Unlock()
	return wsIDs
}

func (b *Bot) dispatchGlobalStreamMessage(sourceKey string, msg session.InboundMessage) {
	if b == nil || sourceKey == "" || b.shuttingDown.Load() {
		return
	}
	if idx := strings.IndexByte(sourceKey, ':'); idx > 0 {
		if banned, key := b.isStreamSourceBanned(sourceKey[:idx], sourceKey[idx+1:]); banned {
			b.security.RecordBanBlocked(store.SubjectTypeStreamSource, key, "stream_chat")
			return
		}
	}
	viewerPlatform := strings.TrimSpace(msg.Actor.Platform)
	if viewerPlatform == "" {
		viewerPlatform = strings.TrimSpace(msg.Source)
	}
	if msg.Actor.ExternalID != "" {
		if banned, key := b.isStreamViewerBanned(viewerPlatform, msg.Actor.ExternalID); banned {
			b.security.RecordBanBlocked(store.SubjectTypeStreamViewer, key, "stream_chat")
			return
		}
	}
	wsIDs := b.subscribedWorkspacesForSource(sourceKey)
	if len(wsIDs) == 0 {
		return
	}
	b.touchActivity()

	wsSet := make(map[string]struct{}, len(wsIDs))
	for _, id := range wsIDs {
		wsSet[id] = struct{}{}
	}
	b.streamMu.Lock()
	targets := make([]*managedStreamSession, 0, len(wsIDs))
	for _, ms := range b.streamSessions {
		if _, ok := wsSet[ms.workspaceID]; ok {
			targets = append(targets, ms)
		}
	}
	b.streamMu.Unlock()

	enqCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, target := range targets {
		scoped := msg
		scoped.WorkspaceID = target.workspaceID
		scoped.SessionKey = session.StreamSessionKey(target.workspaceID, target.sessionID)
		target.reading.Enqueue(enqCtx, scoped)
	}
}

func (b *Bot) dispatchGlobalStreamModeration(sourceKey string, mod session.ModerationEvent) {
	if b == nil || sourceKey == "" {
		return
	}
	wsIDs := b.subscribedWorkspacesForSource(sourceKey)
	if len(wsIDs) == 0 {
		return
	}
	wsSet := make(map[string]struct{}, len(wsIDs))
	for _, id := range wsIDs {
		wsSet[id] = struct{}{}
	}
	b.streamMu.Lock()
	targets := make([]*managedStreamSession, 0, len(wsIDs))
	for _, ms := range b.streamSessions {
		if _, ok := wsSet[ms.workspaceID]; ok {
			targets = append(targets, ms)
		}
	}
	b.streamMu.Unlock()

	for _, target := range targets {
		scoped := mod
		scoped.SessionKey = session.StreamSessionKey(target.workspaceID, target.sessionID)
		target.reading.ApplyModeration(scoped)
	}
}

func (b *Bot) stopWorkspaceSourcesIfGen(workspaceID string, expectedGen uint64, clearDemand bool) {
	if b == nil || workspaceID == "" {
		return
	}
	var toStop []streamsource.ChatSource
	b.streamSourceMu.Lock()
	if b.shuttingDown.Load() || b.sourceGen[workspaceID] != expectedGen || (!clearDemand && b.workspaceDemand[workspaceID]) {
		b.streamSourceMu.Unlock()
		return
	}
	if clearDemand {
		b.workspaceDemand[workspaceID] = false
	}
	if t := b.sourceStopTimers[workspaceID]; t != nil {
		t.Stop()
		delete(b.sourceStopTimers, workspaceID)
	}
	for key, ms := range b.globalStreamSources {
		if _, attached := ms.workspaces[workspaceID]; !attached {
			continue
		}
		delete(ms.workspaces, workspaceID)
		if len(ms.workspaces) == 0 {
			delete(b.globalStreamSources, key)
			toStop = append(toStop, ms.source)
		}
	}
	b.streamSourceMu.Unlock()

	for _, src := range toStop {
		src.Stop()
	}
	if !clearDemand {
		b.reapIdleWorkspaceSessions(workspaceID)
	}
}

// reapIdleWorkspaceSessions closes and unregisters idle livestream ReadingSessions for workspaceID
// once the OBS disconnect grace period elapses (GO-04), preserving bounded NextSeq/SeenMsgHashes
// snapshots in b.restoredStreams so subsequent OBS reconnects resume monotonically without leaking goroutines.
func (b *Bot) reapIdleWorkspaceSessions(workspaceID string) {
	if b == nil || workspaceID == "" || b.shuttingDown.Load() {
		return
	}
	var reaped []*managedStreamSession
	b.streamMu.Lock()
	for sid, ms := range b.streamSessions {
		if ms.workspaceID != workspaceID {
			continue
		}
		if b.obsHub != nil && b.obsHub.ClientCount(sid) > 0 {
			continue
		}
		delete(b.streamSessions, sid)
		b.saveRestoredStreamLocked(HandoffStreamSession{
			SessionID:     ms.sessionID,
			WorkspaceID:   ms.workspaceID,
			NextSeq:       ms.reading.CurrentUtteranceSeq(),
			SeenMsgHashes: ms.reading.SeenMsgHashes(),
		})
		reaped = append(reaped, ms)
	}
	b.streamMu.Unlock()

	if len(reaped) == 0 {
		return
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, ms := range reaped {
		_ = ms.reading.Close(closeCtx)
		// Do NOT call ms.sink.Close here: OBSSink holds no resources other than disconnecting
		// live clients with terminal code 4010, which would permanently kill an OBS client that
		// reconnected right after b.streamMu was released. Only drop inactive Coordinator demand.
		b.coordinator.RemoveStreamSessionIfInactive(session.StreamSessionKey(ms.workspaceID, ms.sessionID))
	}
}

func (b *Bot) saveRestoredStreamLocked(seed HandoffStreamSession) {
	if seed.SessionID == "" {
		return
	}
	if b.restoredStreams == nil {
		b.restoredStreams = make(map[string]HandoffStreamSession)
	}
	if _, exists := b.restoredStreams[seed.SessionID]; !exists && len(b.restoredStreams) >= maxRestoredStreams {
		// Evict an arbitrary entry to keep retained idle sequence state strictly bounded.
		for k := range b.restoredStreams {
			delete(b.restoredStreams, k)
			break
		}
	}
	b.restoredStreams[seed.SessionID] = seed
}

func (b *Bot) stopWorkspaceSources(workspaceID string) {
	if b == nil || workspaceID == "" {
		return
	}
	var toStop []streamsource.ChatSource
	b.streamSourceMu.Lock()
	b.sourceGen[workspaceID]++
	b.workspaceDemand[workspaceID] = false
	if t := b.sourceStopTimers[workspaceID]; t != nil {
		t.Stop()
		delete(b.sourceStopTimers, workspaceID)
	}
	for key, ms := range b.globalStreamSources {
		if _, attached := ms.workspaces[workspaceID]; !attached {
			continue
		}
		delete(ms.workspaces, workspaceID)
		if len(ms.workspaces) == 0 {
			delete(b.globalStreamSources, key)
			toStop = append(toStop, ms.source)
		}
	}
	b.streamSourceMu.Unlock()

	for _, src := range toStop {
		src.Stop()
	}
}

func (b *Bot) stopAllStreamSources() {
	if b == nil {
		return
	}
	var toStop []streamsource.ChatSource
	b.streamSourceMu.Lock()
	for wsID, t := range b.sourceStopTimers {
		if t != nil {
			t.Stop()
		}
		delete(b.sourceStopTimers, wsID)
	}
	for wsID := range b.workspaceDemand {
		b.workspaceDemand[wsID] = false
		b.sourceGen[wsID]++
	}
	for key, ms := range b.globalStreamSources {
		toStop = append(toStop, ms.source)
		delete(b.globalStreamSources, key)
	}
	b.streamSourceMu.Unlock()

	var wg sync.WaitGroup
	for _, src := range toStop {
		wg.Add(1)
		go func(s streamsource.ChatSource) {
			defer wg.Done()
			s.Stop()
		}(src)
	}
	wg.Wait()
}

func (b *Bot) workspaceSourceStatuses(workspaceID string) []streamsource.SourceStatus {
	if b == nil || workspaceID == "" {
		return nil
	}
	b.streamSourceMu.Lock()
	var sources []streamsource.ChatSource
	for _, ms := range b.globalStreamSources {
		if _, attached := ms.workspaces[workspaceID]; attached {
			sources = append(sources, ms.source)
		}
	}
	b.streamSourceMu.Unlock()

	statuses := make([]streamsource.SourceStatus, 0, len(sources))
	for _, src := range sources {
		statuses = append(statuses, src.Status())
	}
	slices.SortFunc(statuses, func(a, b streamsource.SourceStatus) int {
		if a.Platform != b.Platform {
			return strings.Compare(a.Platform, b.Platform)
		}
		return strings.Compare(a.ExternalID, b.ExternalID)
	})
	return statuses
}

func (b *Bot) syncStreamDemand(ms *managedStreamSession, clientCount int) {
	if b == nil || ms == nil {
		return
	}
	key := session.StreamSessionKey(ms.workspaceID, ms.sessionID)
	b.coordinator.SetStreamSession(key, session.StreamDemand{
		WorkspaceID: ms.workspaceID,
		Audible:     clientCount > 0,
		VVMKey:      ms.vvmKey,
	})
}

func (b *Bot) nextStreamUtteranceSeq(sessionID string) uint64 {
	if b == nil || sessionID == "" {
		return 0
	}
	b.streamMu.Lock()
	defer b.streamMu.Unlock()
	if ms, ok := b.streamSessions[sessionID]; ok {
		return ms.reading.CurrentUtteranceSeq()
	}
	if seed, ok := b.restoredStreams[sessionID]; ok {
		return seed.NextSeq
	}
	return 0
}

// drainStreamSessions drains all active livestream ReadingSessions in parallel up to streamDrainCap
// during Priority 20 Shutdown while TTS workers are still alive (C6).
func (b *Bot) drainStreamSessions(ctx context.Context) {
	if b == nil {
		return
	}
	b.streamMu.Lock()
	list := make([]*managedStreamSession, 0, len(b.streamSessions))
	for _, ms := range b.streamSessions {
		list = append(list, ms)
	}
	b.streamMu.Unlock()

	if len(list) == 0 {
		return
	}
	drainCtx, cancel := context.WithTimeout(ctx, streamDrainCap)
	defer cancel()

	var wg sync.WaitGroup
	for _, ms := range list {
		wg.Add(1)
		go func(rs *session.ReadingSession, sid string) {
			defer wg.Done()
			if err := rs.Drain(drainCtx); err != nil {
				b.logger.Warn("stream session drain did not complete before deadline",
					slog.String("session_id", sid),
					slog.Any("err", err),
				)
			}
		}(ms.reading, ms.sessionID)
	}
	wg.Wait()
}

// snapshotStreamHandoff captures NextSeq and SeenMsgHashes (zero raw chat text) for handoff.json (C6).
func (b *Bot) snapshotStreamHandoff() []HandoffStreamSession {
	if b == nil {
		return nil
	}
	b.streamMu.Lock()
	defer b.streamMu.Unlock()
	if len(b.streamSessions) == 0 && len(b.restoredStreams) == 0 {
		return nil
	}
	out := make([]HandoffStreamSession, 0, len(b.streamSessions)+len(b.restoredStreams))
	for _, ms := range b.streamSessions {
		out = append(out, HandoffStreamSession{
			SessionID:     ms.sessionID,
			WorkspaceID:   ms.workspaceID,
			NextSeq:       ms.reading.CurrentUtteranceSeq(),
			SeenMsgHashes: ms.reading.SeenMsgHashes(),
		})
	}
	for _, seed := range b.restoredStreams {
		if _, exists := b.streamSessions[seed.SessionID]; !exists && seed.SessionID != "" {
			out = append(out, seed)
		}
	}
	return out
}

// restoreStreamHandoff seeds NextSeq and SeenMsgHashes from handoff.json on boot (C6).
func (b *Bot) restoreStreamHandoff(streams []HandoffStreamSession) {
	if b == nil || len(streams) == 0 {
		return
	}
	b.streamMu.Lock()
	defer b.streamMu.Unlock()
	for _, st := range streams {
		if st.SessionID == "" {
			continue
		}
		if ms, exists := b.streamSessions[st.SessionID]; exists {
			ms.reading.SeedUtteranceSeq(st.NextSeq)
			ms.reading.SeedSeenMsgHashes(st.SeenMsgHashes)
			continue
		}
		b.restoredStreams[st.SessionID] = st
	}
	b.logger.Info("seeded stream session handoff state", slog.Int("stream_sessions", len(streams)))
}

// closeOBSForHandoff flushes queued frames, sends WS Close (4000 on handoff or 4010 on full stop),
// and closes all hijacked OBS WS sockets before TTS worker teardown (C6).
func (b *Bot) closeOBSForHandoff(ctx context.Context, skipHandoff bool) {
	if b == nil || b.obsHub == nil {
		return
	}
	cCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var err error
	if skipHandoff {
		err = b.obsHub.CloseAllWithCode(cCtx, obs.CloseCodeSessionClosed, "shutdown")
	} else {
		err = b.obsHub.CloseAllForHandoff(cCtx)
	}
	if err != nil {
		b.logger.Warn("obs hub close for handoff did not finish before deadline", slog.Any("err", err))
	}
}
