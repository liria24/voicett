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
			TelemetryBearerToken: cfg.TelemetryBearerToken,
			OIDCVerifier:         oidcVerifier,
			AllowStaticBearer:    cfg.OIDCAllowStaticBearer,
		},
		func() map[string]bool {
			if sup == nil {
				return map[string]bool{}
			}
			return sup.HealthSnapshot()
		},
		logger,
	)
	httpMod.SetTelemetryProvider(func(ctx context.Context) (any, error) {
		return voiceBot.TelemetrySnapshot(ctx)
	})
	httpMod.SetAdminOwnersProvider(func(ctx context.Context) (any, error) {
		return voiceBot.AdminOwnersSnapshot(ctx)
	})
	httpMod.SetAdminOverviewProvider(func(ctx context.Context) (any, error) {
		return voiceBot.AdminOverviewSnapshot(ctx)
	})
	httpMod.SetAdminTimeSeriesProvider(func(ctx context.Context, rangeParam string) (any, error) {
		return voiceBot.AdminTimeSeriesSnapshot(ctx, rangeParam)
	})
	httpMod.SetAdminGuildsProvider(func(ctx context.Context, rangeParam string, limit int) (any, error) {
		return voiceBot.AdminGuildsSnapshot(ctx, rangeParam, limit)
	})
	httpMod.SetAdminActivityProvider(func(ctx context.Context, days int) (any, error) {
		return voiceBot.AdminDailyActivitySnapshot(ctx, days)
	})
	httpMod.SetAdminFeedbackListProvider(func(ctx context.Context, status string, limit int) (any, error) {
		return voiceBot.AdminListFeedback(ctx, status, limit)
	})
	httpMod.SetAdminFeedbackUpdateProvider(func(ctx context.Context, id int64, status string) (any, error) {
		res, err := voiceBot.AdminUpdateFeedbackStatus(ctx, id, status)
		if err != nil {
			if errors.Is(err, bot.ErrFeedbackNotFound) {
				return nil, fmt.Errorf("%w: %v", server.ErrNotFound, err)
			}
			if errors.Is(err, bot.ErrInvalidFeedbackStatus) {
				return nil, fmt.Errorf("%w: %v", server.ErrBadRequest, err)
			}
			return nil, err
		}
		return res, nil
	})
	mapChangelogErr := func(err error) error {
		switch {
		case errors.Is(err, bot.ErrChangelogNotFound):
			return cleanServerError{sentinel: server.ErrNotFound, message: err.Error()}
		case errors.Is(err, bot.ErrChangelogConflict):
			return cleanServerError{sentinel: server.ErrConflict, message: err.Error()}
		case errors.Is(err, bot.ErrChangelogBadRequest):
			return cleanServerError{sentinel: server.ErrBadRequest, message: err.Error()}
		default:
			return err
		}
	}
	httpMod.SetAdminChangelogListProvider(func(ctx context.Context, status string, limit int) (any, error) {
		return voiceBot.AdminListChangelog(ctx, status, limit)
	})
	httpMod.SetAdminChangelogCreateProvider(func(ctx context.Context, raw []byte) (any, error) {
		var req bot.AdminChangelogUpsertRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: invalid JSON payload", server.ErrBadRequest)
		}
		res, err := voiceBot.AdminCreateChangelog(ctx, req)
		if err != nil {
			return nil, mapChangelogErr(err)
		}
		return res, nil
	})
	httpMod.SetAdminChangelogUpsertBySlugProvider(func(ctx context.Context, slug string, raw []byte) (any, error) {
		var req bot.AdminChangelogSlugUpsertRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, cleanServerError{sentinel: server.ErrBadRequest, message: "invalid JSON payload"}
		}
		res, err := voiceBot.AdminUpsertChangelogBySlug(ctx, slug, req)
		if err != nil {
			return nil, mapChangelogErr(err)
		}
		return res, nil
	})
	httpMod.SetAdminChangelogUpdateProvider(func(ctx context.Context, id int64, raw []byte) (any, error) {
		var req bot.AdminChangelogPatchRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("%w: invalid JSON payload", server.ErrBadRequest)
		}
		res, err := voiceBot.AdminUpdateChangelog(ctx, id, req)
		if err != nil {
			return nil, mapChangelogErr(err)
		}
		return res, nil
	})
	httpMod.SetAdminChangelogSyncDiscordProvider(func(ctx context.Context, id int64) (any, error) {
		res, err := voiceBot.AdminSyncChangelogDiscord(ctx, id)
		if err != nil {
			return nil, mapChangelogErr(err)
		}
		return res, nil
	})
	httpMod.SetAdminChangelogDraftFailureProvider(func(ctx context.Context, raw []byte) (any, error) {
		var req bot.AdminChangelogDraftFailureRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, cleanServerError{sentinel: server.ErrBadRequest, message: "invalid JSON payload"}
		}
		res, err := voiceBot.AdminNotifyChangelogDraftFailure(ctx, req)
		if err != nil {
			return nil, mapChangelogErr(err)
		}
		return res, nil
	})
	httpMod.SetAdminChangelogDeleteProvider(func(ctx context.Context, id int64) (any, error) {
		res, err := voiceBot.AdminDeleteChangelog(ctx, id)
		if err != nil {
			return nil, mapChangelogErr(err)
		}
		return res, nil
	})
	mapOfficialServerErr := func(err error) error {
		switch {
		case errors.Is(err, bot.ErrOfficialServerBadRequest):
			return cleanServerError{sentinel: server.ErrBadRequest, message: err.Error()}
		case errors.Is(err, bot.ErrOfficialServerUnavailable):
			return cleanServerError{sentinel: server.ErrBadRequest, message: err.Error()}
		default:
			return err
		}
	}
	httpMod.SetAdminOfficialServerGetProvider(func(ctx context.Context, userID, inspectGuildID string) (any, error) {
		return voiceBot.AdminGetOfficialServer(ctx, userID, inspectGuildID)
	})
	httpMod.SetAdminOfficialServerUpdateProvider(func(ctx context.Context, userID string, raw []byte) (any, error) {
		var req bot.AdminOfficialServerUpdateRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, cleanServerError{sentinel: server.ErrBadRequest, message: "invalid JSON payload"}
		}
		res, err := voiceBot.AdminUpdateOfficialServer(ctx, userID, req)
		if err != nil {
			return nil, mapOfficialServerErr(err)
		}
		return res, nil
	})
	httpMod.SetAdminOfficialServerResetProvider(func(ctx context.Context, userID string) (any, error) {
		res, err := voiceBot.AdminResetOfficialServer(ctx, userID)
		if err != nil {
			return nil, mapOfficialServerErr(err)
		}
		return res, nil
	})
	httpMod.SetAdminOfficialServerTestReviewProvider(func(ctx context.Context) (any, error) {
		res, err := voiceBot.AdminTestOfficialReviewChannel(ctx)
		if err != nil {
			return nil, mapOfficialServerErr(err)
		}
		return res, nil
	})
	mapPresenceErr := func(err error) error {
		switch {
		case errors.Is(err, bot.ErrPresenceBadRequest):
			return cleanServerError{sentinel: server.ErrBadRequest, message: err.Error()}
		case errors.Is(err, bot.ErrPresenceRateLimited):
			return cleanServerError{sentinel: server.ErrTooManyRequests, message: err.Error()}
		default:
			return err
		}
	}
	httpMod.SetAdminPresenceGetProvider(func(ctx context.Context) (any, error) {
		return voiceBot.AdminGetPresence(ctx)
	})
	httpMod.SetAdminPresenceUpdateProvider(func(ctx context.Context, raw []byte) (any, error) {
		var req bot.AdminPresenceUpdateRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, cleanServerError{sentinel: server.ErrBadRequest, message: "invalid JSON payload"}
		}
		res, err := voiceBot.AdminUpdatePresence(ctx, req)
		if err != nil {
			return nil, mapPresenceErr(err)
		}
		return res, nil
	})
	httpMod.SetAdminPresenceResetProvider(func(ctx context.Context) (any, error) {
		res, err := voiceBot.AdminResetPresence(ctx)
		if err != nil {
			return nil, mapPresenceErr(err)
		}
		return res, nil
	})
	mapFlagErr := func(err error) error {
		switch {
		case errors.Is(err, bot.ErrFeatureFlagBadRequest):
			return cleanServerError{sentinel: server.ErrBadRequest, message: err.Error()}
		case errors.Is(err, bot.ErrFeatureFlagNotFound):
			return cleanServerError{sentinel: server.ErrNotFound, message: err.Error()}
		default:
			return err
		}
	}
	httpMod.SetAdminFlagsListProvider(func(ctx context.Context) (any, error) {
		return voiceBot.AdminListFeatureFlags(ctx)
	})
	httpMod.SetAdminFlagsUpdateProvider(func(ctx context.Context, key string, raw []byte) (any, error) {
		var req bot.AdminFeatureFlagUpdateRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, cleanServerError{sentinel: server.ErrBadRequest, message: "invalid JSON payload"}
		}
		res, err := voiceBot.AdminUpdateFeatureFlag(ctx, key, req)
		if err != nil {
			return nil, mapFlagErr(err)
		}
		return res, nil
	})
	httpMod.SetAdminFlagsResetProvider(func(ctx context.Context, key string) (any, error) {
		res, err := voiceBot.AdminResetFeatureFlag(ctx, key)
		if err != nil {
			return nil, mapFlagErr(err)
		}
		return res, nil
	})
	if secTracker := voiceBot.SecurityTracker(); secTracker != nil {
		secTracker.SetBootID(httpMod.BootID())
		httpMod.SetSecurityTracker(secTracker)
	}
	httpMod.SetAdminSecurityProvider(func(ctx context.Context) (any, error) {
		return voiceBot.AdminSecuritySnapshot(ctx)
	})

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

type cleanServerError struct {
	sentinel error
	message  string
}

func (e cleanServerError) Error() string { return e.message }
func (e cleanServerError) Unwrap() error { return e.sentinel }
