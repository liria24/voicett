package speech

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// DefaultLivestreamMaxChunkRunes keeps livestream TTS utterances concise and responsive.
	DefaultLivestreamMaxChunkRunes = 60
	// DefaultLivestreamMaxMessageChunks caps chunks per livestream chat message.
	DefaultLivestreamMaxMessageChunks = 2
)

// TextSpan marks a half-open UTF-8 byte interval [Start, End) in raw chat text (e.g. Twitch/YouTube emotes).
type TextSpan struct {
	Start int
	End   int
}

// LivestreamSanitizeOptions configures livestream chat text normalization prior to TTS synthesis.
// Callers should start from DefaultLivestreamSanitizeOptions() so URLPolicy defaults to URLPolicyStrip.
type LivestreamSanitizeOptions struct {
	// URLPolicy controls URL handling. DefaultLivestreamSanitizeOptions sets URLPolicyStrip so
	// URL-only spam (including schemeless/IDN domains matched by PR #80's IANA TLD scanner)
	// becomes empty and incurs zero TTS CPU.
	URLPolicy URLPolicy
	// EmoteSpans carries platform-supplied emote/stamp byte spans to remove in O(N) time.
	EmoteSpans []TextSpan
	// DropBotCommands drops messages starting with '!' followed by a non-space command token (e.g. "!dice").
	DropBotCommands bool
	// StripMentions removes leading/inline @handle tokens (e.g. "@streamer").
	StripMentions bool
	// FoldLivestreamRuns collapses common livestream reaction runs ("草草草..." -> "草草",
	// "8888..." -> "888", "wwww..." -> "www", "〜〜〜〜..." -> "〜〜", "ーーーー..." -> "ーー").
	FoldLivestreamRuns bool
}

// DefaultLivestreamSanitizeOptions returns the standard livestream normalization policy.
func DefaultLivestreamSanitizeOptions() LivestreamSanitizeOptions {
	return LivestreamSanitizeOptions{
		URLPolicy:          URLPolicyStrip,
		DropBotCommands:    true,
		StripMentions:      true,
		FoldLivestreamRuns: true,
	}
}

func sanitizeLivestreamBase(raw string, opts LivestreamSanitizeOptions) string {
	s := raw
	if strings.IndexByte(s, placeholderSentinel) >= 0 {
		s = strings.ReplaceAll(s, string(placeholderSentinel), "")
	}
	if len(opts.EmoteSpans) > 0 {
		s = stripTextSpans(s, opts.EmoteSpans)
	}
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	if opts.DropBotCommands && isBotCommandMessage(trimmed) {
		return ""
	}
	s = trimmed
	if opts.StripMentions && strings.IndexByte(s, '@') >= 0 {
		s = stripAtMentions(s)
	}
	s = replaceURLs(s)
	s = stripEmojiAndSymbols(s)
	s = expandAndCollapsePlaceholdersWithPolicy(s, opts.URLPolicy)
	return s
}

// SanitizeLivestreamText cleans untrusted livestream chat text (Twitch / YouTube) into spoken text
// by reusing PR #80's replaceURLs + sentinel expander and stripEmojiAndSymbols without duplicate regexes.
func SanitizeLivestreamText(raw string, opts LivestreamSanitizeOptions) string {
	s := sanitizeLivestreamBase(raw, opts)
	if s == "" {
		return ""
	}
	if opts.FoldLivestreamRuns {
		s = foldLivestreamRuns(s)
	}
	if !hasPronounceableRune(s) {
		return ""
	}
	return s
}

// ChunkLivestreamTextWithRules sanitizes livestream chat text, applies dictionary rules before
// run folding (so user regex rules such as "8{4,}" match raw reaction runs), splits into bounded
// chunks, and caps to maxChunks (default DefaultLivestreamMaxMessageChunks).
func ChunkLivestreamTextWithRules(
	raw string,
	rules []DictRule,
	maxRunes int,
	maxChunks int,
	opts LivestreamSanitizeOptions,
) []string {
	cleaned := sanitizeLivestreamBase(raw, opts)
	if cleaned == "" {
		return nil
	}
	if len(rules) > 0 {
		cleaned = ApplyDictRules(cleaned, rules)
		if cleaned == "" {
			return nil
		}
	}
	if opts.FoldLivestreamRuns {
		cleaned = foldLivestreamRuns(cleaned)
	}
	if !hasPronounceableRune(cleaned) {
		return nil
	}
	if maxRunes <= 0 {
		maxRunes = DefaultLivestreamMaxChunkRunes
	}
	if maxChunks <= 0 {
		maxChunks = DefaultLivestreamMaxMessageChunks
	}
	chunks := chunkSanitizedText(cleaned, maxRunes)
	if len(chunks) == 0 {
		return nil
	}
	return CapMessageChunks(chunks, maxChunks)
}

func stripTextSpans(s string, spans []TextSpan) string {
	if len(s) == 0 || len(spans) == 0 {
		return s
	}
	valid := make([]TextSpan, 0, len(spans))
	for _, sp := range spans {
		start := max(0, min(sp.Start, len(s)))
		end := max(0, min(sp.End, len(s)))
		if start >= end {
			continue
		}
		// Align to valid UTF-8 rune boundaries so malformed offsets never split multi-byte runes.
		for start > 0 && !utf8.RuneStart(s[start]) {
			start--
		}
		for end < len(s) && !utf8.RuneStart(s[end]) {
			end++
		}
		if start < end {
			valid = append(valid, TextSpan{Start: start, End: end})
		}
	}
	if len(valid) == 0 {
		return s
	}
	slices.SortFunc(valid, func(a, b TextSpan) int {
		if a.Start != b.Start {
			return a.Start - b.Start
		}
		return a.End - b.End
	})
	var b strings.Builder
	b.Grow(len(s))
	pos := 0
	for _, sp := range valid {
		if sp.Start > pos {
			b.WriteString(s[pos:sp.Start])
			b.WriteByte(' ')
		}
		if sp.End > pos {
			pos = sp.End
		}
	}
	if pos < len(s) {
		b.WriteString(s[pos:])
	}
	return b.String()
}

func isBotCommandMessage(trimmed string) bool {
	if len(trimmed) < 2 || trimmed[0] != '!' {
		return false
	}
	r, _ := utf8.DecodeRuneInString(trimmed[1:])
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func stripAtMentions(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	i := 0
	changed := false
	for i < len(s) {
		if s[i] == '@' && (i == 0 || isMentionBoundary(s, i)) {
			j := i + 1
			for j < len(s) && isHandleByte(s[j]) {
				j++
			}
			if j > i+1 {
				// Leave email-like tokens untouched (boundary check already excludes alphanumeric prefix).
				if !changed {
					b.WriteString(s[:i])
					changed = true
				}
				b.WriteByte(' ')
				i = j
				continue
			}
		}
		if changed {
			b.WriteByte(s[i])
		}
		i++
	}
	if !changed {
		return s
	}
	return b.String()
}

func isMentionBoundary(s string, atIdx int) bool {
	r, _ := utf8.DecodeLastRuneInString(s[:atIdx])
	return unicode.IsSpace(r) || r == '(' || r == '（' || r == '[' || r == '「' || r == ',' || r == '、'
}

func isHandleByte(b byte) bool {
	return isASCIIAlphaNumByte(b) || b == '_' || b == '-' || b == '.'
}

// foldLivestreamRuns collapses common high-frequency livestream reaction runs so spoken TTS stays natural
// and cache keys converge across length variants.
func foldLivestreamRuns(s string) string {
	var (
		b         strings.Builder
		allocated bool
		prev      rune
		runLen    int
	)
	for i, r := range s {
		maxRun := 0
		switch r {
		case '草':
			maxRun = 2
		case '8', '８':
			maxRun = 3
		case 'w', 'W', 'ｗ', 'Ｗ':
			maxRun = 3
		case '〜', '~', 'ー':
			maxRun = 2
		}
		same := r == prev
		if !same && maxRun > 0 {
			same = canonicalRunClass(r) != 0 && canonicalRunClass(r) == canonicalRunClass(prev)
		}
		if same {
			runLen++
			if maxRun > 0 && runLen > maxRun {
				if !allocated {
					b.Grow(len(s))
					b.WriteString(s[:i])
					allocated = true
				}
				continue
			}
		} else {
			prev = r
			runLen = 1
		}
		if allocated {
			b.WriteRune(r)
		}
	}
	if !allocated {
		return s
	}
	return b.String()
}

func canonicalRunClass(r rune) rune {
	switch r {
	case 'w', 'W', 'ｗ', 'Ｗ':
		return 'w'
	case '8', '８':
		return '8'
	case '〜', '~':
		return '〜'
	case 'ー':
		return 'ー'
	case '草':
		return '草'
	default:
		return 0
	}
}
