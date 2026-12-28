package main

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/liria24/voicett/internal/pagecache"
	"github.com/liria24/voicett/internal/workerkit"
)

const (
	defaultDicDir    = "/var/lib/mecab/dic/open-jtalk/naist-jdic"
	defaultVoiceDir  = "/usr/share/hts-voice"
	defaultIdleTTL   = 45 * time.Second
	defaultLRUVoices = 3
	defaultMaxSlots  = 2

	maxTextRunes = workerkit.MaxTextRunes
	maxTextBytes = workerkit.MaxTextBytes

	minSpeedScale = 0.50
	maxSpeedScale = 2.00
	minPitchScale = -12.0
	maxPitchScale = 12.0
	minAlphaScale = 0.40
	maxAlphaScale = 0.70
	minVolumeGain = 0.0
	maxVolumeGain = 2.0
)

type synthEngine interface {
	SynthesizeStream(
		voicePath string,
		text string,
		speed float64,
		pitch float64,
		alpha *float64,
		gain float64,
		startResponse func(),
		writeChunk func([]byte) error,
	) error
	UnloadVoices()
	Close() error
}

type workerConfig struct {
	workerkit.BaseConfig
	DicDir    string
	VoiceDir  string
	LRUVoices int
	MaxSlots  int
}

func loadWorkerConfig() (workerConfig, error) {
	base, err := workerkit.LoadBaseConfig("OJT", defaultIdleTTL)
	if err != nil {
		return workerConfig{}, err
	}

	lruVoices := defaultLRUVoices
	if raw := strings.TrimSpace(os.Getenv("OJT_LRU_VOICES")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			return workerConfig{}, fmt.Errorf("invalid OJT_LRU_VOICES %q: %w", raw, err)
		}
		if n < 1 {
			n = 1
		}
		if n > 3 {
			n = 3
		}
		lruVoices = n
	}

	maxSlots := defaultMaxSlots
	if raw := strings.TrimSpace(os.Getenv("OJT_MAX_SLOTS")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			return workerConfig{}, fmt.Errorf("invalid OJT_MAX_SLOTS %q: %w", raw, err)
		}
		if n < 1 {
			n = 1
		}
		if n > 8 {
			n = 8
		}
		maxSlots = n
	}

	dicDir := cmp.Or(strings.TrimSpace(os.Getenv("OJT_DIC_DIR")), defaultDicDir)
	voiceDir := cmp.Or(strings.TrimSpace(os.Getenv("OJT_VOICE_DIR")), defaultVoiceDir)

	return workerConfig{
		BaseConfig: base,
		DicDir:     dicDir,
		VoiceDir:   voiceDir,
		LRUVoices:  lruVoices,
		MaxSlots:   maxSlots,
	}, nil
}

type ttsRequest struct {
	Text         string   `json:"text"`
	VoiceRelPath string   `json:"voice_rel_path"`
	SpeedScale   float64  `json:"speed_scale"`
	PitchScale   float64  `json:"pitch_scale"`
	AlphaScale   *float64 `json:"alpha_scale,omitempty"`
	VolumeGain   float64  `json:"volume_gain"`
}

type workerServer struct {
	voiceDir    string
	voiceDirAbs string
	engine      synthEngine
	lifecycle   *workerkit.Lifecycle
	logger      *slog.Logger
}

func newWorkerServer(voiceDir string, engine synthEngine, idleTTL time.Duration, logger *slog.Logger, triggerExit func()) (*workerServer, error) {
	if logger == nil {
		logger = slog.Default()
	}
	absDir, err := filepath.Abs(voiceDir)
	if err != nil {
		return nil, fmt.Errorf("resolve voice dir: %w", err)
	}
	if realDir, err := filepath.EvalSymlinks(absDir); err == nil {
		absDir = realDir
	}
	return &workerServer{
		voiceDir:    voiceDir,
		voiceDirAbs: absDir,
		engine:      engine,
		lifecycle:   workerkit.NewLifecycle(idleTTL, triggerExit),
		logger:      logger,
	}, nil
}

func (s *workerServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		workerkit.HandleHealth(s.lifecycle, w, r)
	})
	mux.HandleFunc("POST /v1/tts", s.handleTTS)
	mux.HandleFunc("POST /v1/unload", func(w http.ResponseWriter, r *http.Request) {
		workerkit.HandleUnload(s.lifecycle, s.engine.UnloadVoices, w, r)
	})
	return mux
}

func (s *workerServer) handleTTS(w http.ResponseWriter, r *http.Request) {
	if s.lifecycle.IsDraining() {
		workerkit.WriteDrainingError(w)
		return
	}

	var req ttsRequest
	if !workerkit.ReadJSONBody(w, r, &req, false) {
		return
	}

	text := normalizeInputText(req.Text)
	if text == "" {
		workerkit.WriteJSONError(w, http.StatusBadRequest, "empty_text", "text must not be empty")
		return
	}
	if utf8.RuneCountInString(text) > maxTextRunes || len(text) > maxTextBytes {
		workerkit.WriteJSONError(w, http.StatusBadRequest, "text_too_long", "text exceeds length limit")
		return
	}

	voicePath, err := resolveVoicePath(s.voiceDirAbs, req.VoiceRelPath)
	if err != nil {
		workerkit.WriteJSONError(w, http.StatusBadRequest, "invalid_voice", err.Error())
		return
	}

	speed := workerkit.ClampFloat(req.SpeedScale, minSpeedScale, maxSpeedScale, 1.0)
	pitch := workerkit.ClampFloat(req.PitchScale, minPitchScale, maxPitchScale, 0.0)
	gain := workerkit.ClampFloat(req.VolumeGain, minVolumeGain, maxVolumeGain, 0.40)
	var alpha *float64
	if req.AlphaScale != nil {
		a := workerkit.ClampFloat(*req.AlphaScale, minAlphaScale, maxAlphaScale, 0.55)
		alpha = &a
	}

	if !s.lifecycle.TryAcquire() {
		workerkit.WriteDrainingError(w)
		return
	}
	defer s.lifecycle.Release()

	opusWriter := workerkit.NewOpusResponseWriter(w)
	err = s.engine.SynthesizeStream(
		voicePath,
		text,
		speed,
		pitch,
		alpha,
		gain,
		nil,
		opusWriter.WriteChunk,
	)
	if err != nil {
		if !opusWriter.Streamed() {
			s.logger.Error("ojt-worker synthesis failed", slog.Any("err", err))
			workerkit.WriteJSONError(w, http.StatusInternalServerError, "synthesis_failed", "speech synthesis failed")
		} else {
			s.logger.Warn("ojt-worker streaming interrupted", slog.Any("err", err))
		}
		return
	}
	opusWriter.Finish()
}

func resolveVoicePath(voiceDirAbs, relPath string) (string, error) {
	rel := strings.TrimSpace(relPath)
	if rel == "" || strings.ContainsRune(rel, '\x00') {
		return "", errors.New("voice_rel_path must not be empty")
	}
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`) {
		return "", errors.New("voice_rel_path must be relative")
	}
	for _, part := range strings.Split(strings.ReplaceAll(rel, `\`, "/"), "/") {
		if part == ".." {
			return "", errors.New("voice_rel_path must not contain '..'")
		}
	}
	cleaned := filepath.Clean(filepath.FromSlash(rel))
	if !strings.EqualFold(filepath.Ext(cleaned), ".htsvoice") {
		return "", errors.New("voice_rel_path must end with .htsvoice")
	}
	candidate := filepath.Join(voiceDirAbs, cleaned)
	relCheck, err := filepath.Rel(voiceDirAbs, candidate)
	if err != nil || relCheck == "." || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", errors.New("voice_rel_path escapes voice directory")
	}
	fi, err := os.Stat(candidate)
	if err != nil || !fi.Mode().IsRegular() {
		return "", errors.New("voice file not found or not a regular file")
	}
	realCandidate, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", errors.New("voice file could not be resolved")
	}
	relReal, err := filepath.Rel(voiceDirAbs, realCandidate)
	if err != nil || relReal == "." || relReal == ".." || strings.HasPrefix(relReal, ".."+string(filepath.Separator)) {
		return "", errors.New("voice symlink escapes voice directory")
	}
	return realCandidate, nil
}

func normalizeInputText(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	return strings.Join(strings.Fields(s), " ")
}

var evictFilePageCacheFn = func(path string) {
	pagecache.EvictFile(path, false)
}

// evictOJTPageCache drops page cache exclusively for ojt-worker's private .htsvoice files.
// Shared naist-jdic files are intentionally excluded here so the parent supervisor can
// coordinate eviction with voicevox-go via evictOpenJTalkDictIfPeerStopped.
func evictOJTPageCache(voicePaths []string) {
	for _, vp := range voicePaths {
		if vp != "" {
			evictFilePageCacheFn(vp)
		}
	}
}

func newWorkerHTTPServer(handler http.Handler) *http.Server {
	return workerkit.NewHTTPServer(handler)
}

func main() {
	cfg, err := loadWorkerConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "ojt-worker config error: %v\n", err)
		os.Exit(1)
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel}))

	engine, err := openNativeEngine(cfg.DicDir, cfg.LRUVoices, cfg.MaxSlots)
	if err != nil {
		logger.Error("failed to open Open JTalk engine", slog.Any("err", err))
		os.Exit(1)
	}
	defer func() { _ = engine.Close() }()

	err = workerkit.RunUnixServer(
		cfg.BaseConfig,
		logger,
		func(triggerStop func()) (http.Handler, *workerkit.Lifecycle, error) {
			ws, initErr := newWorkerServer(cfg.VoiceDir, engine, cfg.IdleTTL, logger, triggerStop)
			if initErr != nil {
				return nil, nil, fmt.Errorf("initialize worker server: %w", initErr)
			}
			return ws.handler(), ws.lifecycle, nil
		},
		func() {
			logger.Info("ojt-worker listening",
				slog.String("socket", cfg.SocketPath),
				slog.String("dic_dir", cfg.DicDir),
				slog.String("idle_ttl", cfg.IdleTTL.String()),
				slog.Int("lru_voices", cfg.LRUVoices),
				slog.Int("max_slots", cfg.MaxSlots),
			)
		},
	)
	if err != nil {
		logger.Error("ojt-worker server failed", slog.Any("err", err))
		os.Exit(1)
	}
}
