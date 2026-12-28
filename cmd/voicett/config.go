package main

import (
	"cmp"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/bot"
	"github.com/liria24/voicett/internal/speech"
)

type AppConfig struct {
	HTTPAddr                 string
	DataDir                  string
	PublicBaseURL            string
	WebSyncSigningPrivateKey string
	TelemetryBearerToken     string
	OIDCIssuer               string
	OIDCAudience             string
	OIDCJWKSURL              string
	OIDCAllowedSubjects      []string
	OIDCAllowStaticBearer    bool
	DiscordToken             string
	OwnerGuildID             snowflake.ID
	OwnerUserIDs             []snowflake.ID
	VoicevoxMode             string
	VoicevoxURL              string
	VoicevoxAPIKey           string
	VoicevoxBin              string
	VoicevoxUnixSocket       string
	VoicevoxModelsDir        string
	VoicevoxVVMTier          string
	VoicevoxVVMTierSet       bool
	VoicevoxLazyCacheDir     string
	VoicevoxVVMBaseURL       string
	VoicevoxMaxRSSMB         int
	VoicevoxThreads          int
	VoicevoxThreadsSet       bool
	VoicevoxMaxConcurrency   int
	VoicevoxMaxWorkers       int
	VoicevoxIdleTTL          time.Duration
	VoicevoxStopGrace        time.Duration
	OpenJTalkBin             string
	OpenJTalkWorkerBin       string
	OpenJTalkUnixSocket      string
	OpenJTalkDicDir          string
	OpenJTalkVoiceDir        string
	OpenJTalkConcurrency     int
	OpenJTalkIdleTTL         time.Duration
	OpenJTalkStopGrace       time.Duration
	ChibiModelsDir           string
	ChibiWorkerBin           string
	ChibiUnixSocket          string
	ChibiIdleTTL             time.Duration
	ChibiStopGrace           time.Duration
	ChibiMaxConcurrency      int
	SingleEngineMode         bool
	PrewarmOnJoin            bool
	PrewarmOnTyping          bool
	DevIdleShutdown          time.Duration
	DevMaxUptime             time.Duration
	ShutdownTimeout          time.Duration
	LogLevel                 slog.Level
}

func LoadConfig() (AppConfig, error) {
	port := envOr("PORT", "8080")
	if !strings.Contains(port, ":") {
		port = ":" + port
	}

	var (
		ownerGuildID snowflake.ID
		err          error
	)
	if raw := strings.TrimSpace(os.Getenv("OWNER_GUILD_ID")); raw != "" {
		ownerGuildID, err = snowflake.Parse(raw)
		if err != nil {
			return AppConfig{}, fmt.Errorf("OWNER_GUILD_ID: %w", err)
		}
	}
	ownerUsers, err := parseSnowflakeList(os.Getenv("OWNER_USER_IDS"))
	if err != nil {
		return AppConfig{}, fmt.Errorf("OWNER_USER_IDS: %w", err)
	}

	ojtConcurrency, err := parseIntRangeEnv("OPEN_JTALK_MAX_CONCURRENCY", 2, 1, 4)
	if err != nil {
		return AppConfig{}, err
	}

	vvURL := strings.TrimSpace(os.Getenv("VOICEVOX_URL"))
	vvMode := strings.ToLower(strings.TrimSpace(os.Getenv("VOICEVOX_MODE")))
	switch vvMode {
	case "":
		if vvURL == "" {
			vvMode = speech.VoicevoxModeEmbedded
		} else {
			vvMode = speech.VoicevoxModeRemote
		}
	case speech.VoicevoxModeEmbedded, speech.VoicevoxModeRemote:
	default:
		return AppConfig{}, fmt.Errorf("invalid VOICEVOX_MODE %q (expected embedded or remote)", vvMode)
	}

	vvTier := speech.DefaultVoicevoxVVMTier
	vvTierSet := false
	if raw, ok := os.LookupEnv("VOICEVOX_VVM_TIER"); ok {
		vvTierSet = true
		normalized := strings.ToLower(strings.TrimSpace(raw))
		switch normalized {
		case "", "none":
			vvTier = ""
		case "commercial", "full":
			vvTier = normalized
		default:
			return AppConfig{}, fmt.Errorf("invalid VOICEVOX_VVM_TIER %q (expected empty, commercial, or full)", raw)
		}
	}

	vvMaxRSSMB, err := parsePositiveIntEnv("VOICEVOX_MAX_RSS_MB", speech.DefaultVoicevoxMaxRSSMB)
	if err != nil {
		return AppConfig{}, err
	}

	vvThreadsRaw, vvThreadsPresent := os.LookupEnv("VOICEVOX_THREADS")
	vvThreadsSet := vvThreadsPresent && strings.TrimSpace(vvThreadsRaw) != ""
	vvThreads, err := parseIntRangeEnv("VOICEVOX_THREADS", speech.DefaultVoicevoxThreads, 1, speech.MaxVoicevoxThreads)
	if err != nil {
		return AppConfig{}, err
	}

	vvMaxConc, err := parseIntRangeEnv("VOICEVOX_MAX_CONCURRENCY", speech.DefaultVoicevoxMaxConcurrency, 1, 4)
	if err != nil {
		return AppConfig{}, err
	}

	vvMaxWorkers, err := parseIntRangeEnv("VOICEVOX_MAX_WORKERS", speech.DefaultVoicevoxMaxWorkers, 1, speech.MaxVoicevoxWorkers)
	if err != nil {
		return AppConfig{}, err
	}

	vvIdleTTL, err := parseDurationEnv("VOICEVOX_IDLE_TTL", speech.DefaultVoicevoxIdleTTL)
	if err != nil {
		return AppConfig{}, err
	}
	vvStopGrace, err := parseDurationEnv("VOICEVOX_STOP_GRACE", speech.DefaultVoicevoxStopGrace)
	if err != nil {
		return AppConfig{}, err
	}

	ojtIdleTTL, err := parseDurationEnv("OPEN_JTALK_IDLE_TTL", speech.DefaultOpenJTalkIdleTTL)
	if err != nil {
		return AppConfig{}, err
	}
	ojtStopGrace, err := parseDurationEnv("OPEN_JTALK_STOP_GRACE", speech.DefaultOpenJTalkStopGrace)
	if err != nil {
		return AppConfig{}, err
	}

	chibiIdleTTL, err := parseDurationEnv("CHIBI_IDLE_TTL", speech.DefaultChibiIdleTTL)
	if err != nil {
		return AppConfig{}, err
	}
	chibiStopGrace, err := parseDurationEnv("CHIBI_STOP_GRACE", speech.DefaultChibiStopGrace)
	if err != nil {
		return AppConfig{}, err
	}
	chibiConcurrency, err := parseIntRangeEnv("CHIBI_MAX_CONCURRENCY", speech.DefaultChibiMaxConc, 1, 4)
	if err != nil {
		return AppConfig{}, err
	}

	oidcIssuer := strings.TrimSpace(os.Getenv("OIDC_ISSUER"))
	oidcAudience := strings.TrimSpace(os.Getenv("OIDC_AUDIENCE"))
	oidcJWKSURL := strings.TrimSpace(os.Getenv("OIDC_JWKS_URL"))
	oidcAllowedSubjects := parseCSV(os.Getenv("OIDC_ALLOWED_SUBJECTS"))
	oidcAllowStaticBearer := parseBoolEnvDefault(os.Getenv("OIDC_ALLOW_STATIC_BEARER"), false)
	if oidcIssuer != "" {
		if err := validateHTTPURL(oidcIssuer, "OIDC_ISSUER"); err != nil {
			return AppConfig{}, err
		}
		if oidcJWKSURL != "" {
			if err := validateHTTPURL(oidcJWKSURL, "OIDC_JWKS_URL"); err != nil {
				return AppConfig{}, err
			}
		}
		if oidcAudience == "" {
			return AppConfig{}, fmt.Errorf("OIDC_AUDIENCE is required when OIDC_ISSUER is set")
		}
		if len(oidcAllowedSubjects) == 0 {
			return AppConfig{}, fmt.Errorf("OIDC_ALLOWED_SUBJECTS is required when OIDC_ISSUER is set")
		}
	}

	shutdownTimeout := 25 * time.Second
	if secs, err := parsePositiveIntEnv("RAILWAY_DEPLOYMENT_DRAINING_SECONDS", 0); err != nil {
		return AppConfig{}, err
	} else if secs > 0 {
		total := time.Duration(secs) * time.Second
		if total > 5*time.Second {
			shutdownTimeout = total - 5*time.Second
		} else {
			shutdownTimeout = total
		}
	}

	publicBaseURL := envOr("PUBLIC_BASE_URL", "https://voicett.liria.me")
	if err := validatePublicBaseURL(publicBaseURL, "PUBLIC_BASE_URL"); err != nil {
		return AppConfig{}, err
	}

	dataDir := envOr("DATA_DIR", "./data")
	vvLazyCacheDir := strings.TrimSpace(os.Getenv("VOICEVOX_LAZY_CACHE_DIR"))
	if vvLazyCacheDir == "" && dataDir != "" {
		vvLazyCacheDir = filepath.Join(dataDir, "voicevox", "models")
	}

	devIdleShutdown, err := parseOptionalDurationEnv("DEV_IDLE_SHUTDOWN")
	if err != nil {
		return AppConfig{}, err
	}
	devMaxUptime, err := parseOptionalDurationEnv("DEV_MAX_UPTIME")
	if err != nil {
		return AppConfig{}, err
	}

	return AppConfig{
		HTTPAddr:                 port,
		DataDir:                  dataDir,
		PublicBaseURL:            strings.TrimRight(publicBaseURL, "/"),
		WebSyncSigningPrivateKey: strings.TrimSpace(os.Getenv("WEB_SYNC_SIGNING_PRIVATE_KEY")),
		TelemetryBearerToken:     strings.TrimSpace(os.Getenv("TELEMETRY_BEARER_TOKEN")),
		OIDCIssuer:               oidcIssuer,
		OIDCAudience:             oidcAudience,
		OIDCJWKSURL:              oidcJWKSURL,
		OIDCAllowedSubjects:      oidcAllowedSubjects,
		OIDCAllowStaticBearer:    oidcAllowStaticBearer,
		DiscordToken:             strings.TrimSpace(os.Getenv("DISCORD_TOKEN")),
		OwnerGuildID:             ownerGuildID,
		OwnerUserIDs:             ownerUsers,
		VoicevoxMode:             vvMode,
		VoicevoxURL:              vvURL,
		VoicevoxAPIKey:           strings.TrimSpace(os.Getenv("VOICEVOX_API_KEY")),
		VoicevoxBin:              envOr("VOICEVOX_BIN", speech.DefaultVoicevoxBin),
		VoicevoxUnixSocket:       strings.TrimSpace(os.Getenv("VOICEVOX_UNIX_SOCKET")),
		VoicevoxModelsDir:        envOr("VOICEVOX_MODELS_DIR", speech.DefaultVoicevoxModelsDir),
		VoicevoxVVMTier:          vvTier,
		VoicevoxVVMTierSet:       vvTierSet,
		VoicevoxLazyCacheDir:     vvLazyCacheDir,
		VoicevoxVVMBaseURL:       strings.TrimSpace(os.Getenv("VOICEVOX_VVM_BASE_URL")),
		VoicevoxMaxRSSMB:         vvMaxRSSMB,
		VoicevoxThreads:          vvThreads,
		VoicevoxThreadsSet:       vvThreadsSet,
		VoicevoxMaxConcurrency:   vvMaxConc,
		VoicevoxMaxWorkers:       vvMaxWorkers,
		VoicevoxIdleTTL:          vvIdleTTL,
		VoicevoxStopGrace:        vvStopGrace,
		OpenJTalkBin:             envOr("OPEN_JTALK_BIN", "open_jtalk"),
		OpenJTalkWorkerBin:       envOr("OPEN_JTALK_WORKER_BIN", speech.DefaultOpenJTalkWorkerBin),
		OpenJTalkUnixSocket:      strings.TrimSpace(os.Getenv("OPEN_JTALK_UNIX_SOCKET")),
		OpenJTalkDicDir:          envOr("OPEN_JTALK_DIC_DIR", "/var/lib/mecab/dic/open-jtalk/naist-jdic"),
		OpenJTalkVoiceDir:        envOr("OPEN_JTALK_VOICE_DIR", "/usr/share/hts-voice"),
		OpenJTalkConcurrency:     ojtConcurrency,
		OpenJTalkIdleTTL:         ojtIdleTTL,
		OpenJTalkStopGrace:       ojtStopGrace,
		ChibiModelsDir:           envOr("CHIBI_MODELS_DIR", speech.DefaultChibiModelsDir),
		ChibiWorkerBin:           envOr("CHIBI_WORKER_BIN", speech.DefaultChibiWorkerBin),
		ChibiUnixSocket:          strings.TrimSpace(os.Getenv("CHIBI_UNIX_SOCKET")),
		ChibiIdleTTL:             chibiIdleTTL,
		ChibiStopGrace:           chibiStopGrace,
		ChibiMaxConcurrency:      chibiConcurrency,
		SingleEngineMode:         parseBoolEnvDefault(os.Getenv("SINGLE_ENGINE_MODE"), true),
		PrewarmOnJoin:            parseBoolEnvDefault(os.Getenv("PREWARM_ON_JOIN"), true),
		PrewarmOnTyping:          parseBoolEnvDefault(os.Getenv("PREWARM_ON_TYPING"), true),
		DevIdleShutdown:          devIdleShutdown,
		DevMaxUptime:             devMaxUptime,
		ShutdownTimeout:          shutdownTimeout,
		LogLevel:                 parseLogLevel(os.Getenv("LOG_LEVEL")),
	}, nil
}

// BotConfig builds the structured bot.Config from AppConfig.
func (c AppConfig) BotConfig() bot.Config {
	return bot.Config{
		Token:                    c.DiscordToken,
		DataDir:                  c.DataDir,
		PublicBaseURL:            c.PublicBaseURL,
		WebSyncSigningPrivateKey: c.WebSyncSigningPrivateKey,
		OwnerGuildID:             c.OwnerGuildID,
		DisableJoinPrewarm:       !c.PrewarmOnJoin,
		DisableTypingPrewarm:     !c.PrewarmOnTyping,
		Voicevox: bot.VoicevoxConfig{
			Mode:           c.VoicevoxMode,
			URL:            c.VoicevoxURL,
			APIKey:         c.VoicevoxAPIKey,
			Bin:            c.VoicevoxBin,
			UnixSocket:     c.VoicevoxUnixSocket,
			ModelsDir:      c.VoicevoxModelsDir,
			VVMTier:        c.VoicevoxVVMTier,
			VVMTierSet:     c.VoicevoxVVMTierSet,
			LazyCacheDir:   c.VoicevoxLazyCacheDir,
			VVMBaseURL:     c.VoicevoxVVMBaseURL,
			MaxRSSMB:       c.VoicevoxMaxRSSMB,
			Threads:        c.VoicevoxThreads,
			ThreadsSet:     c.VoicevoxThreadsSet,
			MaxConcurrency: c.VoicevoxMaxConcurrency,
			MaxWorkers:     c.VoicevoxMaxWorkers,
			IdleTTL:        c.VoicevoxIdleTTL,
			StopGrace:      c.VoicevoxStopGrace,
		},
		OpenJTalk: bot.OpenJTalkConfig{
			Bin:            c.OpenJTalkBin,
			WorkerBin:      c.OpenJTalkWorkerBin,
			UnixSocket:     c.OpenJTalkUnixSocket,
			DicDir:         c.OpenJTalkDicDir,
			VoiceDir:       c.OpenJTalkVoiceDir,
			MaxConcurrency: c.OpenJTalkConcurrency,
			IdleTTL:        c.OpenJTalkIdleTTL,
			StopGrace:      c.OpenJTalkStopGrace,
		},
		Chibi: bot.ChibiConfig{
			ModelsDir:      c.ChibiModelsDir,
			WorkerBin:      c.ChibiWorkerBin,
			UnixSocket:     c.ChibiUnixSocket,
			IdleTTL:        c.ChibiIdleTTL,
			StopGrace:      c.ChibiStopGrace,
			MaxConcurrency: c.ChibiMaxConcurrency,
		},
		Residency: bot.ResidencyConfig{
			SingleEngineMode: c.SingleEngineMode,
		},
		LogLevel: c.LogLevel,
	}
}

func envOr(key, def string) string {
	return cmp.Or(strings.TrimSpace(os.Getenv(key)), def)
}

func parseCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func parseSnowflakeList(raw string) ([]snowflake.ID, error) {
	parts := parseCSV(raw)
	out := make([]snowflake.ID, 0, len(parts))
	for _, p := range parts {
		id, err := snowflake.Parse(p)
		if err != nil {
			return nil, fmt.Errorf("invalid snowflake %q: %w", p, err)
		}
		out = append(out, id)
	}
	return out, nil
}

func parseBoolEnvDefault(raw string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return def
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return def
	}
}

func parseIntRangeEnv(key string, def, minV, maxV int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < minV || v > maxV {
		return 0, fmt.Errorf("invalid %s %q (expected %d..%d)", key, raw, minV, maxV)
	}
	return v, nil
}

func parsePositiveIntEnv(key string, def int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		return 0, fmt.Errorf("invalid %s %q (expected positive integer)", key, raw)
	}
	return v, nil
}

func parseDurationEnv(key string, def time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def, nil
	}
	var d time.Duration
	if secs, err := strconv.Atoi(raw); err == nil {
		d = time.Duration(secs) * time.Second
	} else {
		var parseErr error
		d, parseErr = time.ParseDuration(raw)
		if parseErr != nil {
			return 0, fmt.Errorf("invalid %s %q: %w", key, raw, parseErr)
		}
	}
	if d <= 0 {
		return 0, fmt.Errorf("invalid %s %q: must be positive", key, raw)
	}
	return d, nil
}

func parseOptionalDurationEnv(key string) (time.Duration, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return 0, nil
	}
	switch strings.ToLower(raw) {
	case "0", "0s", "off", "false", "disabled":
		return 0, nil
	}
	var d time.Duration
	if secs, err := strconv.Atoi(raw); err == nil {
		d = time.Duration(secs) * time.Second
	} else {
		var parseErr error
		d, parseErr = time.ParseDuration(raw)
		if parseErr != nil {
			return 0, fmt.Errorf("invalid %s %q: %w", key, raw, parseErr)
		}
	}
	if d < 0 {
		return 0, fmt.Errorf("invalid %s %q: must be non-negative", key, raw)
	}
	return d, nil
}

func parseLogLevel(raw string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func validateHTTPURL(raw, field string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("invalid %s %q", field, raw)
	}
	return nil
}

func validatePublicBaseURL(raw, field string) error {
	if strings.IndexFunc(raw, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0 {
		return fmt.Errorf("invalid %s %q", field, raw)
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("invalid %s %q", field, raw)
	}
	return nil
}
