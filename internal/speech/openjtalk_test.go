package speech

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOpenJTalkProviderSubprocessArgsAndClampingAndAlphaOmission(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "ojt.json")
	t.Setenv("DISCORD_TOKEN", "secret-token-should-not-leak")
	t.Setenv("OAUTH_STATE_SECRET", "secret-oauth-should-not-leak")

	enc := &fakeOpusEncoder{}
	p := NewOpenJTalkProvider(OpenJTalkConfig{
		BinaryPath:     os.Args[0],
		DicDir:         "/dic/path",
		VoiceDir:       "/voices",
		MaxConcurrency: 2,
		OpusEncoder:    enc,
		testEnv: []string{
			"TEST_FAKE_OPENJTALK=1",
			"TEST_FAKE_OPENJTALK_LOG=" + logPath,
		},
	}, nil)

	blob, err := p.SynthesizeRaw(context.Background(), SynthesisRequest{
		Provider: ProviderOpenJTalk, VoiceID: "mei_happy", Text: "おはよう\nございます\r\nテスト",
		SpeedScale: 5.0, PitchScale: -99, AlphaScale: nil, VolumePercent: 100,
	})
	if err != nil || len(blob) == 0 {
		t.Fatalf("OpenJTalk SynthesizeRaw failed: len=%d err=%v", len(blob), err)
	}
	if got := int16(binary.LittleEndian.Uint16(enc.lastMonoPCM[0:2])); got != 4000 {
		t.Fatalf("expected scaled mono sample 4000, got %d", got)
	}
	var rec struct {
		Args  []string `json:"args"`
		Stdin string   `json:"stdin"`
		Env   []string `json:"env"`
	}
	raw, _ := os.ReadFile(logPath)
	_ = json.Unmarshal(raw, &rec)
	envJoined := strings.Join(rec.Env, "\n")
	if strings.Contains(envJoined, "DISCORD_TOKEN=") || strings.Contains(envJoined, "OAUTH_STATE_SECRET=") || strings.Contains(envJoined, "secret-token-should-not-leak") {
		t.Fatalf("parent secrets leaked into open_jtalk env: %s", envJoined)
	}
	argsJoined := strings.Join(rec.Args, " ")
	if !strings.Contains(argsJoined, "-r 2.00") || !strings.Contains(argsJoined, "-fm -12.00") || strings.Contains(argsJoined, " -a ") {
		t.Fatalf("unexpected args: %q", argsJoined)
	}
	if !strings.Contains(argsJoined, "-ow /dev/stdout") || strings.Contains(rec.Stdin, "\n") {
		t.Fatalf("unexpected stdout/stdin: args=%q stdin=%q", argsJoined, rec.Stdin)
	}

	alpha := 0.99
	if _, err := p.SynthesizeRaw(context.Background(), SynthesisRequest{
		Provider: ProviderOpenJTalk, VoiceID: "takumi_sad", Text: "てすと", SpeedScale: 1.0, AlphaScale: &alpha, VolumePercent: 100,
	}); err != nil {
		t.Fatalf("OpenJTalk with alpha failed: %v", err)
	}
	raw, _ = os.ReadFile(logPath)
	_ = json.Unmarshal(raw, &rec)
	if !strings.Contains(strings.Join(rec.Args, " "), "-a 0.700") {
		t.Fatalf("expected clamped -a 0.700, got %v", rec.Args)
	}
	if _, err := p.SynthesizeRaw(context.Background(), SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "../../etc/passwd", Text: "bad"}); err == nil {
		t.Fatal("expected traversal voice ID rejected")
	}
	if _, err := p.SynthesizeRaw(context.Background(), SynthesisRequest{Provider: ProviderOpenJTalk, VoiceID: "mei_normal", Text: strings.Repeat("あ", HardMaxChunkRunes+1)}); err == nil {
		t.Fatal("expected >HardMaxChunkRunes rejected")
	}

	pOverflow := NewOpenJTalkProvider(OpenJTalkConfig{
		BinaryPath:     os.Args[0],
		DicDir:         "/dic/path",
		VoiceDir:       "/voices",
		MaxConcurrency: 1,
		Timeout:        10 * time.Second,
		OpusEncoder:    enc,
		testEnv: []string{
			"TEST_FAKE_OPENJTALK=1",
			"TEST_FAKE_OPENJTALK_OVERFLOW=1",
		},
	}, nil)
	start := time.Now()
	_, err = pOverflow.SynthesizeRaw(context.Background(), SynthesisRequest{
		Provider: ProviderOpenJTalk, VoiceID: "mei_normal", Text: "テスト",
	})
	if err == nil || !strings.Contains(err.Error(), "16 MiB") {
		t.Fatalf("expected 16 MiB overflow error, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("expected early abort on overflow, took %v", elapsed)
	}
}

func TestNormalizedPitchScaleConversion(t *testing.T) {
	t.Parallel()
	cases := []struct {
		provider string
		native   float64
		norm     float64
	}{
		{ProviderOpenJTalk, 0, 0},
		{ProviderOpenJTalk, 12, 5},
		{ProviderOpenJTalk, -12, -5},
		{ProviderOpenJTalk, 6, 2.5},
		{ProviderOpenJTalk, 99, 5},
		{ProviderChibi, 0, 0},
		{ProviderChibi, 6, 5},
		{ProviderChibi, -3, -2.5},
		{ProviderVoicevox, 0, 0},
		{ProviderVoicevox, 0.15, 5},
		{ProviderVoicevox, -0.075, -2.5},
		{ProviderVoicevox, -1.0, -5},
	}
	for _, tc := range cases {
		got := NormalizePitchToScale(tc.provider, tc.native)
		if math.Abs(got-tc.norm) > 1e-6 {
			t.Fatalf("NormalizePitchToScale(%s, %v) = %v, want %v", tc.provider, tc.native, got, tc.norm)
		}
		if math.Signbit(got) && got == 0 {
			t.Fatalf("NormalizePitchToScale(%s, %v) returned -0.0", tc.provider, tc.native)
		}
	}

	// Denormalization + clamping + rounding.
	if got := DenormalizePitchFromScale(ProviderOpenJTalk, 5); got != 12 {
		t.Fatalf("openjtalk +5 => %v", got)
	}
	if got := DenormalizePitchFromScale(ProviderChibi, -5); got != -6 {
		t.Fatalf("chibi -5 => %v", got)
	}
	if got := DenormalizePitchFromScale(ProviderVoicevox, 2.5); got != 0.075 {
		t.Fatalf("voicevox +2.5 => %v", got)
	}
	if got := DenormalizePitchFromScale(ProviderVoicevox, 99); got != 0.15 {
		t.Fatalf("voicevox clamp => %v", got)
	}
	if got := DenormalizePitchFromScale(ProviderOpenJTalk, math.Copysign(0, -1)); got != 0 || math.Signbit(got) {
		t.Fatalf("expected +0.0, got %v", got)
	}
}
