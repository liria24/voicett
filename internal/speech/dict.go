package speech

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/liria24/voicett/internal/store"
)

const (
	// MaxDictEntriesPerGuild caps per-guild dictionary entries to bound CPU cost per message.
	MaxDictEntriesPerGuild = 200
	// MaxGuildDictEntries is kept as an alias for PR #6 compatibility.
	MaxGuildDictEntries = MaxDictEntriesPerGuild
	// MaxDictPatternRunes caps pattern length (literal or RE2 regex).
	MaxDictPatternRunes = 128
	// MaxDictReplacementRunes caps replacement length.
	MaxDictReplacementRunes = 128
	// MaxDictResultRunes caps post-dictionary expanded text length before chunking.
	MaxDictResultRunes = 2000
	// MaxDictExpansionRunes is kept as an alias for PR #6 compatibility.
	MaxDictExpansionRunes = HardMaxChunkRunes * 10
	// maxCachedGuildDicts bounds DictCache heap residency across guild churn.
	maxCachedGuildDicts = 256
	// maxFallbackRegexCache caps the fallback compilation cache for uncompiled DictRules.
	maxFallbackRegexCache = 64
)

var (
	zeroWidthProbes = []string{"", "a", "aa", "a a", "あ", "1", "a\nb"}

	fallbackRegexCacheMu sync.RWMutex
	fallbackRegexCache   = make(map[string]*regexp.Regexp)
)

func hasZeroWidthMatch(re *regexp.Regexp) bool {
	if re == nil {
		return true
	}
	if re.MatchString("") {
		return true
	}
	for _, probe := range zeroWidthProbes[1:] {
		for _, loc := range re.FindAllStringIndex(probe, -1) {
			if loc[0] == loc[1] {
				return true
			}
		}
	}
	return false
}

func compileDictRegexCached(pattern string) *regexp.Regexp {
	fallbackRegexCacheMu.RLock()
	re, ok := fallbackRegexCache[pattern]
	fallbackRegexCacheMu.RUnlock()
	if ok {
		return re
	}
	compiled, err := regexp.Compile(pattern)
	if err != nil || hasZeroWidthMatch(compiled) {
		return nil
	}
	fallbackRegexCacheMu.Lock()
	if len(fallbackRegexCache) >= maxFallbackRegexCache {
		clear(fallbackRegexCache)
	}
	fallbackRegexCache[pattern] = compiled
	fallbackRegexCacheMu.Unlock()
	return compiled
}

// Sentinel errors for dictionary entry validation so callers can localize user-facing messages.
var (
	ErrInvalidRegex           = errors.New("invalid regex syntax")
	ErrDictPatternEmpty       = errors.New("dictionary pattern cannot be empty")
	ErrDictPatternTooLong     = errors.New("dictionary pattern exceeds max length")
	ErrDictReplacementTooLong = errors.New("dictionary replacement exceeds max length")
	ErrDictRegexEmptyMatch    = errors.New("dictionary regex must not match empty string")
)

// DictRule is a validated, precompiled guild dictionary replacement rule.
type DictRule struct {
	EntryID     int64
	Pattern     string
	Reading     string // Legacy PR #6 alias for Replacement.
	Replacement string
	IsRegex     bool
	Priority    int
	compiled    *regexp.Regexp
}

func validateAndCompilePattern(pattern string, isRegex bool) (*regexp.Regexp, error) {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return nil, fmt.Errorf("%w: 単語／パターンは空にできません", ErrDictPatternEmpty)
	}
	if utf8.RuneCountInString(pattern) > MaxDictPatternRunes {
		return nil, fmt.Errorf("%w: パターンは %d 文字以内で指定してください", ErrDictPatternTooLong, MaxDictPatternRunes)
	}
	if isRegex {
		re, err := regexp.Compile(pattern)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidRegex, err)
		}
		if hasZeroWidthMatch(re) {
			return nil, fmt.Errorf("%w: %w: 空文字に一致する正規表現は登録できません", ErrInvalidRegex, ErrDictRegexEmptyMatch)
		}
		return re, nil
	}
	return nil, nil
}

// ValidateDictPattern verifies that pattern is non-empty, within rune bounds,
// and (when isRegex is true) compiles cleanly with RE2 without matching empty strings.
func ValidateDictPattern(pattern string, isRegex bool) error {
	_, err := validateAndCompilePattern(pattern, isRegex)
	return err
}

// ValidateAndCompileDictEntry validates length constraints and compiles RE2 regexes
// via Go's standard regexp package (guaranteeing linear-time execution without ReDoS)
// while rejecting patterns that match empty strings.
func ValidateAndCompileDictEntry(entry store.DictEntry) (DictRule, error) {
	pattern := strings.TrimSpace(entry.Pattern)
	compiled, err := validateAndCompilePattern(pattern, entry.IsRegex)
	if err != nil {
		return DictRule{}, err
	}
	if utf8.RuneCountInString(entry.Replacement) > MaxDictReplacementRunes {
		return DictRule{}, fmt.Errorf("%w: 読み替え後の文字列は %d 文字以内で指定してください", ErrDictReplacementTooLong, MaxDictReplacementRunes)
	}

	return DictRule{
		EntryID:     entry.EntryID,
		Pattern:     pattern,
		Replacement: entry.Replacement,
		Reading:     entry.Replacement,
		IsRegex:     entry.IsRegex,
		Priority:    entry.Priority,
		compiled:    compiled,
	}, nil
}

func (r DictRule) effectiveReplacement() string {
	if r.Replacement != "" {
		return r.Replacement
	}
	return r.Reading
}

// ApplyDictRules applies rules sequentially in slice order (priority DESC, entry_id ASC),
// enforces MaxDictResultRunes during expansion, and normalizes whitespace.
func ApplyDictRules(text string, rules []DictRule) string {
	if text == "" || len(rules) == 0 {
		return text
	}
	out := text
	for _, r := range rules {
		if r.Pattern == "" {
			continue
		}
		rep := r.effectiveReplacement()
		var (
			next      string
			truncated bool
		)
		if r.IsRegex {
			re := r.compiled
			if re == nil {
				re = compileDictRegexCached(r.Pattern)
				if re == nil {
					continue
				}
			}
			next, truncated = replaceAllRegexBounded(out, re, rep, MaxDictResultRunes)
		} else {
			next, truncated = replaceAllLiteralBounded(out, r.Pattern, rep, MaxDictResultRunes)
		}
		out = next
		if truncated {
			break
		}
		if len(out) > MaxDictResultRunes && utf8.RuneCountInString(out) > MaxDictResultRunes {
			out = truncateRunes(out, MaxDictResultRunes)
			break
		}
	}
	return collapseWhitespace(out)
}

func writeRunesBounded(b *strings.Builder, s string, written, maxRunes int) (int, bool) {
	if s == "" {
		return written, written >= maxRunes
	}
	remaining := maxRunes - written
	if remaining <= 0 {
		return written, true
	}
	if len(s) <= remaining {
		b.WriteString(s)
		return written + utf8.RuneCountInString(s), false
	}
	count := 0
	for i, r := range s {
		if count >= remaining {
			b.WriteString(s[:i])
			return maxRunes, true
		}
		_ = r
		count++
	}
	b.WriteString(s)
	return written + count, false
}

func replaceAllLiteralBounded(s, old, repl string, maxRunes int) (string, bool) {
	if old == "" || s == "" {
		return s, false
	}
	first := strings.Index(s, old)
	if first < 0 {
		return s, false
	}
	var b strings.Builder
	b.Grow(min(len(s), maxRunes*4))
	written := 0
	pos := 0
	for {
		idx := first
		if pos > 0 {
			idx = strings.Index(s[pos:], old)
		}
		if idx < 0 {
			var truncated bool
			written, truncated = writeRunesBounded(&b, s[pos:], written, maxRunes)
			return b.String(), truncated
		}
		var truncated bool
		written, truncated = writeRunesBounded(&b, s[pos:pos+idx], written, maxRunes)
		if truncated {
			return b.String(), true
		}
		written, truncated = writeRunesBounded(&b, repl, written, maxRunes)
		if truncated {
			return b.String(), true
		}
		pos += idx + len(old)
	}
}

func writeBytesBounded(b *strings.Builder, s []byte, written, maxRunes int) (int, bool) {
	if len(s) == 0 {
		return written, written >= maxRunes
	}
	remaining := maxRunes - written
	if remaining <= 0 {
		return written, true
	}
	if len(s) <= remaining {
		b.Write(s)
		return written + utf8.RuneCount(s), false
	}
	count := 0
	for i := 0; i < len(s); {
		if count >= remaining {
			b.Write(s[:i])
			return maxRunes, true
		}
		_, size := utf8.DecodeRune(s[i:])
		i += size
		count++
	}
	b.Write(s)
	return written + count, false
}

func mayUseStartAnchor(pattern string) bool {
	return strings.ContainsAny(pattern, "^") ||
		strings.Contains(pattern, `\A`) ||
		strings.Contains(pattern, `\b`) ||
		strings.Contains(pattern, `\B`)
}

func replaceAllRegexBounded(s string, re *regexp.Regexp, repl string, maxRunes int) (string, bool) {
	if s == "" {
		return s, false
	}
	if repl == "" {
		return re.ReplaceAllString(s, ""), false
	}

	// Fast path when pattern has no start/word-boundary anchors: stream match-by-match
	// to avoid upfront 2001-slice allocation and handle >maxRunes matches cleanly.
	if !mayUseStartAnchor(re.String()) {
		loc := re.FindStringSubmatchIndex(s)
		if loc == nil {
			return s, false
		}
		var b strings.Builder
		b.Grow(min(len(s), maxRunes*4))
		var expandBuf []byte
		written := 0
		pos := 0
		for loc != nil {
			sub := s[pos:]
			var truncated bool
			written, truncated = writeRunesBounded(&b, sub[:loc[0]], written, maxRunes)
			if truncated {
				return b.String(), true
			}
			expandBuf = re.ExpandString(expandBuf[:0], repl, sub, loc)
			written, truncated = writeBytesBounded(&b, expandBuf, written, maxRunes)
			if truncated {
				return b.String(), true
			}
			advance := loc[1]
			if advance == 0 {
				// Defensive guard against zero-width matches: advance by one rune.
				if pos >= len(s) {
					break
				}
				_, size := utf8.DecodeRuneInString(s[pos:])
				written, truncated = writeRunesBounded(&b, s[pos:pos+size], written, maxRunes)
				if truncated {
					return b.String(), true
				}
				pos += size
			} else {
				pos += advance
			}
			if pos >= len(s) {
				break
			}
			loc = re.FindStringSubmatchIndex(s[pos:])
		}
		if pos < len(s) {
			_, truncated := writeRunesBounded(&b, s[pos:], written, maxRunes)
			return b.String(), truncated
		}
		return b.String(), false
	}

	// Anchored pattern path: compute tight match bound when replacement has fixed non-empty length,
	// or scan all matches when backreferences may expand to empty strings so tail matches are not skipped.
	matchLimit := -1
	if !strings.ContainsRune(repl, '$') {
		replRunes := utf8.RuneCountInString(repl)
		if replRunes > 0 {
			matchLimit = (maxRunes+replRunes-1)/replRunes + 1
		}
	}
	matches := re.FindAllStringSubmatchIndex(s, matchLimit)
	if len(matches) == 0 {
		return s, false
	}
	var b strings.Builder
	b.Grow(min(len(s), maxRunes*4))
	var expandBuf []byte
	written := 0
	pos := 0
	for _, loc := range matches {
		var truncated bool
		written, truncated = writeRunesBounded(&b, s[pos:loc[0]], written, maxRunes)
		if truncated {
			return b.String(), true
		}
		expandBuf = re.ExpandString(expandBuf[:0], repl, s, loc)
		written, truncated = writeBytesBounded(&b, expandBuf, written, maxRunes)
		if truncated {
			return b.String(), true
		}
		pos = loc[1]
	}
	_, truncated := writeRunesBounded(&b, s[pos:], written, maxRunes)
	return b.String(), truncated
}

// ApplyDictionary applies literal rules (longest-first) and regex rules to text (PR #6 compatibility).
func ApplyDictionary(text string, rules []DictRule) string {
	if text == "" || len(rules) == 0 {
		return text
	}
	var literals []DictRule
	var regexes []DictRule
	for _, r := range rules {
		if r.Pattern == "" {
			continue
		}
		if r.IsRegex {
			regexes = append(regexes, r)
		} else {
			literals = append(literals, r)
		}
	}
	slices.SortFunc(literals, func(a, b DictRule) int {
		if la, lb := utf8.RuneCountInString(a.Pattern), utf8.RuneCountInString(b.Pattern); la != lb {
			return cmp.Compare(lb, la)
		}
		return cmp.Compare(a.Pattern, b.Pattern)
	})

	ordered := append(literals, regexes...)
	return ApplyDictRules(text, ordered)
}

func truncateRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	var b strings.Builder
	count := 0
	for _, r := range s {
		if count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return b.String()
}

// CachedDictEntry holds a stored dictionary entry alongside pre-lowercased autocomplete search keys.
type CachedDictEntry struct {
	Entry            store.DictEntry
	PatternLower     string
	ReplacementLower string
	IDTag            string
}

type dictCacheEntry struct {
	rules    []DictRule
	entries  []CachedDictEntry
	lastUsed atomic.Int64
}

// DictCache caches compiled per-guild DictRules and pre-indexed autocomplete entries in memory
// with a bounded LRU cap and invalidation on edits/guild leave.
type DictCache struct {
	store  store.ConfigStore
	logger *slog.Logger
	maxCap int

	mu      sync.RWMutex
	version atomic.Uint64
	rules   map[string]*dictCacheEntry
}

// NewDictCache creates a DictCache backed by st.
func NewDictCache(st store.ConfigStore, logger *slog.Logger) *DictCache {
	if logger == nil {
		logger = slog.Default()
	}
	return &DictCache{
		store:  st,
		logger: logger.With(slog.String("component", "speech-dict")),
		maxCap: maxCachedGuildDicts,
		rules:  make(map[string]*dictCacheEntry),
	}
}

func (c *DictCache) loadAndCache(ctx context.Context, guildID string) (*dictCacheEntry, error) {
	c.mu.RLock()
	cached, ok := c.rules[guildID]
	c.mu.RUnlock()
	if ok {
		cached.lastUsed.Store(time.Now().UnixNano())
		return cached, nil
	}

	loadVer := c.version.Load()
	entries, err := c.store.ListDictEntries(ctx, guildID)
	if err != nil {
		return nil, err
	}
	compiled := make([]DictRule, 0, len(entries))
	indexed := make([]CachedDictEntry, 0, len(entries))
	for _, e := range entries {
		indexed = append(indexed, CachedDictEntry{
			Entry:            e,
			PatternLower:     strings.ToLower(e.Pattern),
			ReplacementLower: strings.ToLower(e.Replacement),
			IDTag:            "#" + strconv.FormatInt(e.EntryID, 10),
		})
		rule, rErr := ValidateAndCompileDictEntry(e)
		if rErr != nil {
			c.logger.Warn("skipping invalid dict entry",
				slog.String("guild_id", guildID),
				slog.Int64("entry_id", e.EntryID),
				slog.Any("err", rErr),
			)
			continue
		}
		compiled = append(compiled, rule)
	}

	item := &dictCacheEntry{
		rules:   compiled,
		entries: indexed,
	}
	item.lastUsed.Store(time.Now().UnixNano())

	c.mu.Lock()
	if c.version.Load() == loadVer {
		if _, exists := c.rules[guildID]; !exists && c.maxCap > 0 && len(c.rules) >= c.maxCap {
			c.evictOldestLocked()
		}
		c.rules[guildID] = item
	}
	c.mu.Unlock()
	return item, nil
}

func (c *DictCache) evictOldestLocked() {
	var oldestKey string
	var oldestAt int64
	for k, v := range c.rules {
		ts := v.lastUsed.Load()
		if oldestKey == "" || ts < oldestAt {
			oldestKey = k
			oldestAt = ts
		}
	}
	if oldestKey != "" {
		delete(c.rules, oldestKey)
	}
}

// Get returns compiled rules for guildID ordered by priority DESC, entry_id ASC.
func (c *DictCache) Get(ctx context.Context, guildID string) []DictRule {
	if c == nil || c.store == nil || guildID == "" {
		return nil
	}
	item, err := c.loadAndCache(ctx, guildID)
	if err != nil {
		c.logger.Warn("failed to load guild dictionary", slog.String("guild_id", guildID), slog.Any("err", err))
		return nil
	}
	return item.rules
}

// GetEntries returns cached dictionary entries with pre-lowercased search keys for autocomplete.
func (c *DictCache) GetEntries(ctx context.Context, guildID string) ([]CachedDictEntry, error) {
	if c == nil || c.store == nil || guildID == "" {
		return nil, nil
	}
	item, err := c.loadAndCache(ctx, guildID)
	if err != nil {
		return nil, err
	}
	return item.entries, nil
}

// Invalidate drops cached compiled rules for guildID so the next message reloads from SQLite.
func (c *DictCache) Invalidate(guildID string) {
	if c == nil {
		return
	}
	c.version.Add(1)
	c.mu.Lock()
	delete(c.rules, guildID)
	c.mu.Unlock()
}
