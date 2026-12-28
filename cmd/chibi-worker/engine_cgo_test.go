//go:build cgo && !nochibi

package main

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestNativeChibiEngineLoadSynthesizeCloseReload(t *testing.T) {
	modelsDir := cmp.Or(os.Getenv("CHIBI_MODELS_DIR"), defaultModelsDir)
	ttsPath := filepath.Join(modelsDir, defaultTTSFile)
	yomiPath := filepath.Join(modelsDir, defaultYomiFile)
	wordsPath := filepath.Join(modelsDir, defaultWordsFile)
	if _, err := os.Stat(ttsPath); err != nil {
		t.Skipf("chibi models not present in %s: %v", modelsDir, err)
	}

	eng, err := openNativeEngine(ttsPath, yomiPath, wordsPath)
	if err != nil {
		t.Fatalf("openNativeEngine: %v", err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, tc := range []struct {
		voice string
		text  string
	}{
		{"mio", "本日は4分の1の確率で晴れです。"},
		{"yamato", "Chibi-TTSのテスト音声です。"},
	} {
		wg.Go(func() {
			var out bytes.Buffer
			if err := eng.SynthesizeStream(tc.voice, tc.text, 1.0, 0.0, 0.40, func(chunk []byte) error {
				out.Write(chunk)
				return nil
			}); err != nil {
				errs <- err
				return
			}
			if out.Len() == 0 {
				errs <- os.ErrInvalid
				return
			}
			validateChibiLE32Stream(t, out.Bytes())
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent chibi synthesis failed: %v", err)
	}

	if err := eng.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Reload and synthesize again to verify clean munmap -> mmap cycle.
	eng2, err := openNativeEngine(ttsPath, yomiPath, wordsPath)
	if err != nil {
		t.Fatalf("reload openNativeEngine: %v", err)
	}
	defer func() { _ = eng2.Close() }()

	var out bytes.Buffer
	if err := eng2.SynthesizeStream("mio", "再ロードの確認です。", 1.1, 1.0, 0.40, func(chunk []byte) error {
		out.Write(chunk)
		return nil
	}); err != nil || out.Len() == 0 {
		t.Fatalf("reload synthesis failed: len=%d err=%v", out.Len(), err)
	}
	validateChibiLE32Stream(t, out.Bytes())
}

func validateChibiLE32Stream(t *testing.T, raw []byte) {
	t.Helper()
	offset := 0
	frames := 0
	for offset < len(raw) {
		if offset+4 > len(raw) {
			t.Fatalf("truncated 4-byte length prefix at %d", offset)
		}
		pktLen := int(binary.LittleEndian.Uint32(raw[offset : offset+4]))
		offset += 4
		if pktLen <= 0 || pktLen > 4000 || offset+pktLen > len(raw) {
			t.Fatalf("invalid packet length %d at offset %d (total %d)", pktLen, offset, len(raw))
		}
		offset += pktLen
		frames++
	}
	if frames == 0 {
		t.Fatal("expected at least 1 Opus frame")
	}
}
