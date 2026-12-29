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

	var studioOIDCVerifier *oidc.Verifier
	var studioDelegationVerifier *oidc.DelegationVerifier
	if cfg.OIDCIssuer != "" && cfg.StudioDelegationPublicKeys != "" {
		parsedKeys, parseErr := oidc.ParseDelegationPublicKeys(cfg.StudioDelegationPublicKeys, cfg.StudioDelegationKeyID)
		if parseErr != nil {
			return fmt.Errorf("parse studio delegation public keys: %w", parseErr)
		}
		studioDelegationVerifier, err = oidc.NewDelegationVerifier(oidc.DelegationConfig{
			Audience:   cfg.StudioOIDCAudience,
			PublicKeys: parsedKeys,
		})
		if err != nil {
			return fmt.Errorf("init studio delegation verifier: %w", err)
		}
		studioOIDCVerifier, err = oidc.NewVerifier(oidc.Config{
			Issuer:          cfg.OIDCIssuer,
			Audience:        cfg.StudioOIDCAudience,
			JWKSURL:         cfg.OIDCJWKSURL,
			AllowedSubjects: cfg.StudioOIDCAllowedSubjects,
		})
		if err != nil {
			return fmt.Errorf("init studio oidc verifier: %w", err)
		}
		logger.Info("studio two-stage auth configured",
			slog.String("audience", cfg.StudioOIDCAudience),
			slog.Int("delegation_keys", len(parsedKeys)),
		)
		go func(v *oidc.Verifier) {
			wCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			if err := v.Warmup(wCtx); err != nil {
				logger.Warn("initial studio oidc jwks warmup failed; will retry on demand", slog.Any("err", err))
			}
		}(studioOIDCVerifier)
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
			TelemetryBearerToken:     cfg.TelemetryBearerToken,
			OIDCVerifier:             oidcVerifier,
			StudioOIDCVerifier:       studioOIDCVerifier,
			StudioDelegationVerifier: studioDelegationVerifier,
			AllowStaticBearer:        cfg.OIDCAllowStaticBearer,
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
		Telemetry:       adminNoArg(voiceBot.TelemetrySnapshot),
		AdminOwners:     adminNoArg(voiceBot.AdminOwnersSnapshot),
		AdminOverview:   adminNoArg(voiceBot.AdminOverviewSnapshot),
		AdminTimeSeries: adminArg1(voiceBot.AdminTimeSeriesSnapshot),
		AdminGuilds:     adminArg2(voiceBot.AdminGuildsSnapshot),
		AdminActivity:   adminArg1(voiceBot.AdminDailyActivitySnapshot),
		AdminSecurity:   adminNoArg(voiceBot.AdminSecuritySnapshot),

		AdminFeedbackList:   adminArg2(voiceBot.AdminListFeedback),
		AdminFeedbackUpdate: adminArg2(voiceBot.AdminUpdateFeedbackStatus),

		AdminChangelogList:         adminArg2(voiceBot.AdminListChangelog),
		AdminChangelogCreate:       adminJSONBody(voiceBot.AdminCreateChangelog),
		AdminChangelogUpsertBySlug: adminKeyJSONBody(voiceBot.AdminUpsertChangelogBySlug),
		AdminChangelogUpdate:       adminKeyJSONBody(voiceBot.AdminUpdateChangelog),
		AdminChangelogSyncDiscord:  adminArg1(voiceBot.AdminSyncChangelogDiscord),
		AdminChangelogDraftFailure: adminJSONBody(voiceBot.AdminNotifyChangelogDraftFailure),
		AdminChangelogDelete:       adminArg1(voiceBot.AdminDeleteChangelog),

		AdminOfficialServerGet:        adminArg2(voiceBot.AdminGetOfficialServer),
		AdminOfficialServerUpdate:     adminKeyJSONBody(voiceBot.AdminUpdateOfficialServer),
		AdminOfficialServerReset:      adminArg1(voiceBot.AdminResetOfficialServer),
		AdminOfficialServerTestReview: adminNoArg(voiceBot.AdminTestOfficialReviewChannel),

		AdminPresenceGet:    adminNoArg(voiceBot.AdminGetPresence),
		AdminPresenceUpdate: adminJSONBody(voiceBot.AdminUpdatePresence),
		AdminPresenceReset:  adminNoArg(voiceBot.AdminResetPresence),

		AdminFlagsList:   adminNoArg(voiceBot.AdminListFeatureFlags),
		AdminFlagsUpdate: adminKeyJSONBody(voiceBot.AdminUpdateFeatureFlag),
		AdminFlagsReset:  adminArg1(voiceBot.AdminResetFeatureFlag),

		StudioWorkspacesList:     studioNoArg(voiceBot.StudioListWorkspaces),
		StudioWorkspacesCreate:   studioJSONBody(voiceBot.StudioCreateWorkspace),
		StudioWorkspaceGet:       studioArg1(voiceBot.StudioGetWorkspace),
		StudioWorkspaceUpdate:    studioKeyJSONBody(voiceBot.StudioUpdateWorkspace),
		StudioWorkspaceDelete:    studioArg1(voiceBot.StudioDeleteWorkspace),
		StudioSessionsList:       studioArg1(voiceBot.StudioListSessions),
		StudioSessionsCreate:     studioKeyJSONBody(voiceBot.StudioCreateSession),
		StudioSessionUpdate:      studioKey2JSONBody(voiceBot.StudioUpdateSession),
		StudioSessionDelete:      studioArg2(voiceBot.StudioDeleteSession),
		StudioSessionRotateToken: studioArg2(voiceBot.StudioRotateSessionToken),
		StudioBindingsList:       studioArg1(voiceBot.StudioListBindings),
		StudioBindingsUpsert:     studioKeyJSONBody(voiceBot.StudioUpsertBinding),
		StudioBindingsDelete:     studioArg2(voiceBot.StudioDeleteBinding),
		StudioDictList:           studioArg1(voiceBot.StudioListDict),
		StudioDictUpsert:         studioKeyJSONBody(voiceBot.StudioUpsertDict),
		StudioDictDelete:         studioArg2(voiceBot.StudioDeleteDict),
		StudioWorkspaceStatus:    studioArg1(voiceBot.StudioWorkspaceStatus),

		OBSWebSocket: voiceBot.OBSHub().ServeHTTP,
	}
}

func studioNoArg[Res any](fn func(context.Context, oidc.StudioActorClaims) (Res, error)) func(context.Context, oidc.StudioActorClaims) (any, error) {
	return func(ctx context.Context, actor oidc.StudioActorClaims) (any, error) {
		res, err := fn(ctx, actor)
		if err != nil {
			return nil, mapBotAdminError(err)
		}
		return res, nil
	}
}

func studioArg1[A, Res any](fn func(context.Context, oidc.StudioActorClaims, A) (Res, error)) func(context.Context, oidc.StudioActorClaims, A) (any, error) {
	return func(ctx context.Context, actor oidc.StudioActorClaims, a A) (any, error) {
		res, err := fn(ctx, actor, a)
		if err != nil {
			return nil, mapBotAdminError(err)
		}
		return res, nil
	}
}

func studioArg2[A, B, Res any](fn func(context.Context, oidc.StudioActorClaims, A, B) (Res, error)) func(context.Context, oidc.StudioActorClaims, A, B) (any, error) {
	return func(ctx context.Context, actor oidc.StudioActorClaims, a A, b B) (any, error) {
		res, err := fn(ctx, actor, a, b)
		if err != nil {
			return nil, mapBotAdminError(err)
		}
		return res, nil
	}
}

func studioJSONBody[Req, Res any](fn func(context.Context, oidc.StudioActorClaims, Req) (Res, error)) func(context.Context, oidc.StudioActorClaims, []byte) (any, error) {
	return func(ctx context.Context, actor oidc.StudioActorClaims, raw []byte) (any, error) {
		var req Req
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, cleanServerError{sentinel: server.ErrBadRequest, message: "invalid JSON payload"}
		}
		res, err := fn(ctx, actor, req)
		if err != nil {
			return nil, mapBotAdminError(err)
		}
		return res, nil
	}
}

func studioKeyJSONBody[K, Req, Res any](fn func(context.Context, oidc.StudioActorClaims, K, Req) (Res, error)) func(context.Context, oidc.StudioActorClaims, K, []byte) (any, error) {
	return func(ctx context.Context, actor oidc.StudioActorClaims, key K, raw []byte) (any, error) {
		var req Req
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, cleanServerError{sentinel: server.ErrBadRequest, message: "invalid JSON payload"}
		}
		res, err := fn(ctx, actor, key, req)
		if err != nil {
			return nil, mapBotAdminError(err)
		}
		return res, nil
	}
}

func studioKey2JSONBody[K1, K2, Req, Res any](fn func(context.Context, oidc.StudioActorClaims, K1, K2, Req) (Res, error)) func(context.Context, oidc.StudioActorClaims, K1, K2, []byte) (any, error) {
	return func(ctx context.Context, actor oidc.StudioActorClaims, k1 K1, k2 K2, raw []byte) (any, error) {
		var req Req
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, cleanServerError{sentinel: server.ErrBadRequest, message: "invalid JSON payload"}
		}
		res, err := fn(ctx, actor, k1, k2, req)
		if err != nil {
			return nil, mapBotAdminError(err)
		}
		return res, nil
	}
}

func adminNoArg[Res any](fn func(context.Context) (Res, error)) func(context.Context) (any, error) {
	return func(ctx context.Context) (any, error) {
		res, err := fn(ctx)
		if err != nil {
			return nil, mapBotAdminError(err)
		}
		return res, nil
	}
}

func adminArg1[A, Res any](fn func(context.Context, A) (Res, error)) func(context.Context, A) (any, error) {
	return func(ctx context.Context, a A) (any, error) {
		res, err := fn(ctx, a)
		if err != nil {
			return nil, mapBotAdminError(err)
		}
		return res, nil
	}
}

func adminArg2[A, B, Res any](fn func(context.Context, A, B) (Res, error)) func(context.Context, A, B) (any, error) {
	return func(ctx context.Context, a A, b B) (any, error) {
		res, err := fn(ctx, a, b)
		if err != nil {
			return nil, mapBotAdminError(err)
		}
		return res, nil
	}
}

func adminJSONBody[Req, Res any](fn func(context.Context, Req) (Res, error)) func(context.Context, []byte) (any, error) {
	return func(ctx context.Context, raw []byte) (any, error) {
		var req Req
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, cleanServerError{sentinel: server.ErrBadRequest, message: "invalid JSON payload"}
		}
		res, err := fn(ctx, req)
		if err != nil {
			return nil, mapBotAdminError(err)
		}
		return res, nil
	}
}

func adminKeyJSONBody[K, Req, Res any](fn func(context.Context, K, Req) (Res, error)) func(context.Context, K, []byte) (any, error) {
	return func(ctx context.Context, key K, raw []byte) (any, error) {
		var req Req
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, cleanServerError{sentinel: server.ErrBadRequest, message: "invalid JSON payload"}
		}
		res, err := fn(ctx, key, req)
		if err != nil {
			return nil, mapBotAdminError(err)
		}
		return res, nil
	}
}

func mapBotAdminError(err error) error {
	switch {
	case errors.Is(err, bot.ErrStudioForbidden):
		return cleanServerError{sentinel: server.ErrForbidden, message: "access denied"}
	case errors.Is(err, bot.ErrFeedbackNotFound),
		errors.Is(err, bot.ErrChangelogNotFound),
		errors.Is(err, bot.ErrFeatureFlagNotFound),
		errors.Is(err, bot.ErrStudioNotFound):
		return cleanServerError{sentinel: server.ErrNotFound, message: err.Error()}
	case errors.Is(err, bot.ErrChangelogConflict),
		errors.Is(err, bot.ErrStudioConflict):
		return cleanServerError{sentinel: server.ErrConflict, message: err.Error()}
	case errors.Is(err, bot.ErrPresenceRateLimited):
		return cleanServerError{sentinel: server.ErrTooManyRequests, message: err.Error()}
	case errors.Is(err, bot.ErrInvalidFeedbackStatus),
		errors.Is(err, bot.ErrChangelogBadRequest),
		errors.Is(err, bot.ErrOfficialServerBadRequest),
		errors.Is(err, bot.ErrOfficialServerUnavailable),
		errors.Is(err, bot.ErrPresenceBadRequest),
		errors.Is(err, bot.ErrFeatureFlagBadRequest),
		errors.Is(err, bot.ErrStudioBadRequest):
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
