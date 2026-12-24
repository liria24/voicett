package pagecache

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEvictHelpersSafeAcrossEdgeCases(t *testing.T) {
	dir := t.TempDir()

	regular := filepath.Join(dir, "model.vvm")
	if err := os.WriteFile(regular, []byte("voice-model-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty.vvm")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	hidden := filepath.Join(dir, ".hidden.vvm")
	if err := os.WriteFile(hidden, []byte("hidden"), 0o600); err != nil {
		t.Fatal(err)
	}
	partial := filepath.Join(dir, "downloading.vvm.part")
	if err := os.WriteFile(partial, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	tempFile := filepath.Join(dir, "staging.tmp")
	if err := os.WriteFile(tempFile, []byte("temp"), 0o600); err != nil {
		t.Fatal(err)
	}
	subDir := filepath.Join(dir, "nested")
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	nestedVoice := filepath.Join(subDir, "VOICE.HTSVOICE")
	if err := os.WriteFile(nestedVoice, []byte("hts-voice"), 0o600); err != nil {
		t.Fatal(err)
	}

	// All eviction calls must be safe on missing files, directories, empty files,
	// temporary/hidden files, and regular files (with and without syncFirst).
	EvictFile("", false)
	EvictFile("   ", true)
	EvictFile(filepath.Join(dir, "does-not-exist"), false)
	EvictFile(dir, false)
	EvictFile(empty, false)
	EvictFile(hidden, false)
	EvictFile(partial, true)
	EvictFile(tempFile, false)
	EvictFile(regular, false)
	EvictFile(regular, true)

	EvictFiles([]string{"", " ", regular, empty, filepath.Join(dir, "missing")}, false)
	EvictDir("", nil, false)
	EvictDir(filepath.Join(dir, "missing-dir"), []string{".vvm"}, false)
	EvictDir(dir, []string{".vvm", ".htsvoice"}, true)
	EvictDir(dir, nil, false)

	EvictGlob("", filepath.Join(dir, "*.vvm"), "[invalid-glob")
}
