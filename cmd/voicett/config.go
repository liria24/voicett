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
	"github.com/liria24/voicett/internal/oidc"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

type AppConfig struct {
	HTTPAddr                    string
	DataDir                     string
	PublicBaseURL               string
	PrivacyHMACKey              string
	WebSyncSigningPrivateKey    string
	TelemetryBearerToken        string
	OIDCIssuer                  string
	OIDCAudience                string
	OIDCJWKSURL                 string
	OIDCAllowedSubjects         []string
	OIDCAllowStaticBearer       bool
	LiveOIDCAudience            string
	LiveOIDCAllowedSubjects     []string
	LiveDelegationPublicKeys    string
	LiveDelegationKeyID         string
	TwitchClientID              string
	YouTubeDailyQuotaBudget     int
	YouTubeSharedQuotaDisabled  bool
	DiscordToken                string
	OwnerGuildID                snowflake.ID
	OwnerUserIDs                []snowflake.ID
	VoicevoxMode                string
	VoicevoxURL                 string
	VoicevoxAPIKey              string
	VoicevoxBin                 string
	VoicevoxUnixSocket          string
	VoicevoxModelsDir           string
	VoicevoxVVMTier             string
	VoicevoxVVMTierSet          bool
	VoicevoxLazyCacheDir        string
	VoicevoxLazyCacheMaxMB      int
	VoicevoxVVMBaseURL          string
	VoicevoxMaxRSSMB            int
	VoicevoxThreads             int
	VoicevoxThreadsSet          bool
	VoicevoxMaxConcurrency      int
	VoicevoxMaxWorkers          int
	VoicevoxConcurrentSessions  bool
	VoicevoxConcurrentPerWorker int
	VoicevoxORTOptLevel         int
	VoicevoxIdleTTL             time.Duration
	VoicevoxStopGrace           time.Duration
	OpenJTalkBin                string
	OpenJTalkWorkerBin          string
	OpenJTalkUnixSocket         string
	OpenJTalkDicDir             string
	OpenJTalkVoiceDir           string
	OpenJTalkConcurrency        int
	OpenJTalkIdleTTL            time.Duration
	OpenJTalkStopGrace          time.Duration
	ChibiModelsDir              string
	ChibiWorkerBin              string
	ChibiUnixSocket             string
	ChibiIdleTTL                time.Duration
	ChibiStopGrace              time.Duration
	ChibiMaxConcurrency         int
	SingleEngineMode            bool
	PrewarmOnJoin               bool
	PrewarmOnTyping             bool
	DevIdleShutdown             time.Duration
	DevMaxUptime                time.Duration
	ShutdownTimeout             time.Duration
	LogLevel                    slog.Level
}

type envParser struct {
	err error
}

func (p *envParser) check(err error) {
	if p.err == nil && err != nil {
		p.err = err
	}
}

func (p *envParser) intRange(key string, def, minV, maxV int) int {
	if p.err != nil {
		return 0
	}
	v, err := parseIntRangeEnv(key, def, minV, maxV)
	p.check(err)
	return v
}

func (p *envParser) positiveInt(key string, def int) int {
	if p.err != nil {
		return 0
	}
	v, err := parsePositiveIntEnv(key, def)
	p.check(err)
	return v
}

func (p *envParser) duration(key string, def time.Duration) time.Duration {
	if p.err != nil {
		return 0
	}
	v, err := parseDurationEnv(key, def)
	p.check(err)
	return v
}

func (p *envParser) optionalDuration(key string) time.Duration {
	if p.err != nil {
		return 0
	}
	v, err := parseOptionalDurationEnv(key)
	p.check(err)
	return v
}

func LoadConfig() (AppConfig, error) {
	port := envOr("PORT", "8080")
	if !strings.Contains(port, ":") {
		port = ":" + port
	}

	var p envParser
	var ownerGuildID snowflake.ID
	if raw := strings.TrimSpace(os.Getenv("OWNER_GUILD_ID")); raw != "" {
		id, err := snowflake.Parse(raw)
		if err != nil {
			p.check(fmt.Errorf("OWNER_GUILD_ID: %w", err))
		} else {
			ownerGuildID = id
		}
	}
	ownerUsers, err := parseSnowflakeList(os.Getenv("OWNER_USER_IDS"))
	if err != nil {
		p.check(fmt.Errorf("OWNER_USER_IDS: %w", err))
	}

	ojtConcurrency := p.intRange("OPEN_JTALK_MAX_CONCURRENCY", 2, 1, 4)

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
		p.check(fmt.Errorf("invalid VOICEVOX_MODE %q (expected embedded or remote)", vvMode))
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
			p.check(fmt.Errorf("invalid VOICEVOX_VVM_TIER %q (expected empty, commercial, or full)", raw))
		}
	}

	vvConcurrentSessions := parseBoolEnvDefault(os.Getenv("VOICEVOX_CONCURRENT_SESSIONS"), true)
	defVVThreads := speech.DefaultVoicevoxThreads
	defVVMaxWorkers := speech.DefaultVoicevoxMaxWorkers
	defVVMaxConc := speech.DefaultVoicevoxMaxConcurrency
	defVVConcPerWorker := speech.DefaultVoicevoxConcurrentPerWorker
	if !vvConcurrentSessions {
		// One-variable rollback to legacy multi-worker c=1 behavior.
		defVVThreads = speech.DefaultVoicevoxLegacyThreads
		defVVMaxWorkers = 2
		defVVMaxConc = 2
		defVVConcPerWorker = 1
	}

	vvLazyCacheMaxMB := p.positiveInt("VOICEVOX_LAZY_CACHE_MAX_MB", speech.DefaultVoicevoxLazyCacheMaxMB)
	vvMaxRSSMB := p.positiveInt("VOICEVOX_MAX_RSS_MB", speech.DefaultVoicevoxMaxRSSMB)
	vvThreadsRaw, vvThreadsPresent := os.LookupEnv("VOICEVOX_THREADS")
	vvThreadsSet := vvThreadsPresent && strings.TrimSpace(vvThreadsRaw) != ""
	vvThreads := p.intRange("VOICEVOX_THREADS", defVVThreads, 1, speech.MaxVoicevoxThreads)
	vvMaxConc := p.intRange("VOICEVOX_MAX_CONCURRENCY", defVVMaxConc, 1, speech.MaxVoicevoxConcurrency)
	vvMaxWorkers := p.intRange("VOICEVOX_MAX_WORKERS", defVVMaxWorkers, 1, speech.MaxVoicevoxWorkers)
	vvConcPerWorker := p.intRange("VOICEVOX_CONCURRENT_PER_WORKER", defVVConcPerWorker, 1, speech.MaxVoicevoxConcurrentPerWorker)
	if !vvConcurrentSessions && vvConcPerWorker > 1 {
		p.check(fmt.Errorf("VOICEVOX_CONCURRENT_PER_WORKER=%d requires VOICEVOX_CONCURRENT_SESSIONS=true", vvConcPerWorker))
	}
	vvORTOptLevel := p.intRange("VOICEVOX_ORT_OPT_LEVEL", speech.DefaultVoicevoxORTOptLevel, 1, 3)
	vvIdleTTL := p.duration("VOICEVOX_IDLE_TTL", speech.DefaultVoicevoxIdleTTL)
	vvStopGrace := p.duration("VOICEVOX_STOP_GRACE", speech.DefaultVoicevoxStopGrace)

	ojtIdleTTL := p.duration("OPEN_JTALK_IDLE_TTL", speech.DefaultOpenJTalkIdleTTL)
	ojtStopGrace := p.duration("OPEN_JTALK_STOP_GRACE", speech.DefaultOpenJTalkStopGrace)

	chibiIdleTTL := p.duration("CHIBI_IDLE_TTL", speech.DefaultChibiIdleTTL)
	chibiStopGrace := p.duration("CHIBI_STOP_GRACE", speech.DefaultChibiStopGrace)
	chibiConcurrency := p.intRange("CHIBI_MAX_CONCURRENCY", speech.DefaultChibiMaxConc, 1, 4)

	oidcIssuer := strings.TrimSpace(os.Getenv("OIDC_ISSUER"))
	oidcAudience := strings.TrimSpace(os.Getenv("OIDC_AUDIENCE"))
	oidcJWKSURL := strings.TrimSpace(os.Getenv("OIDC_JWKS_URL"))
	oidcAllowedSubjects := parseCSV(os.Getenv("OIDC_ALLOWED_SUBJECTS"))
	oidcAllowStaticBearer := parseBoolEnvDefault(os.Getenv("OIDC_ALLOW_STATIC_BEARER"), false)
	if oidcIssuer != "" {
		p.check(validateHTTPURL(oidcIssuer, "OIDC_ISSUER"))
		if oidcJWKSURL != "" {
			p.check(validateHTTPURL(oidcJWKSURL, "OIDC_JWKS_URL"))
		}
		if oidcAudience == "" {
			p.check(fmt.Errorf("OIDC_AUDIENCE is required when OIDC_ISSUER is set"))
		}
		if len(oidcAllowedSubjects) == 0 {
			p.check(fmt.Errorf("OIDC_ALLOWED_SUBJECTS is required when OIDC_ISSUER is set"))
		}
	}

	liveOIDCAudience := cmp.Or(strings.TrimSpace(os.Getenv("LIVE_OIDC_AUDIENCE")), oidc.DefaultLiveOIDCAudience)
	liveOIDCAllowedSubjects := parseCSV(os.Getenv("LIVE_OIDC_ALLOWED_SUBJECTS"))
	if len(liveOIDCAllowedSubjects) == 0 {
		liveOIDCAllowedSubjects = oidcAllowedSubjects
	}
	liveDelegationPublicKeys := strings.TrimSpace(os.Getenv("LIVE_DELEGATION_PUBLIC_KEYS"))
	liveDelegationKeyID := strings.TrimSpace(os.Getenv("LIVE_DELEGATION_KEY_ID"))
	if liveDelegationPublicKeys != "" {
		normLiveAud := oidc.NormalizeAudience(liveOIDCAudience)
		if normLiveAud == "" ||
			normLiveAud == oidc.NormalizeAudience(oidc.DefaultAdminOIDCAudience) ||
			(oidcAudience != "" && normLiveAud == oidc.NormalizeAudience(oidcAudience)) {
			p.check(fmt.Errorf("LIVE_OIDC_AUDIENCE %q must be distinct from admin OIDC audience", liveOIDCAudience))
		}
		if parsedKeys, kErr := oidc.ParseDelegationPublicKeys(liveDelegationPublicKeys, liveDelegationKeyID); kErr != nil {
			p.check(fmt.Errorf("LIVE_DELEGATION_PUBLIC_KEYS: %w", kErr))
		} else if _, vErr := oidc.NewDelegationVerifier(oidc.DelegationConfig{
			Audience:   liveOIDCAudience,
			PublicKeys: parsedKeys,
		}); vErr != nil {
			p.check(fmt.Errorf("LIVE_DELEGATION_PUBLIC_KEYS: %w", vErr))
		}
	}
	twitchClientID := strings.TrimSpace(os.Getenv("TWITCH_CLIENT_ID"))
	youtubeDailyQuotaBudget := p.intRange("YOUTUBE_DAILY_QUOTA_BUDGET", store.DefaultYouTubeDailyQuotaBudget, 0, 10_000_000)

	shutdownTimeout := 25 * time.Second
	if secs := p.positiveInt("RAILWAY_DEPLOYMENT_DRAINING_SECONDS", 0); secs > 0 {
		total := time.Duration(secs) * time.Second
		if total > 5*time.Second {
			shutdownTimeout = total - 5*time.Second
		} else {
			shutdownTimeout = total
		}
	}

	publicBaseURL := envOr("PUBLIC_BASE_URL", "https://voicett.liria.me")
	p.check(validatePublicBaseURL(publicBaseURL, "PUBLIC_BASE_URL"))

	dataDir := envOr("DATA_DIR", "./data")
	vvLazyCacheDir := strings.TrimSpace(os.Getenv("VOICEVOX_LAZY_CACHE_DIR"))
	if vvLazyCacheDir == "" && dataDir != "" {
		vvLazyCacheDir = filepath.Join(dataDir, "voicevox", "models")
	}

	devIdleShutdown := p.optionalDuration("DEV_IDLE_SHUTDOWN")
	devMaxUptime := p.optionalDuration("DEV_MAX_UPTIME")

	if p.err != nil {
		return AppConfig{}, p.err
	}

	return AppConfig{
		HTTPAddr:                    port,
		DataDir:                     dataDir,
		PublicBaseURL:               strings.TrimRight(publicBaseURL, "/"),
		PrivacyHMACKey:              strings.TrimSpace(os.Getenv("PRIVACY_HMAC_KEY")),
		WebSyncSigningPrivateKey:    strings.TrimSpace(os.Getenv("WEB_SYNC_SIGNING_PRIVATE_KEY")),
		TelemetryBearerToken:        strings.TrimSpace(os.Getenv("TELEMETRY_BEARER_TOKEN")),
		OIDCIssuer:                  oidcIssuer,
		OIDCAudience:                oidcAudience,
		OIDCJWKSURL:                 oidcJWKSURL,
		OIDCAllowedSubjects:         oidcAllowedSubjects,
		OIDCAllowStaticBearer:       oidcAllowStaticBearer,
		LiveOIDCAudience:            liveOIDCAudience,
		LiveOIDCAllowedSubjects:     liveOIDCAllowedSubjects,
		LiveDelegationPublicKeys:    liveDelegationPublicKeys,
		LiveDelegationKeyID:         liveDelegationKeyID,
		TwitchClientID:              twitchClientID,
		YouTubeDailyQuotaBudget:     youtubeDailyQuotaBudget,
		YouTubeSharedQuotaDisabled:  youtubeDailyQuotaBudget == 0,
		DiscordToken:                strings.TrimSpace(os.Getenv("DISCORD_TOKEN")),
		OwnerGuildID:                ownerGuildID,
		OwnerUserIDs:                ownerUsers,
		VoicevoxMode:                vvMode,
		VoicevoxURL:                 vvURL,
		VoicevoxAPIKey:              strings.TrimSpace(os.Getenv("VOICEVOX_API_KEY")),
		VoicevoxBin:                 envOr("VOICEVOX_BIN", speech.DefaultVoicevoxBin),
		VoicevoxUnixSocket:          strings.TrimSpace(os.Getenv("VOICEVOX_UNIX_SOCKET")),
		VoicevoxModelsDir:           envOr("VOICEVOX_MODELS_DIR", speech.DefaultVoicevoxModelsDir),
		VoicevoxVVMTier:             vvTier,
		VoicevoxVVMTierSet:          vvTierSet,
		VoicevoxLazyCacheDir:        vvLazyCacheDir,
		VoicevoxLazyCacheMaxMB:      vvLazyCacheMaxMB,
		VoicevoxVVMBaseURL:          strings.TrimSpace(os.Getenv("VOICEVOX_VVM_BASE_URL")),
		VoicevoxMaxRSSMB:            vvMaxRSSMB,
		VoicevoxThreads:             vvThreads,
		VoicevoxThreadsSet:          vvThreadsSet,
		VoicevoxMaxConcurrency:      vvMaxConc,
		VoicevoxMaxWorkers:          vvMaxWorkers,
		VoicevoxConcurrentSessions:  vvConcurrentSessions,
		VoicevoxConcurrentPerWorker: vvConcPerWorker,
		VoicevoxORTOptLevel:         vvORTOptLevel,
		VoicevoxIdleTTL:             vvIdleTTL,
		VoicevoxStopGrace:           vvStopGrace,
		OpenJTalkBin:                envOr("OPEN_JTALK_BIN", "open_jtalk"),
		OpenJTalkWorkerBin:          envOr("OPEN_JTALK_WORKER_BIN", speech.DefaultOpenJTalkWorkerBin),
		OpenJTalkUnixSocket:         strings.TrimSpace(os.Getenv("OPEN_JTALK_UNIX_SOCKET")),
		OpenJTalkDicDir:             envOr("OPEN_JTALK_DIC_DIR", "/var/lib/mecab/dic/open-jtalk/naist-jdic"),
		OpenJTalkVoiceDir:           envOr("OPEN_JTALK_VOICE_DIR", "/usr/share/hts-voice"),
		OpenJTalkConcurrency:        ojtConcurrency,
		OpenJTalkIdleTTL:            ojtIdleTTL,
		OpenJTalkStopGrace:          ojtStopGrace,
		ChibiModelsDir:              envOr("CHIBI_MODELS_DIR", speech.DefaultChibiModelsDir),
		ChibiWorkerBin:              envOr("CHIBI_WORKER_BIN", speech.DefaultChibiWorkerBin),
		ChibiUnixSocket:             strings.TrimSpace(os.Getenv("CHIBI_UNIX_SOCKET")),
		ChibiIdleTTL:                chibiIdleTTL,
		ChibiStopGrace:              chibiStopGrace,
		ChibiMaxConcurrency:         chibiConcurrency,
		SingleEngineMode:            parseBoolEnvDefault(os.Getenv("SINGLE_ENGINE_MODE"), true),
		PrewarmOnJoin:               parseBoolEnvDefault(os.Getenv("PREWARM_ON_JOIN"), true),
		PrewarmOnTyping:             parseBoolEnvDefault(os.Getenv("PREWARM_ON_TYPING"), true),
		DevIdleShutdown:             devIdleShutdown,
		DevMaxUptime:                devMaxUptime,
		ShutdownTimeout:             shutdownTimeout,
		LogLevel:                    parseLogLevel(os.Getenv("LOG_LEVEL")),
	}, nil
}

// BotConfig builds the structured bot.Config from AppConfig.
func (c AppConfig) BotConfig() bot.Config {
	vvConcurrentSessions := c.VoicevoxConcurrentSessions
	return bot.Config{
		Token:                      c.DiscordToken,
		DataDir:                    c.DataDir,
		PublicBaseURL:              c.PublicBaseURL,
		PrivacyHMACKey:             c.PrivacyHMACKey,
		WebSyncSigningPrivateKey:   c.WebSyncSigningPrivateKey,
		TwitchClientID:             c.TwitchClientID,
		YouTubeDailyQuotaBudget:    c.YouTubeDailyQuotaBudget,
		YouTubeSharedQuotaDisabled: c.YouTubeSharedQuotaDisabled,
		OwnerGuildID:               c.OwnerGuildID,
		DisableJoinPrewarm:         !c.PrewarmOnJoin,
		DisableTypingPrewarm:       !c.PrewarmOnTyping,
		Voicevox: bot.VoicevoxConfig{
			Mode:                c.VoicevoxMode,
			URL:                 c.VoicevoxURL,
			APIKey:              c.VoicevoxAPIKey,
			Bin:                 c.VoicevoxBin,
			UnixSocket:          c.VoicevoxUnixSocket,
			ModelsDir:           c.VoicevoxModelsDir,
			VVMTier:             c.VoicevoxVVMTier,
			VVMTierSet:          c.VoicevoxVVMTierSet,
			LazyCacheDir:        c.VoicevoxLazyCacheDir,
			LazyCacheMaxMB:      c.VoicevoxLazyCacheMaxMB,
			VVMBaseURL:          c.VoicevoxVVMBaseURL,
			MaxRSSMB:            c.VoicevoxMaxRSSMB,
			Threads:             c.VoicevoxThreads,
			ThreadsSet:          c.VoicevoxThreadsSet,
			MaxConcurrency:      c.VoicevoxMaxConcurrency,
			MaxWorkers:          c.VoicevoxMaxWorkers,
			ConcurrentSessions:  &vvConcurrentSessions,
			ConcurrentPerWorker: c.VoicevoxConcurrentPerWorker,
			ORTOptLevel:         c.VoicevoxORTOptLevel,
			IdleTTL:             c.VoicevoxIdleTTL,
			StopGrace:           c.VoicevoxStopGrace,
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

func parseDurationValue(key, raw string) (time.Duration, error) {
	if secs, err := strconv.Atoi(raw); err == nil {
		return time.Duration(secs) * time.Second, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid %s %q: %w", key, raw, err)
	}
	return d, nil
}

func parseDurationEnv(key string, def time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def, nil
	}
	d, err := parseDurationValue(key, raw)
	if err != nil {
		return 0, err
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
	d, err := parseDurationValue(key, raw)
	if err != nil {
		return 0, err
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

func parseHTTPURL(raw, field string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("invalid %s %q", field, raw)
	}
	return u, nil
}

func validateHTTPURL(raw, field string) error {
	_, err := parseHTTPURL(raw, field)
	return err
}

func validatePublicBaseURL(raw, field string) error {
	if strings.IndexFunc(raw, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0 {
		return fmt.Errorf("invalid %s %q", field, raw)
	}
	u, err := parseHTTPURL(raw, field)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("invalid %s %q", field, raw)
	}
	return nil
}
