package bot

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"runtime/debug"
	"sync"
	"time"

	"github.com/disgoorg/disgo"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/voice"
	"github.com/liria24/voicett/internal/obs"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

func (b *Bot) setHealthyIfRunning(v bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if v && b.shuttingDown.Load() {
		return false
	}
	b.healthy.Store(v)
	return true
}

func (b *Bot) setClientReadyIfRunning(v bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if v && (b.shuttingDown.Load() || b.client == nil) {
		return false
	}
	b.clientReady.Store(v)
	return true
}

// Start connects the tts Discord client with DAVE E2EE support (`golibdave.NewSession` when built with CGO).
// When a fresh handoff.json exists on the Volume, Lane A (Gateway RESUME + Voice re-attach) and
// Lane B (pre-synthesis of pending utterances + catalog/app/command sync) start in parallel.
func (b *Bot) Start(ctx context.Context) error {
	bootCtx, bootCancel := context.WithCancel(ctx)
	b.mu.Lock()
	b.setBootMode(bootModeCold)
	b.shuttingDown.Store(false)
	b.skipHandoff.Store(false)
	b.touchActivity()
	b.bootCancel = bootCancel
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.bootCancel = nil
		b.mu.Unlock()
		bootCancel()
	}()

	speech.LogMountTypes(b.logger, "/", "/var/cache", os.TempDir(), b.cfg.DataDir)
	speech.LogCgroupMemoryDiagnostic(b.logger, "startup")
	b.loadFeatureFlags(bootCtx)
	b.initPrivacyAndRetention(bootCtx)

	stopTelemetry := b.startTelemetryLoop(ctx)
	defer stopTelemetry()

	if b.cfg.Token == "" {
		return b.runNoTokenMode(ctx, bootCtx)
	}

	handoff, resuming := b.consumeResumableHandoff()
	initialPresence := b.loadInitialPresence(bootCtx)

	// On cold start, run catalog sync in parallel with disgo client construction + REST bootstrap.
	coldCatalogDone := b.startColdCatalogSync(bootCtx, resuming)

	client, err := b.buildDiscordClient(handoff, resuming, initialPresence)
	if err != nil {
		return err
	}
	releaseClient, ok := b.registerDiscordClient(client)
	if !ok {
		return nil
	}
	defer releaseClient()

	if resuming {
		stopLaneB := b.startHandoffLanes(bootCtx, client, handoff)
		defer stopLaneB()
	} else if err := b.runColdBootstrap(bootCtx, client, coldCatalogDone); err != nil {
		return err
	}

	b.preloadPendingActiveSessions(bootCtx)

	if err := client.OpenGateway(bootCtx); err != nil {
		if b.shuttingDown.Load() {
			return nil
		}
		return fmt.Errorf("tts OpenGateway: %w", err)
	}
	b.mu.Lock()
	if b.shuttingDown.Load() {
		b.mu.Unlock()
		return nil
	}
	b.bootCancel = nil
	b.healthy.Store(true)
	b.mu.Unlock()
	defer b.setHealthyIfRunning(false)
	if b.ActiveSessionCount() == 0 {
		b.scheduleIdleMaintenance()
	}

	<-ctx.Done()
	return nil
}

func (b *Bot) startTelemetryLoop(ctx context.Context) func() {
	telCtx, telCancel := context.WithCancel(ctx)
	telDone := make(chan struct{})
	b.mu.Lock()
	b.telCancel = telCancel
	b.telDone = telDone
	b.mu.Unlock()
	go func() {
		defer close(telDone)
		b.telemetry.Run(telCtx)
	}()
	return func() {
		b.mu.Lock()
		sd := b.shuttingDown.Load()
		b.mu.Unlock()
		if !sd {
			telCancel()
			<-telDone
		}
	}
}

func (b *Bot) runNoTokenMode(ctx, bootCtx context.Context) error {
	_, _ = b.consumeResumableHandoff()
	if b.vvSupervisor != nil {
		syncCtx, syncCancel := context.WithTimeout(bootCtx, 15*time.Second)
		if err := b.SyncEmbeddedCatalogOnStartup(syncCtx); err != nil && bootCtx.Err() == nil {
			b.logger.Warn("embedded voicevox startup catalog sync failed", slog.Any("err", err))
		}
		syncCancel()
	}
	b.logger.Warn("DISCORD_TOKEN not set; tts Discord client disabled")
	b.mu.Lock()
	if b.shuttingDown.Load() {
		b.mu.Unlock()
		return nil
	}
	b.bootCancel = nil
	b.healthy.Store(true)
	b.mu.Unlock()
	defer b.setHealthyIfRunning(false)
	if b.ActiveSessionCount() == 0 {
		b.scheduleIdleMaintenance()
	}
	<-ctx.Done()
	return nil
}

func (b *Bot) consumeResumableHandoff() (*HandoffState, bool) {
	if b.cfg.DataDir == "" {
		return nil, false
	}
	handoff, err := ConsumeHandoffState(b.cfg.DataDir)
	if err != nil {
		b.logger.Warn("failed to load deploy handoff state; falling back to fresh IDENTIFY", slog.Any("err", err))
		return nil, false
	}
	if handoff == nil {
		return nil, false
	}
	now := b.nowFn().UTC()
	if handoff.HasResumableStreams(now) {
		b.restoreStreamHandoff(handoff.StreamSessions)
	}
	if !handoff.CanResume(now) {
		b.logger.Info("skipping stale or incomplete deploy handoff state; using fresh IDENTIFY",
			slog.Time("saved_at", handoff.SavedAt),
		)
		return handoff, false
	}
	return handoff, true
}

func (b *Bot) startColdCatalogSync(bootCtx context.Context, resuming bool) chan struct{} {
	if resuming || b.vvSupervisor == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		syncCtx, syncCancel := context.WithTimeout(bootCtx, 15*time.Second)
		defer syncCancel()
		if err := b.SyncEmbeddedCatalogOnStartup(syncCtx); err != nil && bootCtx.Err() == nil {
			b.logger.Warn("embedded voicevox startup catalog sync failed", slog.Any("err", err))
		}
	}()
	return done
}

func (b *Bot) buildDiscordClient(handoff *HandoffState, resuming bool, initialPresence store.BotPresence) (*bot.Client, error) {
	intents := gateway.IntentGuilds |
		gateway.IntentGuildVoiceStates |
		gateway.IntentGuildMessages |
		gateway.IntentMessageContent
	if !b.cfg.DisableTypingPrewarm {
		intents |= gateway.IntentGuildMessageTyping
	}
	gwOpts := []gateway.ConfigOpt{
		gateway.WithCompression(gateway.CompressionZlibPayload),
		gateway.WithIntents(intents),
		gateway.WithPresenceOpts(buildGatewayPresenceOpts(initialPresence)...),
	}
	if resuming {
		gwOpts = append(gwOpts,
			gateway.WithSessionID(handoff.Gateway.SessionID),
			gateway.WithSequence(handoff.Gateway.Sequence),
		)
		if handoff.Gateway.ResumeURL != "" {
			gwOpts = append(gwOpts, gateway.WithResumeURL(handoff.Gateway.ResumeURL))
		}
	}

	clientOpts := []bot.ConfigOpt{
		bot.WithCacheConfigOpts(
			cache.WithCaches(
				cache.FlagChannels,
				cache.FlagVoiceStates,
			),
			cache.WithChannelCachePolicy(func(ch discord.GuildChannel) bool {
				return ch.Type() == discord.ChannelTypeGuildStageVoice
			}),
			cache.WithMemberCache(newBotFlagMemberCache()),
		),
		bot.WithVoiceManagerConfigOpts(
			voice.WithDaveSessionCreateFunc(newDaveSessionCreateFunc(b.logger)),
			voice.WithConnCreateFunc(speech.NewRecoveringConnCreateFunc(b.pipeline)),
		),
		bot.WithEventListeners(b.dispatcher),
	}
	// On RESUME with a persisted ResumeURL, construct gateway.New directly after disgo.New so we
	// skip the synchronous GET /gateway REST round-trip (~150-300ms) on the Lane A critical path.
	directResumeGW := resuming && handoff.Gateway.ResumeURL != ""
	if !directResumeGW {
		clientOpts = append(clientOpts, bot.WithGatewayConfigOpts(gwOpts...))
	}

	client, err := disgo.New(b.cfg.Token, clientOpts...)
	if err != nil {
		return nil, fmt.Errorf("tts disgo.New: %w", err)
	}
	if directResumeGW {
		directOpts := append([]gateway.ConfigOpt{
			gateway.WithURL(gateway.URL),
			gateway.WithLogger(b.logger),
			gateway.WithDefaultRateLimiterConfigOpts(gateway.WithRateLimiterLogger(b.logger)),
			gateway.WithOS(runtime.GOOS),
			gateway.WithBrowser(disgo.Name),
			gateway.WithDevice(disgo.Name),
		}, gwOpts...)
		client.Gateway = gateway.New(
			b.cfg.Token,
			client.EventManager.HandleGatewayEvent,
			func(g gateway.Gateway, closeErr error) {
				if client.MemberChunkingManager != nil {
					client.MemberChunkingManager.HandleGatewayClose(g.ShardID(), closeErr)
				}
				b.setHealthyIfRunning(false)
				b.logger.Error("gateway closed unexpectedly and can't reconnect",
					slog.Int("shard_id", g.ShardID()),
					slog.Any("err", closeErr),
				)
			},
			directOpts...,
		)
	}
	return client, nil
}

func (b *Bot) registerDiscordClient(client *bot.Client) (func(), bool) {
	b.mu.Lock()
	if b.shuttingDown.Load() {
		b.mu.Unlock()
		cCtx, cCancel := context.WithTimeout(context.Background(), 5*time.Second)
		client.Close(cCtx)
		cCancel()
		return nil, false
	}
	b.client = client
	b.clientReady.Store(true)
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		shouldClose := b.client == client && !b.shuttingDown.Load()
		if shouldClose {
			b.client = nil
			b.clientReady.Store(false)
		}
		b.mu.Unlock()
		if shouldClose {
			cCtx, cCancel := context.WithTimeout(context.Background(), 5*time.Second)
			client.Close(cCtx)
			cCancel()
		}
	}, true
}

func (b *Bot) startHandoffLanes(bootCtx context.Context, client *bot.Client, handoff *HandoffState) func() {
	// Lane A prep: hydrate caches and restore VC sessions BEFORE OpenGateway so RESUMED
	// events and Voice re-attach have SelfUser, VoiceStates, and PendingUtterances ready.
	b.prepareHandoffRestore(client, handoff)
	// Lane B: run priority prewarm, catalog sync, app metadata, emojis, and slash command
	// sync concurrently while Lane A connects Gateway + Voice + DAVE. Tracked for clean Shutdown.
	laneBCtx, laneBCancel := context.WithCancel(bootCtx)
	laneBDone := make(chan struct{})
	b.mu.Lock()
	b.laneBCancel = laneBCancel
	b.laneBDone = laneBDone
	b.mu.Unlock()
	go func() {
		defer close(laneBDone)
		b.runHandoffLaneB(laneBCtx, client, handoff)
	}()
	return func() {
		laneBCancel()
		<-laneBDone
	}
}

func (b *Bot) runColdBootstrap(bootCtx context.Context, client *bot.Client, coldCatalogDone chan struct{}) error {
	b.pipeline.SetInspector(disgoVoiceInspector{client: client})
	if err := b.syncAppAndCommands(bootCtx, client, true); err != nil {
		if b.shuttingDown.Load() {
			return nil
		}
		return fmt.Errorf("tts startup bootstrap: %w", err)
	}
	if coldCatalogDone != nil {
		select {
		case <-coldCatalogDone:
		case <-bootCtx.Done():
			if b.shuttingDown.Load() {
				return nil
			}
			return bootCtx.Err()
		}
	}
	return nil
}

// Shutdown executes the deploy handoff sequence when a Discord Gateway session is active:
//  1. BeginDrain (stop starting new messages; keep accepting incoming MESSAGE_CREATE into queues)
//  2. WaitDrain (finish any already-started utterance + trailing silence frames + jitter tail)
//  3. Close Gateway with Close Code 4000 (preserving Discord session & VC presence) and wait for
//     all tracked in-flight Gateway event handlers to finish enqueueing
//  4. Atomically write handoff.json (+ SQLite active_sessions backup)
//  5. Tear down local voice sockets WITHOUT sending Opcode 4 (channel_id=null) and close REST only
//  6. Stop telemetry, router, and local TTS workers in strict serial order.
func (b *Bot) Shutdown(ctx context.Context) error {
	b.mu.Lock()
	b.shuttingDown.Store(true)
	bootCancel := b.bootCancel
	b.bootCancel = nil
	laneBCancel := b.laneBCancel
	laneBDone := b.laneBDone
	b.laneBCancel = nil
	b.laneBDone = nil
	b.mu.Unlock()

	if bootCancel != nil {
		bootCancel()
	}
	if laneBCancel != nil {
		laneBCancel()
	}
	b.cancelIdleMaintenance()
	b.handoff.Reset()

	// 1-2. Drain any currently-playing single message to completion while keeping Gateway open.
	b.drainActiveUtterance(ctx)

	// 3. Close Gateway and wait for tracked in-flight handlers.
	skipHandoff := b.skipHandoff.Load()
	b.mu.Lock()
	b.healthy.Store(false)
	client := b.client
	b.client = nil
	b.clientReady.Store(false)
	b.mu.Unlock()

	lastAcceptedSeq := b.closeGatewayAndWaitEvents(ctx, client, skipHandoff)

	// 4. Snapshot and atomically persist handoff.json + SQLite active_sessions backup.
	handoffSaved := b.persistShutdownState(ctx, client, skipHandoff, lastAcceptedSeq)

	if laneBDone != nil {
		lbCtx, lbCancel := context.WithTimeout(ctx, 2*time.Second)
		select {
		case <-laneBDone:
		case <-lbCtx.Done():
		}
		lbCancel()
	}

	// 5. Detach local voice sockets without sending Opcode 4 when handoff succeeded.
	b.teardownVoiceAndHTTP(ctx, client, skipHandoff, handoffSaved)

	// 6. Tear down prewarms, telemetry, residency, router, and local TTS workers.
	b.shutdownRuntimeAndWorkers(ctx)

	if !handoffSaved && !skipHandoff && client != nil {
		client.Close(ctx)
	}
	b.changelog.Wait(ctx)
	return nil
}

func (b *Bot) drainActiveUtterance(ctx context.Context) {
	// Keep b.healthy true throughout active utterance drain so /health accurately reports
	// live Discord voice availability (with draining=true) until Gateway actually closes.
	// Also mark OBSHub draining (rejecting new /v1/obs/ws with 503) and broadcast drain_notice (C6).
	b.stopAllStreamSources()
	b.pipeline.BeginDrain()
	if b.obsHub != nil {
		b.obsHub.BeginDrain(obs.DefaultReconnectAfterMs)
	}
	drainCtx := ctx
	var drainCancel context.CancelFunc
	if deadline, ok := ctx.Deadline(); ok {
		rem := time.Until(deadline)
		reserve := min(10*time.Second, rem/3)
		if rem > reserve {
			drainCtx, drainCancel = context.WithDeadline(ctx, deadline.Add(-reserve))
		}
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if err := b.pipeline.WaitDrain(drainCtx); err != nil {
			b.logger.Warn("tts utterance drain did not complete before deadline", slog.Any("err", err))
		}
	}()
	go func() {
		defer wg.Done()
		b.drainStreamSessions(drainCtx)
	}()
	wg.Wait()
	if drainCancel != nil {
		drainCancel()
	}
}

func (b *Bot) closeGatewayAndWaitEvents(ctx context.Context, client *bot.Client, skipHandoff bool) int {
	if skipHandoff {
		b.pipeline.Shutdown(ctx)
		if client != nil {
			cCtx, cCancel := context.WithTimeout(ctx, 3*time.Second)
			client.Close(cCtx)
			cCancel()
		}
		evCtx, evCancel := context.WithTimeout(ctx, 5*time.Second)
		lastAcceptedSeq, _ := b.dispatcher.CloseAndWait(evCtx)
		evCancel()
		return lastAcceptedSeq
	}
	if client == nil || client.Gateway == nil {
		return 0
	}
	gwCtx, gwCancel := context.WithTimeout(ctx, 2*time.Second)
	client.Gateway.CloseWithCode(gwCtx, speech.HandoffCloseCode, "deploy handoff")
	gwCancel()

	evCtx, evCancel := context.WithTimeout(ctx, 5*time.Second)
	lastAcceptedSeq, evErr := b.dispatcher.CloseAndWait(evCtx)
	if evErr != nil {
		b.logger.Warn("in-flight gateway event drain incomplete; persisting contiguous completed seq",
			slog.Int("safe_seq", lastAcceptedSeq),
			slog.Any("err", evErr),
		)
	}
	evCancel()
	return lastAcceptedSeq
}

func (b *Bot) persistShutdownState(ctx context.Context, client *bot.Client, skipHandoff bool, lastAcceptedSeq int) bool {
	if b.store != nil {
		var rows []store.ActiveSession
		if !skipHandoff {
			snaps := b.pipeline.ActiveSessions()
			now := b.nowFn().UTC()
			rows = make([]store.ActiveSession, 0, len(snaps))
			for _, snap := range snaps {
				rows = append(rows, store.ActiveSession{
					GuildID:        snap.GuildID.String(),
					VoiceChannelID: snap.VoiceChannelID.String(),
					TextChannelID:  snap.TextChannelID.String(),
					SavedAt:        now,
				})
			}
		}
		b.activeSessMu.Lock()
		saveErr := b.store.SaveActiveSessions(ctx, rows)
		b.pendingRestoreLoaded = false
		b.pendingRestoreGuilds = nil
		b.activeSessMu.Unlock()
		if saveErr != nil {
			b.logger.Warn("failed to persist active tts sessions on shutdown", slog.Any("err", saveErr))
		}
	}

	if skipHandoff || b.cfg.DataDir == "" {
		return false
	}
	streamSnaps := b.snapshotStreamHandoff()
	if client != nil && client.Gateway != nil {
		state, ok := b.buildHandoffState(client, lastAcceptedSeq)
		if ok {
			state.StreamSessions = streamSnaps
			if err := WriteHandoffState(b.cfg.DataDir, state); err != nil {
				b.logger.Warn("failed to write deploy handoff state; falling back to normal close", slog.Any("err", err))
				return false
			}
			b.logger.Info("persisted deploy handoff state",
				slog.Int("sessions", len(state.Sessions)),
				slog.Int("stream_sessions", len(state.StreamSessions)),
				slog.Int("sequence", state.Gateway.Sequence),
				slog.Int("processed_ids", len(state.ProcessedMessageIDs)),
			)
			return true
		}
	}
	// Stream-only fallback: persist stream_sessions even when Discord Gateway is absent.
	if len(streamSnaps) > 0 {
		state := HandoffState{
			Version:        handoffStateVersion,
			SavedAt:        b.nowFn().UTC(),
			StreamSessions: streamSnaps,
		}
		if err := WriteHandoffState(b.cfg.DataDir, state); err != nil {
			b.logger.Warn("failed to write stream-only deploy handoff state", slog.Any("err", err))
		} else {
			b.logger.Info("persisted stream-only deploy handoff state",
				slog.Int("stream_sessions", len(state.StreamSessions)),
			)
		}
	}
	return false
}

func (b *Bot) teardownVoiceAndHTTP(ctx context.Context, client *bot.Client, skipHandoff, handoffSaved bool) {
	// Close all hijacked OBS WS sockets with Close 4000 (or 4010 on full stop) + explicit conn.Close()
	// BEFORE stopping TTS workers and BEFORE Priority 30 http.Server.Shutdown (C6).
	b.closeOBSForHandoff(ctx, skipHandoff)
	if handoffSaved {
		b.pipeline.ShutdownForHandoff(ctx)
		if client != nil {
			if client.Rest != nil {
				client.Rest.Close(ctx)
			}
			if client.HTTPServer != nil {
				client.HTTPServer.Close(ctx)
			}
		}
	} else if !skipHandoff {
		b.pipeline.Shutdown(ctx)
	}
}

func (b *Bot) shutdownRuntimeAndWorkers(ctx context.Context) {
	b.cancelAllPrewarms()
	b.mu.Lock()
	telCancel := b.telCancel
	telDone := b.telDone
	b.telCancel = nil
	b.telDone = nil
	b.mu.Unlock()
	if telCancel != nil {
		telCancel()
	}
	if telDone != nil {
		select {
		case <-telDone:
		case <-ctx.Done():
		}
	}
	if err := b.predictor.FlushAll(ctx); err != nil {
		b.logger.Warn("speaker activity flush on shutdown failed", slog.Any("err", err))
	}
	if err := b.telemetry.FlushWindow(ctx); err != nil {
		b.logger.Warn("tts telemetry flush on shutdown failed", slog.Any("err", err))
	}
	b.residency.Close()
	b.router.Shutdown(ctx)
	_ = b.chibi.Close()
	if err := b.openjtalk.Shutdown(ctx); err != nil {
		b.logger.Warn("openjtalk shutdown incomplete", slog.Any("err", err))
	}

	if b.vvPool != nil {
		if err := b.vvPool.Shutdown(ctx); err != nil {
			b.logger.Warn("voicevox pool shutdown incomplete", slog.Any("err", err))
		}
	} else if b.vvSupervisor != nil {
		if err := b.vvSupervisor.Shutdown(ctx); err != nil {
			b.logger.Warn("voicevox supervisor shutdown incomplete", slog.Any("err", err))
		}
	} else if b.voicevox != nil {
		if err := b.voicevox.UnloadAll(ctx); err != nil {
			b.logger.Debug("voicevox /v1/unload failed on shutdown", slog.Any("err", err))
		}
	}
}

func (b *Bot) idleMaintenanceDelay() time.Duration {
	d := max(b.cfg.Voicevox.StopGrace, b.cfg.OpenJTalk.StopGrace, b.cfg.Chibi.StopGrace)
	if d <= 0 {
		d = speech.DefaultVoicevoxStopGrace
	}
	return d + 2*time.Second
}

func (b *Bot) scheduleIdleMaintenance() {
	if b.shuttingDown.Load() {
		return
	}
	delay := b.idleMaintenanceDelay()
	b.idleMaintMu.Lock()
	if b.idleMaintTimer != nil {
		b.idleMaintTimer.Stop()
	}
	b.idleMaintGen++
	gen := b.idleMaintGen
	b.idleMaintTimer = time.AfterFunc(delay, func() {
		b.runIdleMaintenance(gen)
	})
	b.idleMaintMu.Unlock()
}

func (b *Bot) cancelIdleMaintenance() {
	b.idleMaintMu.Lock()
	b.idleMaintGen++
	if b.idleMaintTimer != nil {
		b.idleMaintTimer.Stop()
		b.idleMaintTimer = nil
	}
	b.idleMaintMu.Unlock()
}

func (b *Bot) runIdleMaintenance(gen uint64) {
	b.idleMaintMu.Lock()
	if b.idleMaintGen != gen {
		b.idleMaintMu.Unlock()
		return
	}
	b.idleMaintTimer = nil
	b.idleMaintMu.Unlock()

	if b.shuttingDown.Load() || b.ActiveSessionCount() > 0 {
		return
	}
	if b.store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = b.predictor.FlushAll(ctx)
		b.store.IdleMaintenance(ctx)
		cancel()
	}
	if drainable, ok := b.sharedEnc.(speech.IdleDrainable); ok {
		drainable.DrainIdle()
	}
	b.gcTuner.OnIdle()
	runtime.GC()
	debug.FreeOSMemory()
	speech.LogCgroupMemoryDiagnostic(b.logger, "idle_maintenance")
}
