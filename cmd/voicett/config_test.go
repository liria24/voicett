package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/liria24/voicett/internal/speech"
)

func TestLoadConfigVoicevoxModeAndDefaults(t *testing.T) {
	t.Setenv("DISCORD_TOKEN", "")
	t.Setenv("VOICEVOX_URL", "")
	t.Setenv("VOICEVOX_MODE", "")
	t.Setenv("VOICEVOX_BIN", "")
	t.Setenv("VOICEVOX_UNIX_SOCKET", "")
	t.Setenv("VOICEVOX_IDLE_TTL", "")
	t.Setenv("VOICEVOX_STOP_GRACE", "")
	t.Setenv("VOICEVOX_MAX_RSS_MB", "")
	t.Setenv("VOICEVOX_THREADS", "")
	t.Setenv("VOICEVOX_MAX_CONCURRENCY", "")
	t.Setenv("VOICEVOX_MAX_WORKERS", "")
	t.Setenv("CHIBI_IDLE_TTL", "")
	t.Setenv("CHIBI_STOP_GRACE", "")
	t.Setenv("CHIBI_WORKER_BIN", "")
	t.Setenv("SINGLE_ENGINE_MODE", "")
	t.Setenv("PREWARM_ON_JOIN", "")
	t.Setenv("PREWARM_ON_TYPING", "")
	t.Setenv("OPEN_JTALK_WORKER_BIN", "")
	t.Setenv("OPEN_JTALK_IDLE_TTL", "")
	t.Setenv("OPEN_JTALK_STOP_GRACE", "")

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig defaults: %v", err)
	}
	if cfg.VoicevoxURL != "" {
		t.Fatalf("expected empty default VoicevoxURL, got %q", cfg.VoicevoxURL)
	}
	if cfg.VoicevoxMode != speech.VoicevoxModeEmbedded {
		t.Fatalf("expected embedded mode by default, got %q", cfg.VoicevoxMode)
	}
	if cfg.VoicevoxBin != speech.DefaultVoicevoxBin {
		t.Fatalf("unexpected VoicevoxBin: %q", cfg.VoicevoxBin)
	}
	if cfg.VoicevoxVVMTier != speech.DefaultVoicevoxVVMTier || cfg.VoicevoxVVMTierSet {
		t.Fatalf("expected default commercial tier (unset flag), got tier=%q set=%v", cfg.VoicevoxVVMTier, cfg.VoicevoxVVMTierSet)
	}
	if cfg.VoicevoxIdleTTL != speech.DefaultVoicevoxIdleTTL {
		t.Fatalf("expected %s idle TTL, got %s", speech.DefaultVoicevoxIdleTTL, cfg.VoicevoxIdleTTL)
	}
	if cfg.VoicevoxStopGrace != speech.DefaultVoicevoxStopGrace {
		t.Fatalf("expected %s stop grace, got %s", speech.DefaultVoicevoxStopGrace, cfg.VoicevoxStopGrace)
	}
	if cfg.VoicevoxMaxRSSMB != speech.DefaultVoicevoxMaxRSSMB {
		t.Fatalf("expected %d MB max RSS, got %d", speech.DefaultVoicevoxMaxRSSMB, cfg.VoicevoxMaxRSSMB)
	}
	if cfg.VoicevoxThreads != speech.DefaultVoicevoxThreads {
		t.Fatalf("expected %d voicevox threads, got %d", speech.DefaultVoicevoxThreads, cfg.VoicevoxThreads)
	}
	if cfg.VoicevoxMaxConcurrency != speech.DefaultVoicevoxMaxConcurrency {
		t.Fatalf("expected %d voicevox max concurrency, got %d", speech.DefaultVoicevoxMaxConcurrency, cfg.VoicevoxMaxConcurrency)
	}
	if cfg.VoicevoxMaxWorkers != speech.DefaultVoicevoxMaxWorkers {
		t.Fatalf("expected %d voicevox max workers, got %d", speech.DefaultVoicevoxMaxWorkers, cfg.VoicevoxMaxWorkers)
	}
	wantLazyDir := filepath.Join(cfg.DataDir, "voicevox", "models")
	if cfg.VoicevoxLazyCacheDir != wantLazyDir {
		t.Fatalf("expected default VoicevoxLazyCacheDir=%q, got %q", wantLazyDir, cfg.VoicevoxLazyCacheDir)
	}
	if cfg.ChibiIdleTTL != speech.DefaultChibiIdleTTL || cfg.ChibiStopGrace != speech.DefaultChibiStopGrace {
		t.Fatalf("expected chibi idle=%s grace=%s, got idle=%s grace=%s",
			speech.DefaultChibiIdleTTL, speech.DefaultChibiStopGrace, cfg.ChibiIdleTTL, cfg.ChibiStopGrace)
	}
	if cfg.ChibiWorkerBin != speech.DefaultChibiWorkerBin {
		t.Fatalf("unexpected ChibiWorkerBin: %q", cfg.ChibiWorkerBin)
	}
	if !cfg.SingleEngineMode {
		t.Fatal("expected SINGLE_ENGINE_MODE default true")
	}
	if !cfg.PrewarmOnJoin {
		t.Fatal("expected PREWARM_ON_JOIN default true")
	}
	if !cfg.PrewarmOnTyping {
		t.Fatal("expected PREWARM_ON_TYPING default true")
	}
	if cfg.BotConfig().DisableTypingPrewarm {
		t.Fatal("expected BotConfig().DisableTypingPrewarm=false by default")
	}
	if cfg.OpenJTalkWorkerBin != speech.DefaultOpenJTalkWorkerBin {
		t.Fatalf("unexpected OpenJTalkWorkerBin: %q", cfg.OpenJTalkWorkerBin)
	}
	if cfg.OpenJTalkIdleTTL != speech.DefaultOpenJTalkIdleTTL || cfg.OpenJTalkStopGrace != speech.DefaultOpenJTalkStopGrace {
		t.Fatalf("unexpected OpenJTalk TTLs: idle=%s grace=%s", cfg.OpenJTalkIdleTTL, cfg.OpenJTalkStopGrace)
	}

	t.Setenv("VOICEVOX_URL", "https://voicevox.example.com")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig remote auto: %v", err)
	}
	if cfg.VoicevoxMode != speech.VoicevoxModeRemote {
		t.Fatalf("expected remote mode when VOICEVOX_URL is set, got %q", cfg.VoicevoxMode)
	}

	t.Setenv("DISCORD_TOKEN", "bot-tok")
	t.Setenv("VOICEVOX_MODE", "embedded")
	t.Setenv("VOICEVOX_VVM_TIER", "")
	t.Setenv("VOICEVOX_IDLE_TTL", "90")
	t.Setenv("VOICEVOX_STOP_GRACE", "5s")
	t.Setenv("VOICEVOX_MAX_RSS_MB", "512")
	t.Setenv("VOICEVOX_THREADS", "2")
	t.Setenv("VOICEVOX_MAX_CONCURRENCY", "3")
	t.Setenv("VOICEVOX_MAX_WORKERS", "3")
	t.Setenv("SINGLE_ENGINE_MODE", "false")
	t.Setenv("PREWARM_ON_JOIN", "false")
	t.Setenv("PREWARM_ON_TYPING", "false")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig explicit override: %v", err)
	}
	if cfg.PrewarmOnTyping || !cfg.BotConfig().DisableTypingPrewarm {
		t.Fatal("expected PREWARM_ON_TYPING=false to disable typing prewarm in BotConfig")
	}
	if cfg.DiscordToken != "bot-tok" || cfg.VoicevoxMode != speech.VoicevoxModeEmbedded {
		t.Fatalf("unexpected token/mode: %+v", cfg)
	}
	if cfg.VoicevoxVVMTier != "" || !cfg.VoicevoxVVMTierSet {
		t.Fatalf("expected explicit empty tier with VoicevoxVVMTierSet=true, got tier=%q set=%v", cfg.VoicevoxVVMTier, cfg.VoicevoxVVMTierSet)
	}
	if cfg.VoicevoxIdleTTL != 90*time.Second || cfg.VoicevoxStopGrace != 5*time.Second {
		t.Fatalf("unexpected durations: idle=%s grace=%s", cfg.VoicevoxIdleTTL, cfg.VoicevoxStopGrace)
	}
	if cfg.VoicevoxMaxRSSMB != 512 || cfg.SingleEngineMode || cfg.VoicevoxThreads != 2 || cfg.VoicevoxMaxConcurrency != 3 || cfg.VoicevoxMaxWorkers != 3 {
		t.Fatalf("unexpected overrides: maxRSS=%d singleEngine=%v threads=%d maxConc=%d maxWorkers=%d",
			cfg.VoicevoxMaxRSSMB, cfg.SingleEngineMode, cfg.VoicevoxThreads, cfg.VoicevoxMaxConcurrency, cfg.VoicevoxMaxWorkers)
	}
	botCfg := cfg.BotConfig()
	if botCfg.Token != "bot-tok" || botCfg.Voicevox.Threads != 2 || botCfg.Voicevox.MaxConcurrency != 3 || botCfg.Voicevox.MaxWorkers != 3 || !botCfg.DisableJoinPrewarm {
		t.Fatalf("expected BotConfig to propagate token/threads/concurrency/maxWorkers/DisableJoinPrewarm, got %+v", botCfg)
	}
}

func TestLoadConfigValidationErrors(t *testing.T) {
	t.Setenv("VOICEVOX_MODE", "invalid")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected invalid VOICEVOX_MODE error")
	}

	t.Setenv("VOICEVOX_MODE", "embedded")
	t.Setenv("VOICEVOX_VVM_TIER", "bogus")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected invalid VOICEVOX_VVM_TIER error")
	}

	t.Setenv("VOICEVOX_VVM_TIER", "full")
	t.Setenv("VOICEVOX_IDLE_TTL", "0s")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected non-positive VOICEVOX_IDLE_TTL error")
	}

	t.Setenv("VOICEVOX_IDLE_TTL", "180s")
	t.Setenv("VOICEVOX_STOP_GRACE", "-1s")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected negative VOICEVOX_STOP_GRACE error")
	}

	t.Setenv("VOICEVOX_STOP_GRACE", "10s")
	t.Setenv("VOICEVOX_MAX_RSS_MB", "0")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected non-positive VOICEVOX_MAX_RSS_MB error")
	}

	t.Setenv("VOICEVOX_MAX_RSS_MB", "340")
	t.Setenv("VOICEVOX_THREADS", "0")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected VOICEVOX_THREADS=0 rejected")
	}
	t.Setenv("VOICEVOX_THREADS", "9")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected VOICEVOX_THREADS=9 rejected")
	}
	t.Setenv("VOICEVOX_THREADS", "")
	if cfg, err := LoadConfig(); err != nil || cfg.VoicevoxThreadsSet || cfg.BotConfig().Voicevox.ThreadsSet {
		t.Fatalf("expected empty VOICEVOX_THREADS to leave ThreadsSet=false, got set=%v err=%v", cfg.VoicevoxThreadsSet, err)
	}
	t.Setenv("VOICEVOX_THREADS", "8")
	if cfg, err := LoadConfig(); err != nil || cfg.VoicevoxThreads != 8 || !cfg.VoicevoxThreadsSet || !cfg.BotConfig().Voicevox.ThreadsSet {
		t.Fatalf("expected VOICEVOX_THREADS=8 accepted with ThreadsSet=true, got threads=%d set=%v err=%v", cfg.VoicevoxThreads, cfg.VoicevoxThreadsSet, err)
	}
	t.Setenv("VOICEVOX_THREADS", "1")
	t.Setenv("VOICEVOX_MAX_CONCURRENCY", "0")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected VOICEVOX_MAX_CONCURRENCY=0 rejected")
	}
	t.Setenv("VOICEVOX_MAX_CONCURRENCY", "9")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected VOICEVOX_MAX_CONCURRENCY=9 rejected")
	}
	t.Setenv("VOICEVOX_MAX_CONCURRENCY", "8")
	if cfg, err := LoadConfig(); err != nil || cfg.VoicevoxMaxConcurrency != 8 {
		t.Fatalf("expected VOICEVOX_MAX_CONCURRENCY=8 accepted, got %d err=%v", cfg.VoicevoxMaxConcurrency, err)
	}
	t.Setenv("VOICEVOX_MAX_CONCURRENCY", "4")
	t.Setenv("VOICEVOX_MAX_WORKERS", "0")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected VOICEVOX_MAX_WORKERS=0 rejected")
	}
	t.Setenv("VOICEVOX_MAX_WORKERS", "5")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected VOICEVOX_MAX_WORKERS=5 rejected")
	}
	t.Setenv("VOICEVOX_MAX_WORKERS", "4")
	if cfg, err := LoadConfig(); err != nil || cfg.VoicevoxMaxWorkers != 4 {
		t.Fatalf("expected VOICEVOX_MAX_WORKERS=4 accepted, got workers=%d err=%v", cfg.VoicevoxMaxWorkers, err)
	}
	t.Setenv("VOICEVOX_ORT_OPT_LEVEL", "4")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected VOICEVOX_ORT_OPT_LEVEL=4 rejected")
	}
	t.Setenv("VOICEVOX_ORT_OPT_LEVEL", "3")
	t.Setenv("VOICEVOX_CONCURRENT_SESSIONS", "false")
	t.Setenv("VOICEVOX_CONCURRENT_PER_WORKER", "2")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected VOICEVOX_CONCURRENT_PER_WORKER>1 rejected when VOICEVOX_CONCURRENT_SESSIONS=false")
	}
	t.Setenv("VOICEVOX_CONCURRENT_PER_WORKER", "")
	t.Setenv("VOICEVOX_THREADS", "")
	t.Setenv("VOICEVOX_MAX_WORKERS", "")
	t.Setenv("VOICEVOX_MAX_CONCURRENCY", "")
	if cfg, err := LoadConfig(); err != nil || cfg.VoicevoxConcurrentSessions || cfg.VoicevoxThreads != speech.DefaultVoicevoxLegacyThreads || cfg.VoicevoxMaxWorkers != 2 || cfg.VoicevoxConcurrentPerWorker != 1 {
		t.Fatalf("expected VOICEVOX_CONCURRENT_SESSIONS=false single-var rollback defaults, got %+v err=%v", cfg, err)
	}
}

func TestLoadConfigOwnerIDs(t *testing.T) {
	t.Setenv("VOICEVOX_MODE", "embedded")
	t.Setenv("VOICEVOX_VVM_TIER", "commercial")
	t.Setenv("VOICEVOX_IDLE_TTL", "")
	t.Setenv("VOICEVOX_STOP_GRACE", "")
	t.Setenv("VOICEVOX_MAX_RSS_MB", "")

	t.Setenv("OWNER_GUILD_ID", "")
	t.Setenv("OWNER_USER_IDS", "")
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig empty owner envs: %v", err)
	}
	if cfg.OwnerGuildID != 0 || len(cfg.OwnerUserIDs) != 0 {
		t.Fatalf("expected empty owner envs, got guild=%d users=%v", cfg.OwnerGuildID, cfg.OwnerUserIDs)
	}

	t.Setenv("OWNER_GUILD_ID", "1129636085207683092")
	t.Setenv("OWNER_USER_IDS", "1001, 1002")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig valid owner envs: %v", err)
	}
	if cfg.OwnerGuildID.String() != "1129636085207683092" || len(cfg.OwnerUserIDs) != 2 {
		t.Fatalf("unexpected owners: guild=%s users=%v", cfg.OwnerGuildID, cfg.OwnerUserIDs)
	}

	t.Setenv("OWNER_GUILD_ID", "not-a-snowflake")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected invalid OWNER_GUILD_ID error")
	}
}

func TestLoadConfigOIDC(t *testing.T) {
	t.Setenv("VOICEVOX_MODE", "embedded")
	t.Setenv("VOICEVOX_VVM_TIER", "commercial")
	t.Setenv("OIDC_ISSUER", "https://oidc.cloudflare.com/accounts/acc123")
	t.Setenv("OIDC_AUDIENCE", "")
	t.Setenv("OIDC_ALLOWED_SUBJECTS", "")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected error when OIDC_AUDIENCE missing")
	}

	t.Setenv("OIDC_AUDIENCE", "https://voicett-api.internal")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected error when OIDC_ALLOWED_SUBJECTS missing")
	}

	t.Setenv("OIDC_ALLOWED_SUBJECTS", "worker:voicett-web, worker:voicett-ops")
	t.Setenv("OIDC_JWKS_URL", "not-a-url")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected error for invalid OIDC_JWKS_URL")
	}

	t.Setenv("OIDC_JWKS_URL", "https://oidc.cloudflare.com/accounts/acc123/.well-known/jwks.json")
	t.Setenv("OIDC_ALLOW_STATIC_BEARER", "true")
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig valid OIDC: %v", err)
	}
	if cfg.OIDCIssuer != "https://oidc.cloudflare.com/accounts/acc123" ||
		cfg.OIDCAudience != "https://voicett-api.internal" ||
		len(cfg.OIDCAllowedSubjects) != 2 ||
		!cfg.OIDCAllowStaticBearer {
		t.Fatalf("unexpected OIDC config: %+v", cfg)
	}
}

func TestLoadConfigRailwayDrainingSeconds(t *testing.T) {
	t.Setenv("VOICEVOX_MODE", "embedded")
	t.Setenv("VOICEVOX_VVM_TIER", "commercial")
	t.Setenv("OIDC_ISSUER", "")
	t.Setenv("RAILWAY_DEPLOYMENT_DRAINING_SECONDS", "")

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig default draining: %v", err)
	}
	if cfg.ShutdownTimeout != 25*time.Second {
		t.Fatalf("expected default ShutdownTimeout 25s, got %s", cfg.ShutdownTimeout)
	}

	t.Setenv("RAILWAY_DEPLOYMENT_DRAINING_SECONDS", "60")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig 60s draining: %v", err)
	}
	if cfg.ShutdownTimeout != 55*time.Second {
		t.Fatalf("expected 55s ShutdownTimeout for 60s draining, got %s", cfg.ShutdownTimeout)
	}

	t.Setenv("RAILWAY_DEPLOYMENT_DRAINING_SECONDS", "10")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig 10s draining: %v", err)
	}
	if cfg.ShutdownTimeout != 5*time.Second {
		t.Fatalf("expected 5s ShutdownTimeout for 10s draining, got %s", cfg.ShutdownTimeout)
	}

	t.Setenv("RAILWAY_DEPLOYMENT_DRAINING_SECONDS", "4")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig 4s draining: %v", err)
	}
	if cfg.ShutdownTimeout != 4*time.Second {
		t.Fatalf("expected 4s ShutdownTimeout for short 4s draining, got %s", cfg.ShutdownTimeout)
	}

	t.Setenv("RAILWAY_DEPLOYMENT_DRAINING_SECONDS", "0")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected error for RAILWAY_DEPLOYMENT_DRAINING_SECONDS=0")
	}

	t.Setenv("RAILWAY_DEPLOYMENT_DRAINING_SECONDS", "notanint")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected error for invalid RAILWAY_DEPLOYMENT_DRAINING_SECONDS")
	}
}

func TestLoadConfigPublicBaseURL(t *testing.T) {
	t.Setenv("VOICEVOX_MODE", "embedded")
	t.Setenv("VOICEVOX_VVM_TIER", "commercial")
	t.Setenv("OIDC_ISSUER", "")
	t.Setenv("PUBLIC_BASE_URL", "")

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig default PUBLIC_BASE_URL: %v", err)
	}
	if cfg.PublicBaseURL != "https://voicett.liria.me" {
		t.Fatalf("expected default PublicBaseURL, got %q", cfg.PublicBaseURL)
	}

	t.Setenv("PUBLIC_BASE_URL", "https://custom.example.com/")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig custom PUBLIC_BASE_URL: %v", err)
	}
	if cfg.PublicBaseURL != "https://custom.example.com" || cfg.BotConfig().PublicBaseURL != "https://custom.example.com" {
		t.Fatalf("expected trimmed custom PublicBaseURL, got %q", cfg.PublicBaseURL)
	}

	for _, bad := range []string{
		"not-a-url",
		"javascript:alert(1)",
		"https://user:pass@example.com",
		"https://example.com?a=1",
		"https://example.com#frag",
		"https://example.com/foo bar",
	} {
		t.Setenv("PUBLIC_BASE_URL", bad)
		if _, err := LoadConfig(); err == nil {
			t.Fatalf("expected invalid PUBLIC_BASE_URL %q rejected", bad)
		}
	}
}

func TestLoadConfigDevAutoStop(t *testing.T) {
	t.Setenv("VOICEVOX_MODE", "embedded")
	t.Setenv("VOICEVOX_VVM_TIER", "commercial")
	t.Setenv("OIDC_ISSUER", "")
	t.Setenv("DEV_IDLE_SHUTDOWN", "")
	t.Setenv("DEV_MAX_UPTIME", "")

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig default dev auto-stop: %v", err)
	}
	if cfg.DevIdleShutdown != 0 || cfg.DevMaxUptime != 0 {
		t.Fatalf("expected disabled dev auto-stop by default, got idle=%s max=%s", cfg.DevIdleShutdown, cfg.DevMaxUptime)
	}

	t.Setenv("DEV_IDLE_SHUTDOWN", "30m")
	t.Setenv("DEV_MAX_UPTIME", "7200")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig explicit dev auto-stop: %v", err)
	}
	if cfg.DevIdleShutdown != 30*time.Minute || cfg.DevMaxUptime != 2*time.Hour {
		t.Fatalf("unexpected dev auto-stop durations: idle=%s max=%s", cfg.DevIdleShutdown, cfg.DevMaxUptime)
	}

	for _, zeroVal := range []string{"0", "0s", "off", "false", "disabled"} {
		t.Setenv("DEV_IDLE_SHUTDOWN", zeroVal)
		t.Setenv("DEV_MAX_UPTIME", zeroVal)
		cfg, err = LoadConfig()
		if err != nil {
			t.Fatalf("expected %q to disable dev auto-stop, got err=%v", zeroVal, err)
		}
		if cfg.DevIdleShutdown != 0 || cfg.DevMaxUptime != 0 {
			t.Fatalf("expected %q to produce 0 duration, got idle=%s max=%s", zeroVal, cfg.DevIdleShutdown, cfg.DevMaxUptime)
		}
	}

	t.Setenv("DEV_IDLE_SHUTDOWN", "-5m")
	t.Setenv("DEV_MAX_UPTIME", "")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected negative DEV_IDLE_SHUTDOWN rejected")
	}

	t.Setenv("DEV_IDLE_SHUTDOWN", "")
	t.Setenv("DEV_MAX_UPTIME", "notaduration")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected invalid DEV_MAX_UPTIME rejected")
	}
}
