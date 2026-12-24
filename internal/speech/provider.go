package speech

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"

	"golang.org/x/text/unicode/norm"
)

const (
	// DefaultTTSCacheMaxBytes caps /data/audio_cache.db at 64 MiB via Window-LRU + time-decaying LFU.
	DefaultTTSCacheMaxBytes int64 = 64 * 1024 * 1024

	// minBurstBoostRunes excludes short reusable phrases (<= 20 runes) from burst speed-boost
	// so hype/chat bursts still hit and populate normal-speed cache entries.
	minBurstBoostRunes = 21
	// maxCacheableChunkRunes skips caching long one-off sentences (> 70 runes) to avoid
	// SQLite write/WAL/Window churn for ultra-low-repeat utterances.
	maxCacheableChunkRunes = 70
	// maxCacheableOpusBytes bounds the largest individual Opus blob admitted to audio_cache.db.
	maxCacheableOpusBytes = 32 * 1024

	MinSpeedScale = 0.50
	MaxSpeedScale = 2.00

	MinOpenJTalkPitch = -12.0
	MaxOpenJTalkPitch = 12.0

	MinChibiPitch = -6.0
	MaxChibiPitch = 6.0

	MinVoicevoxPitch = -0.15
	MaxVoicevoxPitch = 0.15

	MinOpenJTalkAlpha = 0.40
	MaxOpenJTalkAlpha = 0.70

	MinNormalizedPitch = -5.0
	MaxNormalizedPitch = 5.0
)

// ErrUnknownProvider is returned when a synthesis request specifies an unregistered provider.
var ErrUnknownProvider = errors.New("speech: unknown TTS provider")

// ErrOpusRescaleUnsupported is returned when in-process libopus rescaling is unavailable.
var ErrOpusRescaleUnsupported = errors.New("speech: opus rescaling unavailable without CGO/libopus")

// OpusRescaler rescales a 4-byte LE length-prefixed 24 kHz mono Opus stream by linear gainRatio.
type OpusRescaler interface {
	RescaleOpus24kMono(blob []byte, gainRatio float64) ([]byte, error)
}

// OpusRescaler48k rescales a 4-byte LE length-prefixed 48 kHz mono Opus stream by linear gainRatio.
type OpusRescaler48k interface {
	RescaleOpus48kMono(blob []byte, gainRatio float64) ([]byte, error)
}

// IdleDrainable is implemented by pooled native resources (such as libopus pools) that can
// destroy idle C allocations on 0-VC idle transitions without permanently closing the pool.
type IdleDrainable interface {
	DrainIdle()
}

// SynthesisRequest describes a single chunk synthesis request routed to a SpeechProvider.
type SynthesisRequest struct {
	Provider             string   `json:"provider"`
	VoiceID              string   `json:"voice_id,omitempty"`
	StyleID              int      `json:"style_id,omitempty"`
	Text                 string   `json:"text,omitempty"`
	SpeedScale           float64  `json:"speed_scale,omitempty"`
	PitchScale           float64  `json:"pitch_scale,omitempty"`
	AlphaScale           *float64 `json:"alpha_scale,omitempty"`
	VolumePercent        int      `json:"volume_percent,omitempty"`
	SpeedBoostMultiplier float64  `json:"-"` // transient per-message burst boost; excluded from CacheKeyV3 & handoff
}

// BurstSpeedBoostMultiplier returns a temporary playback speed multiplier based on the number of
// remaining queued messages after popping the current message.
func BurstSpeedBoostMultiplier(pending int) float64 {
	switch {
	case pending >= 4:
		return 1.30
	case pending >= 2:
		return 1.15
	default:
		return 1.0
	}
}

func clampFinite(v, lo, hi, fallback float64, requirePositive bool) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || (requirePositive && v <= 0) {
		return fallback
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// ClampSpeedScale clamps speed_scale to [0.50, 2.00], defaulting invalid/non-positive values to 1.00.
func ClampSpeedScale(v float64) float64 {
	return clampFinite(v, MinSpeedScale, MaxSpeedScale, 1.0, true)
}

// ClampOpenJTalkPitch clamps Open JTalk additional half-tone (-fm) to [-12.0, +12.0].
func ClampOpenJTalkPitch(v float64) float64 {
	return clampFinite(v, MinOpenJTalkPitch, MaxOpenJTalkPitch, 0.0, false)
}

// ClampChibiPitch clamps Chibi-TTS pitch shift in semitones to [-6.0, +6.0].
func ClampChibiPitch(v float64) float64 {
	return clampFinite(v, MinChibiPitch, MaxChibiPitch, 0.0, false)
}

// ClampVoicevoxPitch clamps VOICEVOX pitch_scale to [-0.15, +0.15].
func ClampVoicevoxPitch(v float64) float64 {
	return clampFinite(v, MinVoicevoxPitch, MaxVoicevoxPitch, 0.0, false)
}

// ClampOpenJTalkAlpha clamps Open JTalk all-pass constant (-a) to [0.40, 0.70].
func ClampOpenJTalkAlpha(v float64) float64 {
	return clampFinite(v, MinOpenJTalkAlpha, MaxOpenJTalkAlpha, 0.55, false)
}

func providerPitchMax(provider string) float64 {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case ProviderVoicevox:
		return MaxVoicevoxPitch
	case ProviderChibi:
		return MaxChibiPitch
	default:
		return MaxOpenJTalkPitch
	}
}

// NormalizePitchToScale maps a provider-native pitch value into the unified [-5.0, +5.0] UI scale.
func NormalizePitchToScale(provider string, nativePitch float64) float64 {
	if math.IsNaN(nativePitch) || math.IsInf(nativePitch, 0) {
		return 0.0
	}
	maxNative := providerPitchMax(provider)
	if nativePitch < -maxNative {
		nativePitch = -maxNative
	} else if nativePitch > maxNative {
		nativePitch = maxNative
	}
	norm := (nativePitch / maxNative) * MaxNormalizedPitch
	norm = math.Round(norm*100) / 100
	if math.Abs(norm) < 1e-9 {
		return 0.0
	}
	return norm
}

// DenormalizePitchFromScale maps a unified [-5.0, +5.0] UI pitch value into provider-native units.
func DenormalizePitchFromScale(provider string, normPitch float64) float64 {
	if math.IsNaN(normPitch) || math.IsInf(normPitch, 0) {
		return 0.0
	}
	if normPitch < MinNormalizedPitch {
		normPitch = MinNormalizedPitch
	} else if normPitch > MaxNormalizedPitch {
		normPitch = MaxNormalizedPitch
	}
	prov := strings.ToLower(strings.TrimSpace(provider))
	maxNative := providerPitchMax(prov)
	native := (normPitch / MaxNormalizedPitch) * maxNative
	if prov == ProviderVoicevox {
		native = math.Round(native*1000) / 1000
	} else {
		native = math.Round(native*100) / 100
	}
	if math.Abs(native) < 1e-9 {
		return 0.0
	}
	return native
}

// NormalizeRequest normalizes provider name, text whitespace, voice/style defaults, and acoustic clamps.
func NormalizeRequest(req SynthesisRequest) SynthesisRequest {
	out := req
	out.Provider = cmp.Or(strings.ToLower(strings.TrimSpace(out.Provider)), DefaultProvider)
	out.Text = strings.TrimSpace(out.Text)
	out.SpeedScale = ClampSpeedScale(out.SpeedScale)
	out.VolumePercent = NormalizeVolumePercent(out.VolumePercent)
	if math.IsNaN(out.SpeedBoostMultiplier) || math.IsInf(out.SpeedBoostMultiplier, 0) || out.SpeedBoostMultiplier <= 1.0 {
		out.SpeedBoostMultiplier = 0
	}

	switch out.Provider {
	case ProviderVoicevox:
		out.PitchScale = ClampVoicevoxPitch(out.PitchScale)
		if out.StyleID < 0 {
			out.StyleID = DefaultStyleID
		}
		out.VoiceID = ""
		out.AlphaScale = nil
	case ProviderChibi:
		out.VoiceID = cmp.Or(strings.ToLower(strings.TrimSpace(out.VoiceID)), DefaultChibiVoiceID)
		out.PitchScale = ClampChibiPitch(out.PitchScale)
		out.AlphaScale = nil
	default:
		out.VoiceID = cmp.Or(strings.TrimSpace(out.VoiceID), DefaultOpenJTalkVoiceID)
		out.PitchScale = ClampOpenJTalkPitch(out.PitchScale)
		if out.AlphaScale != nil {
			a := ClampOpenJTalkAlpha(*out.AlphaScale)
			out.AlphaScale = &a
		}
	}
	return out
}

// normalizeCacheText canonicalizes surface variants for audio cache keys without altering
// the text sent to TTS engines. It applies NFKC, ASCII lowercasing, collapsing 3+ consecutive
// 'w' laughter runs to "www", normalizing and deduplicating consecutive '！'/'？', and trimming
// trailing Japanese periods ('。'). Trailing '！' and '？' are strictly preserved because both
// VOICEVOX and Chibi-TTS use them to control sentence-final prosody.
func normalizeCacheText(s string) string {
	nfkc := strings.TrimSpace(norm.NFKC.String(s))
	if nfkc == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(nfkc))
	wRun := 0
	var prevEmitted rune
	for _, r := range nfkc {
		if r >= 'A' && r <= 'Z' {
			r = 'a' + (r - 'A')
		}
		switch r {
		case '!':
			r = '！'
		case '?':
			r = '？'
		}
		if r == 'w' {
			wRun++
			if wRun > 3 {
				continue
			}
		} else {
			wRun = 0
		}
		if (r == '！' || r == '？') && prevEmitted == r {
			continue
		}
		b.WriteRune(r)
		prevEmitted = r
	}
	out := b.String()
	if trimmed := strings.TrimRight(out, "。"); trimmed != "" {
		return trimmed
	}
	return out
}

func quantizeCacheSpeed(speed float64) float64 {
	return math.Round(speed*20.0) / 20.0
}

func quantizeCachePitch(provider string, nativePitch float64) float64 {
	q := math.Round(NormalizePitchToScale(provider, nativePitch)*2.0) / 2.0
	if math.Abs(q) < 1e-9 {
		return 0.0
	}
	return q
}

// CacheKeyV3 computes the deterministic SHA-256 cache key isolating provider, voice/style,
// quantized acoustic parameters, volume, and cache-normalized text.
func CacheKeyV3(req SynthesisRequest) (cacheKey string, textHash string) {
	normReq := NormalizeRequest(req)
	cacheText := normalizeCacheText(normReq.Text)
	th := sha256.Sum256([]byte(cacheText))
	textHash = hex.EncodeToString(th[:])

	voiceKey := normReq.VoiceID
	if normReq.Provider == ProviderVoicevox {
		voiceKey = fmt.Sprintf("style:%d", normReq.StyleID)
	}
	alphaKey := "default"
	if normReq.AlphaScale != nil {
		alphaKey = fmt.Sprintf("%.3f", *normReq.AlphaScale)
	}

	rawKey := fmt.Sprintf("v3|%s|%s|spd%.2f|pit%.1f|alp%s|vol%d|%s",
		normReq.Provider,
		voiceKey,
		quantizeCacheSpeed(normReq.SpeedScale),
		quantizeCachePitch(normReq.Provider, normReq.PitchScale),
		alphaKey,
		normReq.VolumePercent,
		cacheText,
	)
	full := sha256.Sum256([]byte(rawKey))
	cacheKey = hex.EncodeToString(full[:])
	return cacheKey, textHash
}

// SpeechProvider synthesizes a normalized text chunk directly into 4-byte LE length-prefixed Opus frames.
type SpeechProvider interface {
	Name() string
	SynthesizeRaw(ctx context.Context, req SynthesisRequest) ([]byte, error)
}

// Synthesizer synthesizes short text chunks into length-prefixed Opus frame blobs with caching.
type Synthesizer interface {
	Synthesize(ctx context.Context, req SynthesisRequest) (opusBlob []byte, cacheHit bool, err error)
}
