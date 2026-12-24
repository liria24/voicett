package bot

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/appemoji"
	"github.com/liria24/voicett/internal/authz"
	"github.com/liria24/voicett/internal/discordx"
	"github.com/liria24/voicett/internal/security"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
	"github.com/liria24/voicett/internal/supervisor"
)

const (
	defaultStatusMessage = "Let me in with /join"
	prewarmCallTimeout   = 60 * time.Second
	autoReconnectMaxAgeS = 120

	// BootModeCold indicates a standard cold startup without a deploy handoff.
	BootModeCold = "cold"
	// BootModeHandoffPending indicates Gateway RESUME / Voice reattach is in progress from handoff.json.
	BootModeHandoffPending = "handoff_pending"
	// BootModeHandoffResumed indicates Gateway RESUME and all active VC reattaches completed seamlessly.
	BootModeHandoffResumed = "handoff_resumed"
	// BootModeHandoffFallback indicates deploy handoff fell back to INVALID_SESSION IDENTIFY or VC leave+rejoin.
	BootModeHandoffFallback = "handoff_fallback"
)

const (
	bootModeCold int32 = iota
	bootModeHandoffPending
	bootModeHandoffResumed
	bootModeHandoffFallback
)

// VoicevoxConfig configures embedded or remote voicevox-go integration.
type VoicevoxConfig struct {
	Mode           string
	URL            string
	APIKey         string
	Bin            string
	UnixSocket     string
	ModelsDir      string
	VVMTier        string
	VVMTierSet     bool
	LazyCacheDir   string
	VVMBaseURL     string
	MaxRSSMB       int
	Threads        int
	MaxConcurrency int
	IdleTTL        time.Duration
	StopGrace      time.Duration
}

// OpenJTalkConfig configures the local Open JTalk worker integration.
type OpenJTalkConfig struct {
	Bin            string
	WorkerBin      string
	UnixSocket     string
	DicDir         string
	VoiceDir       string
	MaxConcurrency int
	IdleTTL        time.Duration
	StopGrace      time.Duration
}

// ChibiConfig configures lazy-loaded Chibi-TTS integration.
type ChibiConfig struct {
	ModelsDir      string
	WorkerBin      string
	UnixSocket     string
	IdleTTL        time.Duration
	StopGrace      time.Duration
	MaxConcurrency int
}

// ResidencyConfig configures single-engine mutual exclusion behavior.
type ResidencyConfig struct {
	SingleEngineMode     bool
	SingleEngineCooldown time.Duration
}

// Config configures the private TTS bot module (`tts`).
type Config struct {
	Token              string
	DataDir            string
	OwnerGuildID       snowflake.ID
	DisableJoinPrewarm bool
	Voicevox           VoicevoxConfig
	OpenJTalk          OpenJTalkConfig
	Chibi              ChibiConfig
	Residency          ResidencyConfig
	LogLevel           slog.Level
}

// Bot implements the private owner VC reader module (`tts`) supporting built-in Open JTalk,
// lazy-loaded Chibi-TTS, and embedded on-demand (or remote) voicevox-go with smart prewarming and unload.
type Bot struct {
	cfg           Config
	store         *store.Store
	authz         *authz.Authorizer
	emojis        *appemoji.Registry
	catalog       *speech.SpeakerCatalog
	prewarm       *speech.PrewarmTracker
	vvSupervisor  *speech.VoicevoxSupervisor
	wakeup        *speech.WakeupGate
	voicevox      *speech.VoicevoxClient
	chibi         *speech.ChibiProvider
	openjtalk     *speech.OpenJTalkProvider
	residency     *speech.ResidencyController
	telemetry     *speech.TelemetryCollector
	router        *speech.Router
	sharedEnc     speech.OpusEncoder
	dictCache     *speech.DictCache
	settingsCache *ttsSettingsCache
	guildMeta     *guildMetaCache
	pipeline      *speech.Pipeline
	security      *security.Tracker
	logger        *slog.Logger
	nowFn         func() time.Time
	startedAt     time.Time

	mu                sync.Mutex
	client            *bot.Client
	clientReady       atomic.Bool
	appID             atomic.Uint64
	appSynced         atomic.Bool
	shuttingDown      atomic.Bool
	bootCancel        context.CancelFunc
	telCancel         context.CancelFunc
	telDone           chan struct{}
	laneBCancel       context.CancelFunc
	laneBDone         chan struct{}
	idleMaintMu       sync.Mutex
	idleMaintTimer    *time.Timer
	idleMaintGen      uint64
	feedbackMu        sync.Mutex
	feedbackCooldowns map[snowflake.ID]time.Time
	activeSessMu      sync.Mutex
	voiceSearchMu     sync.RWMutex
	voiceSearchSynced bool
	voiceSearchAt     time.Time
	voiceSearchDef    []discord.AutocompleteChoice
	voiceSearchIdx    []voiceSearchEntry
	healthy           atomic.Bool
	prewarmCoord      *prewarmCoordinator
	componentRouter   *discordx.ComponentRouter
	msgDedup          *messageDedup
	lastSeen          *lastSeenTracker
	dispatcher        *trackedEventDispatcher

	handoffMu               sync.Mutex
	handoffPending          bool
	handoffFallback         bool
	handoffSavedAt          time.Time
	handoffSessions         map[snowflake.ID]HandoffVoiceSession
	handoffCleanTimer       *time.Timer
	handoffGen              uint64
	handoffReattachLeft     int
	handoffReattachDegraded bool
	bootMode                atomic.Int32
}

// NewBot creates a new TTS Bot module wired with Open JTalk, embedded/remote voicevox-go,
// smart prewarm/unload, guild dictionary caching, and bounded audio caching.
func NewBot(cfg Config, st *store.Store, az *authz.Authorizer, logger *slog.Logger) *Bot {
	if logger == nil {
		logger = slog.Default()
	}
	l := logger.With(slog.String("module", "voicett"))
	var (
		audioStore  store.AudioCacheStore
		configStore store.ConfigStore
		telStore    store.TelemetryStore
	)
	if st != nil {
		audioStore = st
		configStore = st
		telStore = st
	}
	catalog := speech.NewSpeakerCatalog(configStore, l)
	prewarm := speech.NewPrewarmTracker(speech.DefaultPrewarmCooldown)

	mode := strings.ToLower(strings.TrimSpace(cfg.Voicevox.Mode))
	if mode == "" {
		if strings.TrimSpace(cfg.Voicevox.URL) == "" {
			mode = speech.VoicevoxModeEmbedded
		} else {
			mode = speech.VoicevoxModeRemote
		}
	}

	cooldown := cfg.Residency.SingleEngineCooldown
	if cooldown <= 0 {
		cooldown = speech.DefaultSingleEngineCooldown
	}

	var (
		vvSup  *speech.VoicevoxSupervisor
		wakeup *speech.WakeupGate
		vv     *speech.VoicevoxClient
		chibi  *speech.ChibiProvider
	)
	residency := speech.NewResidencyController(speech.ResidencyControllerConfig{
		BaseMaxRSSMB: cfg.Voicevox.MaxRSSMB,
		ApplyPolicy: func(ctx context.Context, policy speech.VoicevoxPoolPolicy) error {
			if vv == nil {
				return nil
			}
			return vv.UpdatePoolPolicy(ctx, policy)
		},
		Logger: l,
	})
	arbiter := speech.NewEngineArbiter(residency, cooldown)
	vvOpts := []speech.VoicevoxOption{
		speech.WithVoicevoxAPIKey(cfg.Voicevox.APIKey),
		speech.WithSpeakerCatalog(catalog),
		speech.WithPrewarmTracker(prewarm),
		speech.WithVoicevoxOnModelUsed(residency.RecordVoicevoxModel),
		speech.WithVoicevoxMaxConcurrency(cfg.Voicevox.MaxConcurrency),
	}
	if cfg.Residency.SingleEngineMode {
		vvOpts = append(vvOpts, speech.WithVoicevoxBeforeLoad(func(ctx context.Context) {
			arbiter.BeforeLoad(ctx, speech.ProviderVoicevox)
		}))
	}
	if mode == speech.VoicevoxModeEmbedded {
		vvSup = speech.NewVoicevoxSupervisor(speech.VoicevoxSupervisorConfig{
			BinaryPath:      cfg.Voicevox.Bin,
			SocketPath:      cfg.Voicevox.UnixSocket,
			ModelsDir:       cfg.Voicevox.ModelsDir,
			OpenJTalkDicDir: cfg.OpenJTalk.DicDir,
			VVMTier:         cfg.Voicevox.VVMTier,
			VVMTierSet:      cfg.Voicevox.VVMTierSet,
			LazyCacheDir:    cfg.Voicevox.LazyCacheDir,
			MaxRSSMB:        cfg.Voicevox.MaxRSSMB,
			Threads:         cfg.Voicevox.Threads,
			VVMBaseURL:      cfg.Voicevox.VVMBaseURL,
			IdleTTL:         cfg.Voicevox.IdleTTL,
			StopGrace:       cfg.Voicevox.StopGrace,
			LogLevel:        cfg.LogLevel,
			OnExit:          prewarm.Reset,
			OnReady: func(ctx context.Context) {
				if err := residency.ApplyCurrentPolicy(ctx); err != nil {
					l.Debug("failed to apply initial residency policy to voicevox-go", slog.Any("err", err))
				}
			},
		}, l)
		vvOpts = append(vvOpts, speech.WithVoicevoxSupervisor(vvSup))
		vv = speech.NewVoicevoxClient("", nil, audioStore, l, vvOpts...)
	} else {
		wakeup = speech.NewWakeupGate(cfg.Voicevox.URL, l)
		vv = speech.NewVoicevoxClient(cfg.Voicevox.URL, wakeup, audioStore, l, vvOpts...)
	}

	sharedEnc := speech.NewOpusEncoder()
	ojt := speech.NewOpenJTalkProvider(speech.OpenJTalkConfig{
		BinaryPath:     cfg.OpenJTalk.Bin,
		WorkerBin:      cfg.OpenJTalk.WorkerBin,
		SocketPath:     cfg.OpenJTalk.UnixSocket,
		DicDir:         cfg.OpenJTalk.DicDir,
		VoiceDir:       cfg.OpenJTalk.VoiceDir,
		MaxConcurrency: cfg.OpenJTalk.MaxConcurrency,
		IdleTTL:        cfg.OpenJTalk.IdleTTL,
		StopGrace:      cfg.OpenJTalk.StopGrace,
		LogLevel:       cfg.LogLevel,
		OpusEncoder:    sharedEnc,
	}, l)
	chibiCfg := speech.ChibiConfig{
		ModelsDir:      cfg.Chibi.ModelsDir,
		WorkerBin:      cfg.Chibi.WorkerBin,
		SocketPath:     cfg.Chibi.UnixSocket,
		IdleTTL:        cfg.Chibi.IdleTTL,
		StopGrace:      cfg.Chibi.StopGrace,
		MaxConcurrency: cfg.Chibi.MaxConcurrency,
		LogLevel:       cfg.LogLevel,
		OpusEncoder:    sharedEnc,
	}
	if cfg.Residency.SingleEngineMode {
		chibiCfg.BeforeLoad = func(ctx context.Context) {
			arbiter.BeforeLoad(ctx, speech.ProviderChibi)
		}
	}
	chibi = speech.NewChibiProvider(chibiCfg, l)
	// Register Open JTalk as a passive eviction victim (ojt never evicts voicevox-go).
	arbiter.Register(chibi, vv, ojt)
	var vvMetrics, ojtMetrics, chibiMetrics speech.ProcessMetricsSource
	if vvSup != nil {
		vvMetrics = vvSup
	}
	if ojtSup := ojt.Supervisor(); ojtSup != nil {
		ojtMetrics = ojtSup
		if vvSup != nil {
			vvSup.SetPeerStateFunc(ojtSup.State)
			ojtSup.SetPeerStateFunc(vvSup.State)
		}
	}
	if chibiSup := chibi.Supervisor(); chibiSup != nil {
		chibiMetrics = chibiSup
	}
	telemetry := speech.NewTelemetryCollector(speech.TelemetryCollectorConfig{
		Store:            telStore,
		Residency:        residency,
		VoicevoxMetrics:  vvMetrics,
		OpenJTalkMetrics: ojtMetrics,
		ChibiMetrics:     chibiMetrics,
		Logger:           l,
	})
	routerOpts := []speech.RouterOption{speech.WithRouterTelemetry(telemetry)}
	if rescaler, ok := sharedEnc.(speech.OpusRescaler); ok {
		routerOpts = append(routerOpts, speech.WithRouterOpusRescaler(rescaler))
	}
	router := speech.NewRouter(audioStore, l, routerOpts, ojt, chibi, vv)
	dictCache := speech.NewDictCache(configStore, l)
	pipeline := speech.NewPipeline(router, l)

	b := &Bot{
		cfg:               cfg,
		store:             st,
		authz:             az,
		emojis:            appemoji.NewRegistry(l),
		catalog:           catalog,
		prewarm:           prewarm,
		vvSupervisor:      vvSup,
		wakeup:            wakeup,
		voicevox:          vv,
		chibi:             chibi,
		openjtalk:         ojt,
		residency:         residency,
		telemetry:         telemetry,
		router:            router,
		sharedEnc:         sharedEnc,
		dictCache:         dictCache,
		settingsCache:     newTTSSettingsCache(),
		guildMeta:         newGuildMetaCache(),
		pipeline:          pipeline,
		logger:            l,
		nowFn:             time.Now,
		startedAt:         time.Now().UTC(),
		feedbackCooldowns: make(map[snowflake.ID]time.Time),
		msgDedup:          newMessageDedup(maxProcessedMessageIDs),
		lastSeen:          newLastSeenTracker(),
		handoffSessions:   make(map[snowflake.ID]HandoffVoiceSession),
	}
	b.security = security.NewTracker(func() time.Time { return b.nowFn() })
	b.prewarmCoord = newPrewarmCoordinator(pipeline, prewarm, vv, chibi, l, func() time.Time { return b.nowFn() })
	b.componentRouter = b.newComponentRouter()
	b.dispatcher = newTrackedEventDispatcher(b, l)

	idleManaged := []speech.IdleManagedProvider{ojt, chibi, vv}
	pipeline.SetOnSessionJoined(func(guildID snowflake.ID) {
		b.cancelIdleMaintenance()
		for _, p := range idleManaged {
			p.CancelIdleStop()
		}
		active := pipeline.ActiveSessionCount()
		residency.OnSessionsChanged(active)
		telemetry.ObserveActiveVCs(active)
		telemetry.ObserveGuildSessionJoined(guildID.String())
	})
	pipeline.SetOnAllSessionsClosed(func(ctx context.Context) {
		b.cancelAllPrewarms()
		residency.OnSessionsChanged(0)
		telemetry.ObserveActiveVCs(0)
		for _, p := range idleManaged {
			p.ScheduleIdleStop(ctx)
		}
		b.scheduleIdleMaintenance()
	})
	pipeline.SetOnSessionLeft(func(guildID snowflake.ID) {
		b.cancelGuildPrewarms(guildID)
		b.lastSeen.DeleteGuild(guildID)
		active := pipeline.ActiveSessionCount()
		residency.OnSessionsChanged(active)
		telemetry.ObserveActiveVCs(active)
		telemetry.ObserveGuildSessionLeft(guildID.String())
		if b.store == nil {
			return
		}
		dCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := b.store.DeleteActiveSession(dCtx, guildID.String()); err != nil {
			b.logger.Warn("failed to delete tts active session", slog.String("guild_id", guildID.String()), slog.Any("err", err))
		}
	})

	return b
}

// Catalog returns the speaker catalog managed by this Bot.
func (b *Bot) Catalog() *speech.SpeakerCatalog { return b.catalog }

// Router returns the multi-provider speech Router managed by this Bot.
func (b *Bot) Router() *speech.Router { return b.router }

// Pipeline returns the voice playback Pipeline managed by this Bot.
func (b *Bot) Pipeline() *speech.Pipeline { return b.pipeline }

// VoicevoxSupervisor returns the embedded voicevox-go supervisor (nil in remote mode).
func (b *Bot) VoicevoxSupervisor() *speech.VoicevoxSupervisor { return b.vvSupervisor }

// Chibi returns the lazy-loaded Chibi-TTS provider managed by this Bot.
func (b *Bot) Chibi() *speech.ChibiProvider { return b.chibi }

// OpenJTalk returns the local Open JTalk provider managed by this Bot.
func (b *Bot) OpenJTalk() *speech.OpenJTalkProvider { return b.openjtalk }

// Residency returns the dynamic RAM ResidencyController managed by this Bot.
func (b *Bot) Residency() *speech.ResidencyController { return b.residency }

// SecurityTracker returns the lightweight in-memory security telemetry tracker.
func (b *Bot) SecurityTracker() *security.Tracker { return b.security }

func (b *Bot) recordDMRejected(userID snowflake.ID, kind string) {
	if b.security == nil {
		return
	}
	actor := ""
	if userID != 0 {
		actor = userID.String()
	}
	b.security.RecordDMRejected(actor, kind)
}

func (b *Bot) recordPermDenied(guildID *snowflake.ID, userID snowflake.ID, action string) {
	if b.security == nil {
		return
	}
	gid := ""
	if guildID != nil && *guildID != 0 {
		gid = guildID.String()
	}
	actor := ""
	if userID != 0 {
		actor = userID.String()
	}
	b.security.RecordPermissionDenied(gid, actor, action)
}

func (b *Bot) isOwner(userID snowflake.ID) bool {
	return b.authz != nil && b.authz.IsOwner(userID)
}

// TelemetrySnapshot returns sleep-safe live runtime metrics plus 24h/7d SQLite rollups.
func (b *Bot) TelemetrySnapshot(ctx context.Context) (speech.TelemetryResponse, error) {
	return b.telemetry.Snapshot(ctx)
}

// SampleAndTelemetrySnapshot samples already-running processes without waking sleeping workers
// (bounded to a short probe budget + cooldown so admin snapshots never stall on busy engines)
// and returns the refreshed telemetry snapshot.
func (b *Bot) SampleAndTelemetrySnapshot(ctx context.Context) (speech.TelemetryResponse, error) {
	b.telemetry.SampleOnceBounded(ctx, 2*time.Second, 350*time.Millisecond)
	return b.telemetry.Snapshot(ctx)
}

// SyncEmbeddedCatalogOnStartup runs `voicevox-go --dump-speakers` (zero ONNX RAM) only when
// the catalog is empty or the (vvm_tier, binary fingerprint) changed since the last sync.
func (b *Bot) SyncEmbeddedCatalogOnStartup(ctx context.Context) error {
	if b.vvSupervisor == nil {
		return nil
	}
	fp, err := b.vvSupervisor.BinaryFingerprint()
	if err != nil {
		return err
	}
	tier := b.vvSupervisor.ResolvedVVMTier()

	needSync := !b.catalog.IsSynced()
	if !needSync && b.store != nil {
		meta, err := b.store.GetCatalogMeta(ctx)
		if err != nil {
			needSync = true
		} else if meta == nil || meta.VVMTier != tier || meta.BinFingerprint != fp {
			needSync = true
		}
	}
	if !needSync {
		return nil
	}

	styles, err := b.vvSupervisor.DumpSpeakers(ctx)
	if err != nil {
		return err
	}
	if len(styles) == 0 {
		return nil
	}
	now := b.nowFn().UTC()
	meta := store.CatalogMeta{
		VVMTier:        tier,
		BinFingerprint: fp,
		SyncedAt:       now,
	}
	if err := b.catalog.UpdateFromSpeakersWithMeta(ctx, styles, meta); err != nil {
		return err
	}
	b.invalidateVoiceSearchIndex()
	b.logger.Info("synced embedded voicevox speaker catalog",
		slog.String("vvm_tier", tier),
		slog.Int("styles", len(styles)),
	)
	return nil
}

// Name returns the supervisor module name.
func (b *Bot) Name() string { return "voicett" }

// ShutdownPriority places tts voice session teardown in the workers phase.
func (b *Bot) ShutdownPriority() int { return supervisor.ShutdownPriorityWorkers }

// Healthy reports whether the tts module is active.
func (b *Bot) Healthy() bool { return b.healthy.Load() }

// Draining reports whether the bot has started graceful shutdown/handoff draining.
func (b *Bot) Draining() bool { return b.shuttingDown.Load() }

// BootMode returns how the current process started ("cold", "handoff_pending",
// "handoff_resumed", or "handoff_fallback") without acquiring locks.
func (b *Bot) BootMode() string {
	switch b.bootMode.Load() {
	case bootModeHandoffPending:
		return BootModeHandoffPending
	case bootModeHandoffResumed:
		return BootModeHandoffResumed
	case bootModeHandoffFallback:
		return BootModeHandoffFallback
	default:
		return BootModeCold
	}
}

func (b *Bot) setBootMode(mode int32) {
	b.bootMode.Store(mode)
}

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
	defer func() {
		b.mu.Lock()
		sd := b.shuttingDown.Load()
		b.mu.Unlock()
		if !sd {
			telCancel()
			<-telDone
		}
	}()

	if b.cfg.Token == "" {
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
		<-ctx.Done()
		return nil
	}

	var handoff *HandoffState
	if b.cfg.DataDir != "" {
		h, hErr := ConsumeHandoffState(b.cfg.DataDir)
		if hErr != nil {
			b.logger.Warn("failed to load deploy handoff state; falling back to fresh IDENTIFY", slog.Any("err", hErr))
		} else {
			handoff = h
		}
	}
	resuming := handoff != nil && handoff.CanResume(b.nowFn().UTC())
	if handoff != nil && !resuming {
		b.logger.Info("skipping stale or incomplete deploy handoff state; using fresh IDENTIFY",
			slog.Time("saved_at", handoff.SavedAt),
		)
	}

	gwOpts := []gateway.ConfigOpt{
		gateway.WithCompression(gateway.CompressionZlibPayload),
		gateway.WithIntents(
			gateway.IntentGuilds,
			gateway.IntentGuildVoiceStates,
			gateway.IntentGuildMessages,
			gateway.IntentMessageContent,
		),
		gateway.WithPresenceOpts(
			gateway.WithCustomActivity(defaultStatusMessage),
			gateway.WithOnlineStatus(discord.OnlineStatusOnline),
		),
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

	// On cold start, run catalog sync in parallel with disgo client construction + REST bootstrap.
	var coldCatalogDone chan struct{}
	if !resuming && b.vvSupervisor != nil {
		coldCatalogDone = make(chan struct{})
		go func() {
			defer close(coldCatalogDone)
			syncCtx, syncCancel := context.WithTimeout(bootCtx, 15*time.Second)
			defer syncCancel()
			if err := b.SyncEmbeddedCatalogOnStartup(syncCtx); err != nil && bootCtx.Err() == nil {
				b.logger.Warn("embedded voicevox startup catalog sync failed", slog.Any("err", err))
			}
		}()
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
		return fmt.Errorf("tts disgo.New: %w", err)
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
				b.setHealthyIfRunning(false)
				b.logger.Error("gateway closed unexpectedly and can't reconnect",
					slog.Int("shard_id", g.ShardID()),
					slog.Any("err", closeErr),
				)
			},
			directOpts...,
		)
	}

	b.mu.Lock()
	if b.shuttingDown.Load() {
		b.mu.Unlock()
		cCtx, cCancel := context.WithTimeout(context.Background(), 5*time.Second)
		client.Close(cCtx)
		cCancel()
		return nil
	}
	b.client = client
	b.clientReady.Store(true)
	b.mu.Unlock()
	defer func() {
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
	}()

	if resuming {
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
		defer func() {
			laneBCancel()
			<-laneBDone
		}()
	} else {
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
	}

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

	<-ctx.Done()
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

	b.handoffMu.Lock()
	b.handoffGen++
	b.handoffReattachLeft = 0
	b.handoffReattachDegraded = false
	if b.handoffCleanTimer != nil {
		b.handoffCleanTimer.Stop()
		b.handoffCleanTimer = nil
	}
	clear(b.handoffSessions)
	b.handoffPending = false
	b.handoffFallback = false
	b.handoffMu.Unlock()

	// 1-2. Drain any currently-playing single message to completion while keeping Gateway open
	// and continuing to accept newly arriving chat messages into guild queues.
	// Keep b.healthy true throughout active utterance drain so /health accurately reports
	// live Discord voice availability (with draining=true) until Gateway actually closes.
	b.pipeline.BeginDrain()
	drainCtx := ctx
	var drainCancel context.CancelFunc
	if deadline, ok := ctx.Deadline(); ok {
		rem := time.Until(deadline)
		reserve := min(10*time.Second, rem/3)
		if rem > reserve {
			drainCtx, drainCancel = context.WithDeadline(ctx, deadline.Add(-reserve))
		}
	}
	if err := b.pipeline.WaitDrain(drainCtx); err != nil {
		b.logger.Warn("tts utterance drain did not complete before deadline", slog.Any("err", err))
	}
	if drainCancel != nil {
		drainCancel()
	}

	// 3. Close Gateway with non-1000/1001 code (4000) to stop receiving events while preserving
	// the Discord session and VC membership, then freeze & wait for tracked in-flight event handlers.
	b.mu.Lock()
	b.healthy.Store(false)
	client := b.client
	b.client = nil
	b.clientReady.Store(false)
	b.mu.Unlock()

	var lastAcceptedSeq int
	if client != nil && client.Gateway != nil {
		gwCtx, gwCancel := context.WithTimeout(ctx, 2*time.Second)
		client.Gateway.CloseWithCode(gwCtx, speech.HandoffCloseCode, "deploy handoff")
		gwCancel()

		evCtx, evCancel := context.WithTimeout(ctx, 5*time.Second)
		var evErr error
		lastAcceptedSeq, evErr = b.dispatcher.CloseAndWait(evCtx)
		if evErr != nil {
			b.logger.Warn("in-flight gateway event drain incomplete; persisting contiguous completed seq",
				slog.Int("safe_seq", lastAcceptedSeq),
				slog.Any("err", evErr),
			)
		}
		evCancel()
	}

	// 4. Snapshot and atomically persist handoff.json + SQLite active_sessions backup.
	if b.store != nil {
		snaps := b.pipeline.ActiveSessions()
		now := b.nowFn().UTC()
		rows := make([]store.ActiveSession, 0, len(snaps))
		for _, snap := range snaps {
			rows = append(rows, store.ActiveSession{
				GuildID:        snap.GuildID.String(),
				VoiceChannelID: snap.VoiceChannelID.String(),
				TextChannelID:  snap.TextChannelID.String(),
				SavedAt:        now,
			})
		}
		b.activeSessMu.Lock()
		saveErr := b.store.SaveActiveSessions(ctx, rows)
		b.activeSessMu.Unlock()
		if saveErr != nil {
			b.logger.Warn("failed to persist active tts sessions on shutdown", slog.Any("err", saveErr))
		}
	}

	handoffSaved := false
	if client != nil && client.Gateway != nil && b.cfg.DataDir != "" {
		if state, ok := b.buildHandoffState(client, lastAcceptedSeq); ok {
			if err := WriteHandoffState(b.cfg.DataDir, state); err != nil {
				b.logger.Warn("failed to write deploy handoff state; falling back to normal close", slog.Any("err", err))
			} else {
				handoffSaved = true
				b.logger.Info("persisted deploy handoff state",
					slog.Int("sessions", len(state.Sessions)),
					slog.Int("sequence", state.Gateway.Sequence),
					slog.Int("processed_ids", len(state.ProcessedMessageIDs)),
				)
			}
		}
	}

	if laneBDone != nil {
		lbCtx, lbCancel := context.WithTimeout(ctx, 2*time.Second)
		select {
		case <-laneBDone:
		case <-lbCtx.Done():
		}
		lbCancel()
	}

	// 5. Detach local voice sockets without sending Opcode 4 when handoff succeeded;
	// otherwise perform standard disconnect & client close.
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
	} else {
		b.pipeline.Shutdown(ctx)
	}

	// 6. Tear down prewarms, telemetry, residency, router, and local TTS workers.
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
	if err := b.telemetry.FlushWindow(ctx); err != nil {
		b.logger.Warn("tts telemetry flush on shutdown failed", slog.Any("err", err))
	}
	b.residency.Close()
	b.router.Shutdown(ctx)
	// Close Chibi before Open JTalk so Chibi stops borrowing the shared OpusEncoder pool before disposal.
	_ = b.chibi.Close()
	if err := b.openjtalk.Shutdown(ctx); err != nil {
		b.logger.Warn("openjtalk shutdown incomplete", slog.Any("err", err))
	}

	if b.vvSupervisor != nil {
		if err := b.vvSupervisor.Shutdown(ctx); err != nil {
			b.logger.Warn("voicevox supervisor shutdown incomplete", slog.Any("err", err))
		}
	} else if b.voicevox != nil {
		if err := b.voicevox.UnloadAll(ctx); err != nil {
			b.logger.Debug("voicevox /v1/unload failed on shutdown", slog.Any("err", err))
		}
	}

	if !handoffSaved && client != nil {
		client.Close(ctx)
	}
	return nil
}

func (b *Bot) onReady(e *events.Ready) {
	b.logger.Info("tts logged in", slog.String("user", e.User.Tag()))
	b.pipeline.SetVoiceManager(e.Client().VoiceManager, e.User.ID)
	b.handleHandoffReadyFallback()

	if b.appSynced.Load() {
		return
	}
	client := e.Client()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if app, err := client.Rest.GetCurrentApplication(rest.WithCtx(ctx)); err == nil {
			b.authz.SyncApplication(app)
			b.appID.Store(uint64(app.ID))
			b.appSynced.Store(true)
		}
	}()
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

	if b.shuttingDown.Load() || b.pipeline.ActiveSessionCount() > 0 {
		return
	}
	if b.store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		b.store.IdleMaintenance(ctx)
		cancel()
	}
	if drainable, ok := b.sharedEnc.(speech.IdleDrainable); ok {
		drainable.DrainIdle()
	}
	runtime.GC()
	debug.FreeOSMemory()
	speech.LogCgroupMemoryDiagnostic(b.logger, "idle_maintenance")
}

func (b *Bot) onGuildReady(e *events.GuildReady) {
	if e.Guild.ID == 0 || b.shuttingDown.Load() {
		return
	}
	b.guildMeta.UpsertCacheGuild(e.Guild)
	client := e.Client()
	guildID := e.Guild.ID
	collectMembers := func(vcID snowflake.ID) map[snowflake.ID]struct{} {
		members := make(map[snowflake.ID]struct{})
		for vs := range client.Caches.VoiceStates(guildID) {
			if vs.ChannelID == nil || *vs.ChannelID != vcID || vs.UserID == client.ID() {
				continue
			}
			if m, ok := client.Caches.Member(guildID, vs.UserID); ok && m.User.Bot {
				continue
			}
			members[vs.UserID] = struct{}{}
		}
		return members
	}

	if hs, ok := b.popHandoffFallbackSession(guildID); ok {
		// Begin buffering live MESSAGE_CREATE synchronously before launching REST recovery
		// so live messages arriving during the REST call merge in ascending snowflake ID order.
		if client.Rest != nil {
			b.dispatcher.BeginGuildRESTRecovery(guildID)
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			b.handleGuildReadyHandoffFallback(ctx, guildID, hs, disgoVoiceInspector{client: client}, collectMembers(hs.VoiceChannelID), client.Rest)
		}()
		return
	}

	go func() {
		if b.shuttingDown.Load() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = b.autoReconnectGuild(ctx, guildID, disgoVoiceInspector{client: client}, collectMembers)
	}()
}

func (b *Bot) onGuildJoin(e *events.GuildJoin) {
	if e.Guild.ID == 0 {
		return
	}
	_, existed := b.guildMeta.Get(e.Guild.ID)
	b.guildMeta.UpsertCacheGuild(e.Guild)
	if !existed {
		b.security.RecordGuildJoin(e.Guild.ID.String())
	}
}

func (b *Bot) onGuildUpdate(e *events.GuildUpdate) {
	if e.Guild.ID == 0 {
		return
	}
	b.guildMeta.UpdateGuild(e.Guild)
}

func (b *Bot) onGuildLeave(e *events.GuildLeave) {
	if e.GuildID == 0 {
		return
	}
	gid := e.GuildID.String()
	b.guildMeta.Delete(e.GuildID)
	b.dictCache.Invalidate(gid)
	b.lastSeen.DeleteGuild(e.GuildID)
	b.settingsCache.InvalidateGuild(gid)
	b.cancelGuildPrewarms(e.GuildID)
	b.pipeline.CleanupGuild(e.GuildID)
	b.security.RecordGuildLeave(gid)
}

func (b *Bot) popActiveSessionIfRunning(ctx context.Context, guildID string) (*store.ActiveSession, error) {
	if b.store == nil || b.shuttingDown.Load() {
		return nil, nil
	}
	b.activeSessMu.Lock()
	defer b.activeSessMu.Unlock()
	if b.shuttingDown.Load() {
		return nil, nil
	}
	return b.store.PopActiveSession(ctx, guildID)
}

func (b *Bot) autoReconnectGuild(
	ctx context.Context,
	guildID snowflake.ID,
	inspector speech.VoiceChannelInspector,
	initialMembers func(vcID snowflake.ID) map[snowflake.ID]struct{},
) (bool, error) {
	if b.store == nil || b.shuttingDown.Load() {
		return false, nil
	}
	saved, err := b.popActiveSessionIfRunning(ctx, guildID.String())
	if err != nil {
		b.logger.Warn("failed to pop saved tts session", slog.String("guild_id", guildID.String()), slog.Any("err", err))
		return false, err
	}
	if saved == nil {
		return false, nil
	}
	if b.nowFn().UTC().Unix()-saved.SavedAt.Unix() > autoReconnectMaxAgeS {
		b.logger.Info("skipping stale saved tts session",
			slog.String("guild_id", guildID.String()),
			slog.Time("saved_at", saved.SavedAt),
		)
		return false, nil
	}

	vcID, err := snowflake.Parse(saved.VoiceChannelID)
	if err != nil || vcID == 0 {
		return false, fmt.Errorf("invalid saved voice_channel_id %q", saved.VoiceChannelID)
	}
	tcID, err := snowflake.Parse(saved.TextChannelID)
	if err != nil || tcID == 0 {
		return false, fmt.Errorf("invalid saved text_channel_id %q", saved.TextChannelID)
	}
	if inspector != nil && inspector.IsStageChannel(vcID) {
		return false, nil
	}

	var members map[snowflake.ID]struct{}
	if initialMembers != nil {
		members = initialMembers(vcID)
	}
	if len(members) == 0 {
		b.logger.Info("skipping auto-reconnect; no non-bot members in VC",
			slog.String("guild_id", guildID.String()),
			slog.String("voice_channel_id", vcID.String()),
		)
		return false, nil
	}

	joined, err := b.pipeline.JoinIfNotConnected(context.Background(), guildID, vcID, tcID, members, func(openErr error) {
		if openErr != nil {
			b.logger.Error("auto-reconnect voice open failed", slog.String("guild_id", guildID.String()), slog.Any("err", openErr))
		}
	})
	if err != nil {
		b.logger.Warn("auto-reconnect join failed", slog.String("guild_id", guildID.String()), slog.Any("err", err))
		return false, err
	}
	if !joined {
		return false, nil
	}
	if cfg, err := b.loadGuildSettings(ctx, guildID.String()); err == nil {
		b.pipeline.SetAutoReadVCChat(guildID, cfg.AutoReadTextInVoice)
	} else {
		b.pipeline.SetAutoReadVCChat(guildID, false)
	}
	b.logger.Info("auto-reconnected tts session after restart",
		slog.String("guild_id", guildID.String()),
		slog.String("voice_channel_id", vcID.String()),
		slog.String("text_channel_id", tcID.String()),
	)
	return true, nil
}

func (b *Bot) onGuildVoiceStateUpdate(e *events.GuildVoiceStateUpdate) {
	if e.VoiceState.GuildID == 0 {
		return
	}
	b.pipeline.HandleVoiceStateUpdate(e.VoiceState, e.Member.User.Bot)
}

func (b *Bot) onVoiceServerUpdate(e *events.VoiceServerUpdate) {
	if e.GuildID == 0 {
		return
	}
	b.pipeline.HandleVoiceServerUpdate(e.GuildID, e.Endpoint, e.Token)
}

func shouldIgnoreTTSMessage(raw string) bool {
	content := strings.TrimSpace(raw)
	if content == "" {
		return true
	}
	return strings.HasPrefix(content, "/") || strings.HasPrefix(content, ";") || strings.HasPrefix(content, "；")
}

func (b *Bot) onGuildMessageCreate(e *events.GuildMessageCreate) {
	b.handleIncomingGuildMessageWithID(
		e.GuildID,
		e.ChannelID,
		e.Message.ID,
		e.Message.Author.ID,
		e.Message.Author.Bot,
		e.Message.Author.System,
		e.Message.Content,
	)
}

func (b *Bot) handleIncomingGuildMessage(guildID, channelID, authorID snowflake.ID, isBot, isSystem bool, rawContent string) bool {
	return b.handleIncomingGuildMessageWithID(guildID, channelID, 0, authorID, isBot, isSystem, rawContent)
}

func (b *Bot) handleIncomingGuildMessageWithID(guildID, channelID, messageID, authorID snowflake.ID, isBot, isSystem bool, rawContent string) bool {
	if guildID == 0 {
		return false
	}
	vcID, monitoredTC, connected := b.pipeline.MonitoredChannels(guildID)
	if !connected {
		return false
	}
	// Fast-path channel filter before string sanitization or SQLite access.
	if !speech.ShouldMonitorChannel(vcID, monitoredTC, channelID, true) {
		return false
	}
	if isBot || isSystem {
		if messageID != 0 {
			b.lastSeen.Record(guildID, channelID, messageID)
		}
		return false
	}
	content := strings.TrimSpace(rawContent)
	if shouldIgnoreTTSMessage(content) {
		if messageID != 0 {
			b.lastSeen.Record(guildID, channelID, messageID)
		}
		return false
	}
	if messageID != 0 && b.msgDedup.Has(messageID) {
		return false
	}

	// Bound DB lookups by CloseAndWait's deadline once CloseAndWait starts (never during WaitDrain).
	ctx, cancel := b.dispatcher.handlerDBContext(3 * time.Second)
	guildStr := guildID.String()
	req, guildCfg, _, err := b.resolveOrAssignUserSynthesisRequest(ctx, guildStr, authorID.String())
	if err != nil {
		if ctx.Err() != nil {
			// Aborted by timeout / CloseAndWait deadline: leave lastSeen & msgDedup untouched
			// so Gateway RESUME (from min(inFlightSeq)-1) or REST fallback replays this message.
			cancel()
			return false
		}
		b.logger.Warn("tts settings lookup failed; disabling TiV fallback for this message",
			slog.String("guild_id", guildStr),
			slog.Any("err", err),
		)
		guildCfg.AutoReadTextInVoice = false
	}
	if !speech.ShouldMonitorChannel(vcID, monitoredTC, channelID, guildCfg.AutoReadTextInVoice) {
		cancel()
		if messageID != 0 {
			b.lastSeen.Record(guildID, channelID, messageID)
		}
		return false
	}
	if guildCfg.ReadVCMembersOnly && !b.pipeline.IsMemberInVC(guildID, authorID) {
		cancel()
		if messageID != 0 {
			b.lastSeen.Record(guildID, channelID, messageID)
		}
		return false
	}
	dictRules := b.dictCache.Get(ctx, guildStr)
	dbCanceled := ctx.Err() != nil
	cancel()
	if dbCanceled {
		return false
	}

	if !b.msgDedup.Add(messageID) {
		if messageID != 0 {
			b.lastSeen.Record(guildID, channelID, messageID)
		}
		return false
	}
	if _, err := b.pipeline.EnqueueTextWithMessageID(
		guildID,
		channelID,
		messageID,
		content,
		req,
		dictRules,
		guildCfg.MaxChars,
		guildCfg.AutoReadTextInVoice,
	); err != nil {
		b.security.RecordTTSEnqueueError(guildStr, "enqueue_failed")
		b.logger.Warn("failed to enqueue tts text",
			slog.String("guild_id", guildStr),
			slog.Any("err", err),
		)
		return false
	}
	if messageID != 0 {
		b.lastSeen.Record(guildID, channelID, messageID)
	}
	return true
}

func (b *Bot) invalidateGuildSettings(guildID string) {
	b.settingsCache.InvalidateGuild(guildID)
}

func (b *Bot) invalidateUserPref(guildID, userID string) {
	b.settingsCache.InvalidateUser(guildID, userID)
}

func (b *Bot) cancelGuildPrewarms(guildID snowflake.ID) {
	b.prewarmCoord.cancelGuildPrewarms(guildID)
}

func (b *Bot) cancelAllPrewarms() {
	b.prewarmCoord.cancelAllPrewarms()
}

func (b *Bot) runChibiPrewarm(guildID snowflake.ID) bool {
	return b.prewarmCoord.runChibiPrewarm(guildID)
}

// handleJoinPrewarm warms ONLY the /join caller's voice model asynchronously when using chibi or voicevox.
// Cooldown is stamped ONLY after /v1/prewarm succeeds (inside VoicevoxClient.Prewarm).
// When the caller uses openjtalk or chibi, zero requests are sent so voicevox-go stays asleep.
func (b *Bot) handleJoinPrewarm(guildID, callerID snowflake.ID) {
	if b.cfg.DisableJoinPrewarm {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	req, _, _, err := b.resolveUserSynthesisRequest(ctx, guildID.String(), callerID.String())
	cancel()
	if err != nil {
		b.logger.Debug("skipping caller /join prewarm due to settings lookup error",
			slog.String("guild_id", guildID.String()),
			slog.Any("err", err),
		)
		return
	}

	if req.Provider == speech.ProviderChibi {
		go b.runChibiPrewarm(guildID)
		return
	}
	if req.Provider != speech.ProviderVoicevox {
		return
	}
	styleID := req.StyleID

	go b.runJoinPrewarm(guildID, styleID)
}

func (b *Bot) runJoinPrewarm(guildID snowflake.ID, styleID int) {
	b.prewarmCoord.runJoinPrewarm(guildID, styleID)
}

type disgoVoiceInspector struct {
	client *bot.Client
}

func (d disgoVoiceInspector) IsStageChannel(channelID snowflake.ID) bool {
	if d.client == nil || channelID == 0 {
		return false
	}
	ch, ok := d.client.Caches.Channel(channelID)
	return ok && ch.Type() == discord.ChannelTypeGuildStageVoice
}

func (d disgoVoiceInspector) NonBotMemberCount(guildID, channelID snowflake.ID) (int, bool) {
	if d.client == nil || guildID == 0 || channelID == 0 {
		return 0, false
	}
	count := 0
	for vs := range d.client.Caches.VoiceStates(guildID) {
		if vs.ChannelID == nil || *vs.ChannelID != channelID || vs.UserID == d.client.ID() {
			continue
		}
		if m, ok := d.client.Caches.Member(guildID, vs.UserID); ok && m.User.Bot {
			continue
		}
		count++
	}
	return count, true
}

func (d disgoVoiceInspector) IsMemberInChannel(guildID, channelID, userID snowflake.ID) (bool, bool) {
	if d.client == nil || guildID == 0 || channelID == 0 || userID == 0 {
		return false, false
	}
	vs, ok := d.client.Caches.VoiceState(guildID, userID)
	if !ok || vs.ChannelID == nil {
		return false, true
	}
	return *vs.ChannelID == channelID, true
}
