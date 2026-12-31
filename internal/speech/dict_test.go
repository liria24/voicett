package speech

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/liria24/voicett/internal/store"
)

type blockingDictStore struct {
	store.ConfigStore
	mu          sync.Mutex
	entries     []store.DictEntry
	listCalls   atomic.Int32
	onListStart func(call int)
	listErr     error
}

func (s *blockingDictStore) ListDictEntries(_ context.Context, _ string) ([]store.DictEntry, error) {
	n := int(s.listCalls.Add(1))
	s.mu.Lock()
	listErr := s.listErr
	out := make([]store.DictEntry, len(s.entries))
	copy(out, s.entries)
	s.mu.Unlock()
	if s.onListStart != nil {
		s.onListStart(n)
	}
	if listErr != nil {
		return nil, listErr
	}
	return out, nil
}

func TestValidateDictPatternAnchoredAndBounds(t *testing.T) {
	t.Parallel()

	rejectCases := []struct {
		name    string
		pattern string
		isRegex bool
		wantErr error
	}{
		{"empty", "   ", false, ErrDictPatternEmpty},
		{"too_long", string(make([]rune, MaxDictPatternRunes+1)), false, ErrDictPatternTooLong},
		{"invalid_regex", "[unclosed", true, ErrInvalidRegex},
		{"empty_match_star", "a*", true, ErrDictRegexEmptyMatch},
		{"anchor_start", "^", true, ErrDictRegexEmptyMatch},
		{"anchor_end", "$", true, ErrDictRegexEmptyMatch},
		{"word_boundary", `\b`, true, ErrDictRegexEmptyMatch},
		{"alternation_empty", "foo|", true, ErrDictRegexEmptyMatch},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pat := tc.pattern
			if tc.name == "too_long" {
				r := make([]rune, MaxDictPatternRunes+1)
				for i := range r {
					r[i] = 'あ'
				}
				pat = string(r)
			}
			err := ValidateDictPattern(pat, tc.isRegex)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("ValidateDictPattern(%q, %v) = %v, want %v", pat, tc.isRegex, err, tc.wantErr)
			}
		})
	}

	// Anchored non-empty regex is valid.
	if err := ValidateDictPattern(`^草+$`, true); err != nil {
		t.Fatalf("expected anchored non-empty regex valid, got %v", err)
	}

	// Replacement length bound.
	longRepl := make([]rune, MaxDictReplacementRunes+1)
	for i := range longRepl {
		longRepl[i] = 'い'
	}
	if _, err := ValidateAndCompileDictEntry(store.DictEntry{
		Pattern:     "ok",
		Replacement: string(longRepl),
	}); !errors.Is(err, ErrDictReplacementTooLong) {
		t.Fatalf("expected ErrDictReplacementTooLong, got %v", err)
	}
}

func TestDictCacheInvalidateVersionGuardAndLRU(t *testing.T) {
	t.Parallel()

	startedFirst := make(chan struct{})
	releaseFirst := make(chan struct{})
	st := &blockingDictStore{
		entries: []store.DictEntry{
			{EntryID: 1, GuildID: "g1", Pattern: "old", Replacement: "オールド"},
			{EntryID: 2, GuildID: "g1", Pattern: "[bad-regex", Replacement: "skip", IsRegex: true},
		},
		onListStart: func(call int) {
			if call == 1 {
				close(startedFirst)
				<-releaseFirst
			}
		},
	}

	cache := NewDictCache(st, nil)
	cache.maxCap = 2

	// Start load #1, then invalidate while load #1 is still in flight against SQLite.
	firstDone := make(chan []DictRule, 1)
	go func() {
		firstDone <- cache.Get(context.Background(), "g1")
	}()
	<-startedFirst

	st.mu.Lock()
	st.entries = []store.DictEntry{
		{EntryID: 3, GuildID: "g1", Pattern: "new", Replacement: "ニュー"},
	}
	st.mu.Unlock()
	cache.Invalidate("g1")
	close(releaseFirst)

	gotFirst := <-firstDone
	if len(gotFirst) != 1 || gotFirst[0].Pattern != "old" {
		t.Fatalf("first in-flight load returned %+v", gotFirst)
	}
	// Because version advanced during load #1, stale entry must NOT have been cached.
	gotSecond := cache.Get(context.Background(), "g1")
	if len(gotSecond) != 1 || gotSecond[0].Pattern != "new" {
		t.Fatalf("post-invalidation reload returned %+v, want [new]", gotSecond)
	}
	if st.listCalls.Load() != 2 {
		t.Fatalf("expected 2 store loads after mid-flight invalidation, got %d", st.listCalls.Load())
	}

	// GetEntries hits cache without a 3rd DB call and populates lowercase autocomplete keys.
	entries, err := cache.GetEntries(context.Background(), "g1")
	if err != nil || len(entries) != 1 || entries[0].IDTag != "#3" || entries[0].PatternLower != "new" {
		t.Fatalf("GetEntries = (%+v, %v)", entries, err)
	}
	if st.listCalls.Load() != 2 {
		t.Fatalf("GetEntries should have hit cache, got %d store calls", st.listCalls.Load())
	}

	// Monotonic LRU eviction with maxCap=2: load g2, touch g1, load g3 -> g2 is evicted, g1 stays cached.
	_ = cache.Get(context.Background(), "g2")
	_ = cache.Get(context.Background(), "g1")
	_ = cache.Get(context.Background(), "g3")

	cache.mu.RLock()
	_, hasG1 := cache.rules["g1"]
	_, hasG2 := cache.rules["g2"]
	_, hasG3 := cache.rules["g3"]
	cache.mu.RUnlock()
	if !hasG1 || hasG2 || !hasG3 {
		t.Fatalf("expected g2 evicted and g1/g3 retained, got g1=%v g2=%v g3=%v", hasG1, hasG2, hasG3)
	}

	// Store error returns nil from Get and error from GetEntries.
	st.mu.Lock()
	st.listErr = errors.New("sqlite busy")
	st.mu.Unlock()
	if rules := cache.Get(context.Background(), "g4"); rules != nil {
		t.Fatalf("expected nil rules on store error, got %+v", rules)
	}
	if _, err := cache.GetEntries(context.Background(), "g4"); err == nil {
		t.Fatal("expected error from GetEntries on store error")
	}

	// Nil/empty guards.
	var nilCache *DictCache
	nilCache.Invalidate("g1")
	if nilCache.Get(context.Background(), "g1") != nil {
		t.Fatal("nil DictCache.Get should return nil")
	}
	if got := ApplyDictRules("abc", []DictRule{{Pattern: ".*", IsRegex: true, Replacement: "x"}}); got != "abc" || !utf8.ValidString(got) {
		t.Fatalf("zero-width fallback regex should be skipped cleanly, got %q", got)
	}
}

func TestDictZeroWidthRegexAndTrimSpaceConsistency(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{`\b`, `a|\b`, `\B`, `^`, `$`, `(?m)^`, `a*`} {
		if err := ValidateDictPattern(bad, true); !errors.Is(err, ErrInvalidRegex) {
			t.Fatalf("ValidateDictPattern(%q, true) = %v, want ErrInvalidRegex", bad, err)
		}
	}
	// TrimSpace alignment: 128 chars surrounded by spaces must pass both ValidateDictPattern and ValidateAndCompileDictEntry.
	padded := "  " + strings.Repeat("あ", MaxDictPatternRunes) + "  "
	if err := ValidateDictPattern(padded, false); err != nil {
		t.Fatalf("expected ValidateDictPattern to trim before length check, got %v", err)
	}
	rule, err := ValidateAndCompileDictEntry(store.DictEntry{Pattern: padded, Replacement: "よみ"})
	if err != nil || rule.Pattern != strings.Repeat("あ", MaxDictPatternRunes) {
		t.Fatalf("ValidateAndCompileDictEntry mismatch: rule=%+v err=%v", rule, err)
	}

	// PIPE-15 & PIPE-20: >2001 matches with optional empty capture group must still replace tail cleanly.
	longInput := strings.Repeat("x", MaxDictResultRunes+50) + "Y"
	reRule, err := ValidateAndCompileDictEntry(store.DictEntry{Pattern: `(Y)|x`, Replacement: `$1`, IsRegex: true})
	if err != nil {
		t.Fatalf("compile optional capture rule: %v", err)
	}
	if got := ApplyDictRules(longInput, []DictRule{reRule}); got != "Y" {
		t.Fatalf("expected >2001 empty-capture matches to still replace tail to 'Y', got %q (len=%d)", got, len(got))
	}
}

func TestDictCacheBoundedLRU(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close(context.Background()) }()

	cache := NewDictCache(st, nil)
	cache.maxCap = 3
	for _, gid := range []string{"g1", "g2", "g3", "g4"} {
		if _, err := cache.GetEntries(ctx, gid); err != nil {
			t.Fatal(err)
		}
	}
	cache.mu.RLock()
	n := len(cache.rules)
	_, hasOldest := cache.rules["g1"]
	cache.mu.RUnlock()
	if n != 3 || hasOldest {
		t.Fatalf("expected DictCache bounded to maxCap=3 with oldest 'g1' evicted, len=%d hasG1=%v", n, hasOldest)
	}
}
