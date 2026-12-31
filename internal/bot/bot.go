package bot

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/appemoji"
	"github.com/liria24/voicett/internal/authz"
	"github.com/liria24/voicett/internal/discordx"
	"github.com/liria24/voicett/internal/obs"
	"github.com/liria24/voicett/internal/security"
	"github.com/liria24/voicett/internal/session"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
	"github.com/liria24/voicett/internal/streamsource"
	"github.com/liria24/voicett/internal/supervisor"
	"golang.org/x/sync/singleflight"
)

const (
	defaultStatusMessage = store.DefaultBotPresenceActivityText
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
	Mode                string
	URL                 string
	APIKey              string
	Bin                 string
	UnixSocket          string
	ModelsDir           string
	VVMTier             string
	VVMTierSet          bool
	LazyCacheDir        string
	LazyCacheMaxMB      int
	VVMBaseURL          string
	MaxRSSMB            int
	Threads             int
	ThreadsSet          bool
	MaxConcurrency      int
	MaxWorkers          int
	ConcurrentSessions  *bool
	ConcurrentPerWorker int
	ORTOptLevel         int
	IdleTTL             time.Duration
	StopGrace           time.Duration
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
	Token                      string
	DataDir                    string
	PublicBaseURL              string
	PrivacyHMACKey             string
	WebSyncSigningPrivateKey   string
	TwitchClientID             string
	YouTubeDailyQuotaBudget    int
	YouTubeSharedQuotaDisabled bool
	OwnerGuildID               snowflake.ID
	DisableJoinPrewarm         bool
	DisableTypingPrewarm       bool
	Voicevox                   VoicevoxConfig
	OpenJTalk                  OpenJTalkConfig
	Chibi                      ChibiConfig
	Residency                  ResidencyConfig
	LogLevel                   slog.Level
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
	vvPool        *speech.VoicevoxPool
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

	mu                     sync.Mutex
	client                 *bot.Client
	clientReady            atomic.Bool
	appID                  atomic.Uint64
	appSynced              atomic.Bool
	shuttingDown           atomic.Bool
	skipHandoff            atomic.Bool
	lastActivityUnixNano   atomic.Int64
	bootCancel             context.CancelFunc
	telCancel              context.CancelFunc
	telDone                chan struct{}
	laneBCancel            context.CancelFunc
	laneBDone              chan struct{}
	idleMaintMu            sync.Mutex
	idleMaintTimer         *time.Timer
	idleMaintGen           uint64
	feedbackLimiter        *feedbackLimiter
	changelog              *changelogState
	officialPermMu         sync.Mutex
	officialPermCache      map[string]userGuildPermCacheEntry
	webSyncSigner          *es256SyncSigner
	webSyncHTTP            *http.Client
	presence               *presenceController
	flagsMu                sync.Mutex
	flagsSnap              atomic.Pointer[featureFlagSnapshot]
	privacyMu              sync.Mutex
	privacyHasher          atomic.Pointer[store.PrivacyHasher]
	bansMu                 sync.Mutex
	bansSnap               atomic.Pointer[banSnapshot]
	bansRetryAfterUnix     atomic.Int64
	retentionPurgeMu       sync.Mutex
	nextRetentionPurgeUnix atomic.Int64
	guildDeparturesMu      sync.Mutex
	guildDeparturesLoaded  bool
	guildDepartures        map[string]struct{}
	guildDepartureGen      map[string]uint64
	activeSessMu           sync.Mutex
	pendingRestoreLoaded   bool
	pendingRestoreGuilds   map[string]struct{}
	voiceSearch            *voiceSearchIndex
	healthy                atomic.Bool
	predictor              *speakerPredictor
	prewarmCoord           *prewarmCoordinator
	componentRouter        *discordx.ComponentRouter
	msgDedup               *messageDedup
	lastSeen               *lastSeenTracker
	gcTuner                *gcTuner
	coordinator            *session.Coordinator
	obsHub                 *obs.Hub
	streamMu               sync.Mutex
	streamSessions         map[string]*managedStreamSession
	restoredStreams        map[string]HandoffStreamSession
	streamTokenClient      streamsource.TokenProvider
	streamSourceMu         sync.Mutex
	globalStreamSources    map[string]*managedStreamSource
	sourceGen              map[string]uint64
	workspaceDemand        map[string]bool
	sourceStopTimers       map[string]*time.Timer
	streamIdleGrace        time.Duration
	streamSourceFactory    func(sourceKey, ownerAccountID string, binding store.WorkspaceBinding) streamsource.ChatSource
	dispatcher             *trackedEventDispatcher
	handoff                *handoffCoordinator
	adminCacheInvalidate   atomic.Pointer[func(prefix string)]
	officialGuildScanGroup singleflight.Group
}

type speechStack struct {
	catalog      *speech.SpeakerCatalog
	prewarm      *speech.PrewarmTracker
	vvPool       *speech.VoicevoxPool
	vvSupervisor *speech.VoicevoxSupervisor
	wakeup       *speech.WakeupGate
	voicevox     *speech.VoicevoxClient
	chibi        *speech.ChibiProvider
	openjtalk    *speech.OpenJTalkProvider
	residency    *speech.ResidencyController
	telemetry    *speech.TelemetryCollector
	router       *speech.Router
	sharedEnc    speech.OpusEncoder
	dictCache    *speech.DictCache
	pipeline     *speech.Pipeline
}

func buildSpeechStack(
	cfg Config,
	st *store.Store,
	l *slog.Logger,
	onTelFlush func(context.Context),
	onTelDailyPrune func(context.Context, time.Time),
) speechStack {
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
		vvPool *speech.VoicevoxPool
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
		vvPool = speech.NewVoicevoxPool(speech.VoicevoxPoolConfig{
			BaseConfig: speech.VoicevoxSupervisorConfig{
				BinaryPath:          cfg.Voicevox.Bin,
				SocketPath:          cfg.Voicevox.UnixSocket,
				ModelsDir:           cfg.Voicevox.ModelsDir,
				OpenJTalkDicDir:     cfg.OpenJTalk.DicDir,
				VVMTier:             cfg.Voicevox.VVMTier,
				VVMTierSet:          cfg.Voicevox.VVMTierSet,
				LazyCacheDir:        cfg.Voicevox.LazyCacheDir,
				LazyCacheMaxMB:      cfg.Voicevox.LazyCacheMaxMB,
				MaxRSSMB:            cfg.Voicevox.MaxRSSMB,
				Threads:             cfg.Voicevox.Threads,
				ThreadsSet:          cfg.Voicevox.ThreadsSet,
				ConcurrentSessions:  cfg.Voicevox.ConcurrentSessions,
				ConcurrentPerWorker: cfg.Voicevox.ConcurrentPerWorker,
				ORTOptLevel:         cfg.Voicevox.ORTOptLevel,
				VVMBaseURL:          cfg.Voicevox.VVMBaseURL,
				IdleTTL:             cfg.Voicevox.IdleTTL,
				StopGrace:           cfg.Voicevox.StopGrace,
				LogLevel:            cfg.LogLevel,
				OnExit:              prewarm.Reset,
				OnReady: func(ctx context.Context) {
					if err := residency.ApplyCurrentPolicy(ctx); err != nil {
						l.Debug("failed to apply initial residency policy to voicevox-go", slog.Any("err", err))
					}
				},
			},
			MaxWorkers:          cfg.Voicevox.MaxWorkers,
			ConcurrentPerWorker: cfg.Voicevox.ConcurrentPerWorker,
			ActiveVCsFn:         residency.ActiveVCs,
			ChildBudgetMB:       residency.ChildBudgetMB(),
		}, l)
		vvSup = vvPool.Primary()
		vvOpts = append(vvOpts, speech.WithVoicevoxPool(vvPool))
		vv = speech.NewVoicevoxClient("", nil, l, vvOpts...)
	} else {
		wakeup = speech.NewWakeupGate(cfg.Voicevox.URL, l)
		vv = speech.NewVoicevoxClient(cfg.Voicevox.URL, wakeup, l, vvOpts...)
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
	if vvPool != nil {
		vvMetrics = vvPool
	} else if vvSup != nil {
		vvMetrics = vvSup
	}
	if ojtSup := ojt.Supervisor(); ojtSup != nil {
		ojtMetrics = ojtSup
		if vvPool != nil {
			vvPool.SetPeerStateFunc(ojtSup.State)
			ojtSup.SetPeerStateFunc(vvPool.State)
		} else if vvSup != nil {
			vvSup.SetPeerStateFunc(ojtSup.State)
			ojtSup.SetPeerStateFunc(vvSup.State)
		}
	}
	if chibiSup := chibi.Supervisor(); chibiSup != nil {
		chibiMetrics = chibiSup
	}
	var audioCacheEvictionsFn func() int64
	if hs, ok := audioStore.(store.AudioCacheKeyHintStore); ok {
		audioCacheEvictionsFn = hs.AudioCacheEvictions
	}
	telemetry := speech.NewTelemetryCollector(speech.TelemetryCollectorConfig{
		Store:               telStore,
		Residency:           residency,
		VoicevoxMetrics:     vvMetrics,
		OpenJTalkMetrics:    ojtMetrics,
		ChibiMetrics:        chibiMetrics,
		AudioCacheEvictions: audioCacheEvictionsFn,
		Logger:              l,
		OnFlush:             onTelFlush,
		OnDailyPrune:        onTelDailyPrune,
	})
	routerOpts := []speech.RouterOption{speech.WithRouterTelemetry(telemetry)}
	if rescaler, ok := sharedEnc.(speech.OpusRescaler); ok {
		routerOpts = append(routerOpts, speech.WithRouterOpusRescaler(rescaler))
	}
	router := speech.NewRouter(audioStore, l, routerOpts, ojt, chibi, vv)
	telemetry.SetSentenceSplitHitsFunc(router.SentenceSplitHits)
	dictCache := speech.NewDictCache(configStore, l)
	pipeline := speech.NewPipeline(router, l)

	return speechStack{
		catalog:      catalog,
		prewarm:      prewarm,
		vvPool:       vvPool,
		vvSupervisor: vvSup,
		wakeup:       wakeup,
		voicevox:     vv,
		chibi:        chibi,
		openjtalk:    ojt,
		residency:    residency,
		telemetry:    telemetry,
		router:       router,
		sharedEnc:    sharedEnc,
		dictCache:    dictCache,
		pipeline:     pipeline,
	}
}

// NewBot creates a new TTS Bot module wired with Open JTalk, embedded/remote voicevox-go,
// smart prewarm/unload, guild dictionary caching, and bounded audio caching.
func NewBot(cfg Config, st *store.Store, az *authz.Authorizer, logger *slog.Logger) *Bot {
	if logger == nil {
		logger = slog.Default()
	}
	l := logger.With(slog.String("module", "voicett"))

	var (
		predictor *speakerPredictor
		botRef    *Bot
	)
	stack := buildSpeechStack(
		cfg,
		st,
		l,
		func(ctx context.Context) {
			if predictor != nil {
				_ = predictor.FlushAll(ctx)
			}
		},
		func(ctx context.Context, cutoff time.Time) {
			if predictor != nil {
				_, _ = predictor.Prune(ctx, cutoff)
			}
			if botRef != nil {
				botRef.runRetentionPurgeIfDue(ctx)
			}
		},
	)

	b := &Bot{
		cfg:             cfg,
		store:           st,
		authz:           az,
		emojis:          appemoji.NewRegistry(l),
		catalog:         stack.catalog,
		prewarm:         stack.prewarm,
		vvPool:          stack.vvPool,
		vvSupervisor:    stack.vvSupervisor,
		wakeup:          stack.wakeup,
		voicevox:        stack.voicevox,
		chibi:           stack.chibi,
		openjtalk:       stack.openjtalk,
		residency:       stack.residency,
		telemetry:       stack.telemetry,
		router:          stack.router,
		sharedEnc:       stack.sharedEnc,
		dictCache:       stack.dictCache,
		settingsCache:   newTTSSettingsCache(),
		guildMeta:       newGuildMetaCache(),
		pipeline:        stack.pipeline,
		logger:          l,
		nowFn:           time.Now,
		startedAt:       time.Now().UTC(),
		feedbackLimiter: newFeedbackLimiter(),
		changelog:       newChangelogState(),
		presence:        newPresenceController(),
		voiceSearch:     newVoiceSearchIndex(),
		webSyncHTTP:     &http.Client{Timeout: 12 * time.Second},
		msgDedup:        newMessageDedup(maxProcessedMessageIDs),
		lastSeen:        newLastSeenTracker(),
		gcTuner:         newGCTuner(),
		handoff:         newHandoffCoordinator(),
	}
	botRef = b
	if signer, err := newES256SyncSigner(cfg.WebSyncSigningPrivateKey); err != nil {
		l.Warn("invalid WEB_SYNC_SIGNING_PRIVATE_KEY; Discord-triggered Web post-publish sync disabled", slog.Any("err", err))
	} else {
		b.webSyncSigner = signer
	}
	var activityStore store.SpeakerActivityStore
	if st != nil {
		activityStore = st
	}
	predictor = newSpeakerPredictor(activityStore, func() time.Time { return b.nowFn() }, l)
	b.predictor = predictor
	b.flagsSnap.Store(newDefaultFeatureFlagSnapshot())
	b.lastActivityUnixNano.Store(b.nowFn().UnixNano())
	b.security = security.NewTracker(func() time.Time { return b.nowFn() })
	b.prewarmCoord = newPrewarmCoordinator(
		stack.pipeline,
		stack.prewarm,
		stack.voicevox,
		stack.chibi,
		stack.residency,
		stack.telemetry,
		cfg.Residency.SingleEngineMode,
		l,
		func() time.Time { return b.nowFn() },
	)
	b.componentRouter = b.newComponentRouter()
	b.dispatcher = newTrackedEventDispatcher(b, l)

	idleManaged := []speech.IdleManagedProvider{stack.openjtalk, stack.chibi, stack.voicevox}
	b.coordinator = session.NewCoordinator(session.CoordinatorHooks{
		IdleProviders: idleManaged,
		OnWake:        b.cancelIdleMaintenance,
		OnAllIdle: func(_ context.Context) {
			b.scheduleIdleMaintenance()
		},
		OnResidencyDemandChanged: func(demand int) {
			stack.residency.OnSessionsChanged(demand)
		},
		OnActiveCountChanged: func(totalActive int) {
			b.gcTuner.OnSessionsChanged(totalActive)
		},
		OnTelemetryActiveChanged: func(totalActive int) {
			stack.telemetry.ObserveActiveVCs(totalActive)
		},
	})
	stack.pipeline.SetOnNextQueuedTask(func(guildID snowflake.ID, next speech.UtteranceTask) {
		b.handleQueueNextPrewarm(guildID, next)
	})
	stack.pipeline.SetOnSessionJoined(func(guildID snowflake.ID) {
		b.touchActivity()
		b.coordinator.SetDiscordVCActive(stack.pipeline.ActiveSessionCount())
		stack.telemetry.ObserveGuildSessionJoined(guildID.String())
	})
	stack.pipeline.SetOnAllSessionsClosed(func(_ context.Context) {
		b.touchActivity()
		b.cancelAllPrewarms()
		b.coordinator.SetDiscordVCActive(stack.pipeline.ActiveSessionCount())
	})
	stack.pipeline.SetOnSessionLeft(func(guildID snowflake.ID) {
		b.touchActivity()
		b.cancelGuildPrewarms(guildID)
		b.lastSeen.DeleteGuild(guildID)
		b.coordinator.SetDiscordVCActive(stack.pipeline.ActiveSessionCount())
		stack.telemetry.ObserveGuildSessionLeft(guildID.String())
		if b.store == nil {
			return
		}
		b.activeSessMu.Lock()
		if b.pendingRestoreGuilds != nil {
			delete(b.pendingRestoreGuilds, guildID.String())
		}
		b.activeSessMu.Unlock()
		dCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := b.predictor.FlushGuild(dCtx, guildID.String()); err != nil {
			b.logger.Debug("failed to flush guild speaker activity on session leave", slog.String("guild_id", guildID.String()), slog.Any("err", err))
		}
		if err := b.store.DeleteActiveSession(dCtx, guildID.String()); err != nil {
			b.logger.Warn("failed to delete tts active session", slog.String("guild_id", guildID.String()), slog.Any("err", err))
		}
	})

	b.streamSessions = make(map[string]*managedStreamSession)
	b.restoredStreams = make(map[string]HandoffStreamSession)
	b.globalStreamSources = make(map[string]*managedStreamSource)
	b.sourceGen = make(map[string]uint64)
	b.workspaceDemand = make(map[string]bool)
	b.sourceStopTimers = make(map[string]*time.Timer)
	if b.webSyncSigner != nil && strings.TrimSpace(b.cfg.PublicBaseURL) != "" {
		b.streamTokenClient = streamsource.NewTokenClient(streamsource.TokenClientConfig{
			PublicBaseURL: b.cfg.PublicBaseURL,
			Signer:        b.webSyncSigner,
			HTTPClient:    b.webSyncHTTP,
			Now:           func() time.Time { return b.nowFn() },
		})
	}
	var obsAuth obs.TokenAuthenticator
	if st != nil {
		obsAuth = banAwareOBSAuthenticator{bot: b, store: st}
	}
	b.obsHub = obs.NewHub(obs.HubConfig{
		Authenticator:        obsAuth,
		Logger:               l,
		OnClientCountChanged: b.handleOBSClientCountChanged,
		NextSeqProvider:      b.nextStreamUtteranceSeq,
	})

	return b
}

func (b *Bot) touchActivity() {
	if b == nil {
		return
	}
	b.lastActivityUnixNano.Store(b.nowFn().UnixNano())
}

// SetAdminCacheInvalidator registers a callback (typically Server.InvalidateAdminCache)
// invoked when out-of-band Discord interactions mutate admin-visible state such as changelogs or feedback.
func (b *Bot) SetAdminCacheInvalidator(fn func(prefix string)) {
	if b == nil {
		return
	}
	if fn == nil {
		b.adminCacheInvalidate.Store(nil)
		return
	}
	b.adminCacheInvalidate.Store(&fn)
}

func (b *Bot) invalidateAdminCache(prefix string) {
	if b == nil || prefix == "" {
		return
	}
	if p := b.adminCacheInvalidate.Load(); p != nil && *p != nil {
		(*p)(prefix)
	}
}

// DisableHandoffOnShutdown configures the next Shutdown call to disconnect VCs and Gateway
// cleanly without writing handoff.json or active_sessions (used by dev/staging auto-stop).
func (b *Bot) DisableHandoffOnShutdown() {
	if b == nil {
		return
	}
	b.skipHandoff.Store(true)
}

// ActiveSessionCount returns the combined count of active Discord VC sessions and audible livestream sessions.
func (b *Bot) ActiveSessionCount() int {
	if b == nil {
		return 0
	}
	if b.coordinator != nil {
		return b.coordinator.TotalActiveSessions()
	}
	if b.pipeline != nil {
		return b.pipeline.ActiveSessionCount()
	}
	return 0
}

// LastActivityAt returns the timestamp of the last recorded interaction, monitored message,
// or voice session transition.
func (b *Bot) LastActivityAt() time.Time {
	if b == nil {
		return time.Time{}
	}
	ns := b.lastActivityUnixNano.Load()
	if ns == 0 {
		return b.startedAt
	}
	return time.Unix(0, ns)
}

// Catalog returns the speaker catalog managed by this Bot.
func (b *Bot) Catalog() *speech.SpeakerCatalog { return b.catalog }

// Router returns the multi-provider speech Router managed by this Bot.
func (b *Bot) Router() *speech.Router { return b.router }

// Pipeline returns the voice playback Pipeline managed by this Bot.
func (b *Bot) Pipeline() *speech.Pipeline { return b.pipeline }

// SessionCoordinator returns the unified Discord VC + livestream SessionCoordinator.
func (b *Bot) SessionCoordinator() *session.Coordinator { return b.coordinator }

// VoicevoxPool returns the embedded voicevox-go worker pool (nil in remote mode).
func (b *Bot) VoicevoxPool() *speech.VoicevoxPool { return b.vvPool }

// VoicevoxSupervisor returns the primary embedded voicevox-go supervisor (nil in remote mode).
func (b *Bot) VoicevoxSupervisor() *speech.VoicevoxSupervisor { return b.vvSupervisor }

// Chibi returns the lazy-loaded Chibi-TTS provider managed by this Bot.
func (b *Bot) Chibi() *speech.ChibiProvider { return b.chibi }

// OpenJTalk returns the local Open JTalk provider managed by this Bot.
func (b *Bot) OpenJTalk() *speech.OpenJTalkProvider { return b.openjtalk }

// Residency returns the dynamic RAM ResidencyController managed by this Bot.
func (b *Bot) Residency() *speech.ResidencyController { return b.residency }

// SecurityTracker returns the lightweight in-memory security telemetry tracker.
func (b *Bot) SecurityTracker() *security.Tracker { return b.security }

func (b *Bot) discordClient() *bot.Client {
	b.mu.Lock()
	c := b.client
	b.mu.Unlock()
	return c
}

func (b *Bot) recordDMRejected(userID snowflake.ID, kind string) {
	if b.security == nil {
		return
	}
	b.security.RecordDMRejected(b.pseudonymizeDiscordUserID(userID), kind)
}

func (b *Bot) recordPermDenied(guildID *snowflake.ID, userID snowflake.ID, action string) {
	if b.security == nil {
		return
	}
	gid := ""
	if guildID != nil && *guildID != 0 {
		gid = b.pseudonymizeDiscordGuildID(*guildID)
	}
	b.security.RecordPermissionDenied(gid, b.pseudonymizeDiscordUserID(userID), action)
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
	return b.handoff.BootMode()
}

func (b *Bot) setBootMode(mode int32) {
	b.handoff.setBootMode(mode)
}
