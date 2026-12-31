package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/liria24/voicett/internal/authz"
	"github.com/liria24/voicett/internal/bot"
	"github.com/liria24/voicett/internal/oidc"
	"github.com/liria24/voicett/internal/server"
	"github.com/liria24/voicett/internal/store"
	"github.com/liria24/voicett/internal/supervisor"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "smoke" {
		if err := runSmoke(); err != nil {
			fmt.Fprintf(os.Stderr, "smoke error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if err := runServer(); err != nil {
		fmt.Fprintf(os.Stderr, "fatal: %v\n", err)
		os.Exit(1)
	}
}

func runServer() error {
	cfg, err := LoadConfig()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Initialize voicett.db synchronously and open audio_cache.db asynchronously so
	// Gateway RESUME (Lane A) starts within milliseconds after Railway Volume mount.
	st, err := store.OpenWithOptions(ctx, cfg.DataDir, store.WithAsyncAudioCache())
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() {
		cCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := st.Close(cCtx); err != nil {
			logger.Error("store close / wal_checkpoint failed", slog.Any("err", err))
		} else {
			logger.Info("sqlite store checkpointed and closed")
		}
	}()

	az := authz.NewAuthorizer(cfg.OwnerUserIDs)
	voiceBot := bot.NewBot(cfg.BotConfig(), st, az, logger)

	var oidcVerifier *oidc.Verifier
	if cfg.OIDCIssuer != "" {
		oidcVerifier, err = oidc.NewVerifier(oidc.Config{
			Issuer:          cfg.OIDCIssuer,
			Audience:        cfg.OIDCAudience,
			JWKSURL:         cfg.OIDCJWKSURL,
			AllowedSubjects: cfg.OIDCAllowedSubjects,
		})
		if err != nil {
			return fmt.Errorf("init oidc verifier: %w", err)
		}
		logger.Info("oidc verifier configured",
			slog.String("issuer", cfg.OIDCIssuer),
			slog.String("audience", cfg.OIDCAudience),
			slog.Int("allowed_subjects", len(cfg.OIDCAllowedSubjects)),
		)
		go func(v *oidc.Verifier) {
			wCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			if err := v.Warmup(wCtx); err != nil {
				logger.Warn("initial oidc jwks warmup failed; will retry on demand", slog.Any("err", err))
			} else {
				logger.Info("oidc jwks warmed up")
			}
		}(oidcVerifier)
	}

	var liveOIDCVerifier *oidc.Verifier
	var liveDelegationVerifier *oidc.DelegationVerifier
	if cfg.OIDCIssuer != "" && cfg.LiveDelegationPublicKeys != "" {
		parsedKeys, parseErr := oidc.ParseDelegationPublicKeys(cfg.LiveDelegationPublicKeys, cfg.LiveDelegationKeyID)
		if parseErr != nil {
			return fmt.Errorf("parse live delegation public keys: %w", parseErr)
		}
		liveDelegationVerifier, err = oidc.NewDelegationVerifier(oidc.DelegationConfig{
			Audience:   cfg.LiveOIDCAudience,
			PublicKeys: parsedKeys,
		})
		if err != nil {
			return fmt.Errorf("init live delegation verifier: %w", err)
		}
		var sharedJWKSCache *oidc.JWKSCache
		if oidcVerifier != nil {
			sharedJWKSCache = oidcVerifier.JWKSCache()
		}
		liveOIDCVerifier, err = oidc.NewVerifier(oidc.Config{
			Issuer:          cfg.OIDCIssuer,
			Audience:        cfg.LiveOIDCAudience,
			JWKSURL:         cfg.OIDCJWKSURL,
			AllowedSubjects: cfg.LiveOIDCAllowedSubjects,
			JWKSCache:       sharedJWKSCache,
		})
		if err != nil {
			return fmt.Errorf("init live oidc verifier: %w", err)
		}
		logger.Info("live two-stage auth configured",
			slog.String("audience", cfg.LiveOIDCAudience),
			slog.Int("delegation_keys", len(parsedKeys)),
		)
		if sharedJWKSCache == nil {
			go func(v *oidc.Verifier) {
				wCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				if err := v.Warmup(wCtx); err != nil {
					logger.Warn("initial live oidc jwks warmup failed; will retry on demand", slog.Any("err", err))
				}
			}(liveOIDCVerifier)
		}
	}

	var sup *supervisor.Supervisor
	httpMod := server.NewServer(
		server.Config{
			Addr: cfg.HTTPAddr,
			// Keep /health reachable while voiceBot drains any active utterance during deploy handoff.
			ShutdownPriority: supervisor.ShutdownPriorityDispatcher,
			HealthMetaProvider: func() server.HealthMeta {
				return server.HealthMeta{
					BootMode: voiceBot.BootMode(),
					Draining: voiceBot.Draining(),
				}
			},
			TelemetryBearerToken:   cfg.TelemetryBearerToken,
			OIDCVerifier:           oidcVerifier,
			LiveOIDCVerifier:       liveOIDCVerifier,
			LiveDelegationVerifier: liveDelegationVerifier,
			AllowStaticBearer:      cfg.OIDCAllowStaticBearer,
		},
		func() map[string]bool {
			if sup == nil {
				return map[string]bool{}
			}
			return sup.HealthSnapshot()
		},
		logger,
	)
	httpMod.SetHandlers(buildServerHandlers(voiceBot))
	voiceBot.SetAdminCacheInvalidator(httpMod.InvalidateAdminCache)
	if secTracker := voiceBot.SecurityTracker(); secTracker != nil {
		secTracker.SetBootID(httpMod.BootID())
		httpMod.SetSecurityTracker(secTracker)
	}

	sup = supervisor.NewSupervisor(
		logger,
		[]supervisor.Module{voiceBot, httpMod},
		supervisor.WithShutdownTimeout(cfg.ShutdownTimeout),
	)

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	if cfg.DevIdleShutdown > 0 || cfg.DevMaxUptime > 0 {
		logger.Info("dev auto-shutdown enabled",
			slog.Duration("idle_timeout", cfg.DevIdleShutdown),
			slog.Duration("max_uptime", cfg.DevMaxUptime),
		)
		autoStopDone := startDevAutoStop(
			runCtx,
			cancelRun,
			devAutoStopConfig{
				IdleTimeout: cfg.DevIdleShutdown,
				MaxUptime:   cfg.DevMaxUptime,
			},
			voiceBot,
			logger,
		)
		defer func() {
			cancelRun()
			<-autoStopDone
		}()
	}

	logger.Info("starting liria24/voicett runtime",
		slog.String("http_addr", cfg.HTTPAddr),
		slog.String("data_dir", cfg.DataDir),
		slog.String("voicevox_mode", cfg.VoicevoxMode),
	)
	return sup.Run(runCtx)
}

func buildServerHandlers(voiceBot *bot.Bot) server.Handlers {
	return server.Handlers{
		Telemetry:       adapt0(voiceBot.TelemetrySnapshot),
		AdminOwners:     adapt0(voiceBot.AdminOwnersSnapshot),
		AdminOverview:   adapt0(voiceBot.AdminOverviewSnapshot),
		AdminTimeSeries: adapt1(voiceBot.AdminTimeSeriesSnapshot),
		AdminGuilds:     adapt2(voiceBot.AdminGuildsSnapshot),
		AdminActivity:   adapt1(voiceBot.AdminDailyActivitySnapshot),
		AdminSecurity:   adapt0(voiceBot.AdminSecuritySnapshot),

		AdminFeedbackList:   adapt2(voiceBot.AdminListFeedback),
		AdminFeedbackUpdate: adapt2(voiceBot.AdminUpdateFeedbackStatus),
		AdminFeedbackDelete: adapt1(voiceBot.AdminDeleteFeedback),

		AdminBansList:   adapt2(voiceBot.AdminListBans),
		AdminBansCreate: adaptJSON0(voiceBot.AdminCreateBan),
		AdminBansDelete: adapt1(voiceBot.AdminDeleteBan),

		AdminChangelogList:         adapt2(voiceBot.AdminListChangelog),
		AdminChangelogCreate:       adaptJSON0(voiceBot.AdminCreateChangelog),
		AdminChangelogUpsertBySlug: adaptJSON1(voiceBot.AdminUpsertChangelogBySlug),
		AdminChangelogUpdate:       adaptJSON1(voiceBot.AdminUpdateChangelog),
		AdminChangelogSyncDiscord:  adapt1(voiceBot.AdminSyncChangelogDiscord),
		AdminChangelogDraftFailure: adaptJSON0(voiceBot.AdminNotifyChangelogDraftFailure),
		AdminChangelogDelete:       adapt1(voiceBot.AdminDeleteChangelog),

		AdminOfficialServerGet:        adapt2(voiceBot.AdminGetOfficialServer),
		AdminOfficialServerUpdate:     adaptJSON1(voiceBot.AdminUpdateOfficialServer),
		AdminOfficialServerReset:      adapt1(voiceBot.AdminResetOfficialServer),
		AdminOfficialServerTestReview: adapt0(voiceBot.AdminTestOfficialReviewChannel),

		AdminPresenceGet:    adapt0(voiceBot.AdminGetPresence),
		AdminPresenceUpdate: adaptJSON0(voiceBot.AdminUpdatePresence),
		AdminPresenceReset:  adapt0(voiceBot.AdminResetPresence),

		AdminFlagsList:   adapt0(voiceBot.AdminListFeatureFlags),
		AdminFlagsUpdate: adaptJSON1(voiceBot.AdminUpdateFeatureFlag),
		AdminFlagsReset:  adapt1(voiceBot.AdminResetFeatureFlag),

		LiveWorkspacesList:     adapt1(voiceBot.LiveListWorkspaces),
		LiveWorkspacesCreate:   adaptJSON1(voiceBot.LiveCreateWorkspace),
		LiveWorkspaceGet:       adapt2(voiceBot.LiveGetWorkspace),
		LiveWorkspaceUpdate:    adaptJSON2(voiceBot.LiveUpdateWorkspace),
		LiveWorkspaceDelete:    adapt2(voiceBot.LiveDeleteWorkspace),
		LiveSessionsList:       adapt2(voiceBot.LiveListSessions),
		LiveSessionsCreate:     adaptJSON2(voiceBot.LiveCreateSession),
		LiveSessionUpdate:      adaptJSON3(voiceBot.LiveUpdateSession),
		LiveSessionDelete:      adapt3(voiceBot.LiveDeleteSession),
		LiveSessionRotateToken: adapt3(voiceBot.LiveRotateSessionToken),
		LiveBindingsList:       adapt2(voiceBot.LiveListBindings),
		LiveBindingsUpsert:     adaptJSON2(voiceBot.LiveUpsertBinding),
		LiveBindingsDelete:     adapt3(voiceBot.LiveDeleteBinding),
		LiveDictList:           adapt2(voiceBot.LiveListDict),
		LiveDictUpsert:         adaptJSON2(voiceBot.LiveUpsertDict),
		LiveDictDelete:         adapt3(voiceBot.LiveDeleteDict),
		LiveWorkspaceStatus:    adapt2(voiceBot.LiveWorkspaceStatus),

		OBSWebSocket: voiceBot.OBSHub().ServeHTTP,
	}
}

func adaptResult[Res any](res Res, err error) (any, error) {
	if err != nil {
		return nil, mapBotAdminError(err)
	}
	return res, nil
}

func decodeJSONPayload[Req any](raw []byte) (Req, error) {
	var req Req
	if err := json.Unmarshal(raw, &req); err != nil {
		return req, cleanServerError{sentinel: server.ErrBadRequest, message: "invalid JSON payload"}
	}
	return req, nil
}

func adapt0[Res any](fn func(context.Context) (Res, error)) func(context.Context) (any, error) {
	return func(ctx context.Context) (any, error) { return adaptResult(fn(ctx)) }
}

func adapt1[A, Res any](fn func(context.Context, A) (Res, error)) func(context.Context, A) (any, error) {
	return func(ctx context.Context, a A) (any, error) { return adaptResult(fn(ctx, a)) }
}

func adapt2[A, B, Res any](fn func(context.Context, A, B) (Res, error)) func(context.Context, A, B) (any, error) {
	return func(ctx context.Context, a A, b B) (any, error) { return adaptResult(fn(ctx, a, b)) }
}

func adapt3[A, B, C, Res any](fn func(context.Context, A, B, C) (Res, error)) func(context.Context, A, B, C) (any, error) {
	return func(ctx context.Context, a A, b B, c C) (any, error) { return adaptResult(fn(ctx, a, b, c)) }
}

func adaptJSON0[Req, Res any](fn func(context.Context, Req) (Res, error)) func(context.Context, []byte) (any, error) {
	return func(ctx context.Context, raw []byte) (any, error) {
		req, err := decodeJSONPayload[Req](raw)
		if err != nil {
			return nil, err
		}
		return adaptResult(fn(ctx, req))
	}
}

func adaptJSON1[A, Req, Res any](fn func(context.Context, A, Req) (Res, error)) func(context.Context, A, []byte) (any, error) {
	return func(ctx context.Context, a A, raw []byte) (any, error) {
		req, err := decodeJSONPayload[Req](raw)
		if err != nil {
			return nil, err
		}
		return adaptResult(fn(ctx, a, req))
	}
}

func adaptJSON2[A, B, Req, Res any](fn func(context.Context, A, B, Req) (Res, error)) func(context.Context, A, B, []byte) (any, error) {
	return func(ctx context.Context, a A, b B, raw []byte) (any, error) {
		req, err := decodeJSONPayload[Req](raw)
		if err != nil {
			return nil, err
		}
		return adaptResult(fn(ctx, a, b, req))
	}
}

func adaptJSON3[A, B, C, Req, Res any](fn func(context.Context, A, B, C, Req) (Res, error)) func(context.Context, A, B, C, []byte) (any, error) {
	return func(ctx context.Context, a A, b B, c C, raw []byte) (any, error) {
		req, err := decodeJSONPayload[Req](raw)
		if err != nil {
			return nil, err
		}
		return adaptResult(fn(ctx, a, b, c, req))
	}
}

func mapBotAdminError(err error) error {
	switch {
	case errors.Is(err, bot.ErrLiveBanned):
		return cleanServerError{sentinel: server.ErrAccountSuspended, message: "access restricted"}
	case errors.Is(err, bot.ErrLiveForbidden):
		return cleanServerError{sentinel: server.ErrForbidden, message: "access denied"}
	case errors.Is(err, bot.ErrFeedbackNotFound),
		errors.Is(err, bot.ErrBanNotFound),
		errors.Is(err, bot.ErrChangelogNotFound),
		errors.Is(err, bot.ErrFeatureFlagNotFound),
		errors.Is(err, bot.ErrLiveNotFound):
		return cleanServerError{sentinel: server.ErrNotFound, message: err.Error()}
	case errors.Is(err, bot.ErrChangelogConflict),
		errors.Is(err, bot.ErrLiveConflict):
		return cleanServerError{sentinel: server.ErrConflict, message: err.Error()}
	case errors.Is(err, bot.ErrPresenceRateLimited):
		return cleanServerError{sentinel: server.ErrTooManyRequests, message: err.Error()}
	case errors.Is(err, bot.ErrOfficialServerUnavailable):
		return cleanServerError{sentinel: server.ErrServiceUnavailable, message: err.Error()}
	case errors.Is(err, bot.ErrInvalidFeedbackStatus),
		errors.Is(err, bot.ErrBanBadRequest),
		errors.Is(err, bot.ErrChangelogBadRequest),
		errors.Is(err, bot.ErrOfficialServerBadRequest),
		errors.Is(err, bot.ErrPresenceBadRequest),
		errors.Is(err, bot.ErrFeatureFlagBadRequest),
		errors.Is(err, bot.ErrLiveBadRequest):
		return cleanServerError{sentinel: server.ErrBadRequest, message: err.Error()}
	default:
		return err
	}
}

type cleanServerError struct {
	sentinel error
	message  string
}

func (e cleanServerError) Error() string { return e.message }
func (e cleanServerError) Unwrap() error { return e.sentinel }
