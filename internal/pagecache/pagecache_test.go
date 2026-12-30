//go:build linux

package pagecache

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

func TestEvictHelpersFilteringAndSyncFirst(t *testing.T) {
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
	otherFile := filepath.Join(subDir, "readme.txt")
	if err := os.WriteFile(otherFile, []byte("notes"), 0o600); err != nil {
		t.Fatal(err)
	}

	type call struct {
		path      string
		syncFirst bool
	}
	var calls []call
	orig := evictFD
	evictFD = func(fd int, syncFirst bool) {
		resolved, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
		if err != nil {
			t.Errorf("readlink fd %d: %v", fd, err)
			return
		}
		calls = append(calls, call{path: resolved, syncFirst: syncFirst})
	}
	defer func() { evictFD = orig }()

	// Ignored inputs must not trigger fadvise.
	EvictFile("", false)
	EvictFile("   ", true)
	EvictFile(filepath.Join(dir, "does-not-exist"), false)
	EvictFile(dir, false)
	EvictFile(empty, false)
	EvictFile(hidden, false)
	EvictFile(partial, true)
	EvictFile(tempFile, false)
	if len(calls) != 0 {
		t.Fatalf("expected 0 evict calls for ignored inputs, got %+v", calls)
	}

	// Regular file preserves syncFirst flag.
	EvictFile(regular, false)
	EvictFile(regular, true)
	if len(calls) != 2 || calls[0] != (call{regular, false}) || calls[1] != (call{regular, true}) {
		t.Fatalf("unexpected EvictFile calls: %+v", calls)
	}

	// EvictFiles filters blanks/missing/empty and cleans paths.
	calls = nil
	EvictFiles([]string{"", " ", regular, empty, filepath.Join(dir, "missing")}, false)
	if len(calls) != 1 || calls[0] != (call{regular, false}) {
		t.Fatalf("unexpected EvictFiles calls: %+v", calls)
	}

	// EvictDir matches extensions case-insensitively and skips hidden/.part/.tmp/empty.
	calls = nil
	EvictDir(dir, []string{".vvm", ".htsvoice"}, true)
	gotPaths := make([]string, len(calls))
	for i, c := range calls {
		if !c.syncFirst {
			t.Fatalf("expected syncFirst=true on EvictDir call %+v", c)
		}
		gotPaths[i] = c.path
	}
	slices.Sort(gotPaths)
	wantPaths := []string{regular, nestedVoice}
	slices.Sort(wantPaths)
	if !slices.Equal(gotPaths, wantPaths) {
		t.Fatalf("EvictDir filtered paths = %v, want %v", gotPaths, wantPaths)
	}

	// EvictGlob expands valid patterns and ignores invalid patterns.
	calls = nil
	EvictGlob("", filepath.Join(dir, "*.vvm"), "[invalid-glob")
	if len(calls) != 1 || calls[0] != (call{regular, false}) {
		t.Fatalf("unexpected EvictGlob calls: %+v", calls)
	}
}

func countResidentPages(t *testing.T, path string) (resident int, total int) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer func() { _ = f.Close() }()

	fi, err := f.Stat()
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	size := int(fi.Size())
	data, err := unix.Mmap(int(f.Fd()), 0, size, unix.PROT_READ, unix.MAP_SHARED)
	if err != nil {
		t.Fatalf("mmap %s: %v", path, err)
	}
	defer func() { _ = unix.Munmap(data) }()

	pageSize := os.Getpagesize()
	numPages := (size + pageSize - 1) / pageSize
	vec := make([]byte, numPages)
	_, _, errno := unix.Syscall(
		unix.SYS_MINCORE,
		uintptr(unsafe.Pointer(&data[0])),
		uintptr(size),
		uintptr(unsafe.Pointer(&vec[0])),
	)
	if errno != 0 {
		t.Fatalf("mincore(%s): %v", path, errno)
	}
	for _, b := range vec {
		if b&1 != 0 {
			resident++
		}
	}
	return resident, numPages
}

func TestEvictFileDropsResidentPagesLinux(t *testing.T) {
	dir := t.TempDir()
	var statfs unix.Statfs_t
	if err := unix.Statfs(dir, &statfs); err == nil && statfs.Type == unix.TMPFS_MAGIC {
		t.Skip("POSIX_FADV_DONTNEED cannot evict tmpfs-backed pages")
	}

	const fileSize = 256 * 1024
	path := filepath.Join(dir, "resident.bin")
	payload := make([]byte, fileSize)
	for i := range payload {
		payload[i] = byte(i*31 + 7)
	}
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	// Read the file to populate clean page-cache pages.
	if _, err := os.ReadFile(path); err != nil {
		t.Fatal(err)
	}
	before, total := countResidentPages(t, path)
	if before == 0 {
		t.Fatalf("expected pages resident in page cache after ReadFile, got 0/%d", total)
	}

	// EvictFile with syncFirst=true must drop resident pages from the kernel page cache.
	EvictFile(path, true)

	after, _ := countResidentPages(t, path)
	if after >= before {
		t.Fatalf("expected EvictFile to drop resident page-cache pages, got before=%d after=%d total=%d", before, after, total)
	}
}
