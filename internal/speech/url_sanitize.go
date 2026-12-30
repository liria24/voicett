package speech

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// placeholderSentinel is an internal non-printable marker (ASCII Record Separator)
	// stripped from raw input up front so literal user text cannot collide with or spoof placeholders.
	placeholderSentinel     = '\x1e'
	placeholderURLToken     = "\x1eU"
	placeholderCodeToken    = "\x1eC"
	placeholderSpoilerToken = "\x1eS"

	maxMarkdownLinkLabelBytes = 512
	maxMarkdownLinkURLBytes   = 2048
	maxMarkdownLinkParenDepth = 8
)

func toLowerASCII(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func isASCIIHostChar(b byte) bool {
	return isASCIIAlphaNumByte(b) || b == '-'
}

func isUserinfoByte(b byte) bool {
	if isASCIIAlphaNumByte(b) {
		return true
	}
	switch b {
	case '-', '.', '_', '~', ':', '%', '!', '$', '&', '\'', '*', '+', '=':
		return true
	default:
		return false
	}
}

func isEmailLocalPartByte(b byte) bool {
	if isASCIIAlphaNumByte(b) {
		return true
	}
	switch b {
	case '.', '!', '#', '$', '%', '&', '\'', '*', '+', '-', '/', '=', '?', '^', '_', '`', '{', '|', '}', '~':
		return true
	default:
		return false
	}
}

func binarySearchPacked(tbl string, key []byte) bool {
	n := len(key)
	if n == 0 || len(tbl) == 0 {
		return false
	}
	lo, hi := 0, len(tbl)/n
	for lo < hi {
		mid := lo + (hi-lo)/2
		off := mid * n
		cmp := 0
		for i := 0; i < n; i++ {
			if key[i] != tbl[off+i] {
				if key[i] < tbl[off+i] {
					cmp = -1
				} else {
					cmp = 1
				}
				break
			}
		}
		if cmp == 0 {
			return true
		}
		if cmp < 0 {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return false
}

// isIANAAsciiTLD reports whether s matches an official IANA ASCII TLD (case-insensitive, 0 alloc).
func isIANAAsciiTLD(s string) bool {
	n := len(s)
	if n < 2 || n > maxASCIITLDLen {
		return false
	}
	tbl := asciiTLDBucket(n)
	if tbl == "" {
		return false
	}
	var buf [maxASCIITLDLen]byte
	for i := 0; i < n; i++ {
		b := s[i]
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		} else if b < 'a' || b > 'z' {
			return false
		}
		buf[i] = b
	}
	return binarySearchPacked(tbl, buf[:n])
}

// isIANAPunycodeTLD reports whether s matches an official IANA IDN TLD in Punycode form (xn--..., 0 alloc).
func isIANAPunycodeTLD(s string) bool {
	n := len(s)
	if n < 4+minPunycodeTLDSuffixLen || n > 4+maxPunycodeTLDSuffixLen {
		return false
	}
	if toLowerASCII(s[0]) != 'x' || toLowerASCII(s[1]) != 'n' || s[2] != '-' || s[3] != '-' {
		return false
	}
	suffixLen := n - 4
	tbl := punycodeTLDBucket(suffixLen)
	if tbl == "" {
		return false
	}
	var buf [maxPunycodeTLDSuffixLen]byte
	for i := 0; i < suffixLen; i++ {
		b := s[4+i]
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		} else if !((b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '-') {
			return false
		}
		buf[i] = b
	}
	return binarySearchPacked(tbl, buf[:suffixLen])
}

// isBareExcludedTLD reports whether s is excluded for standalone schemeless domains without www/path/query/fragment.
func isBareExcludedTLD(s string) bool {
	n := len(s)
	if n < 2 || n > maxBareExcludedTLDLen {
		return false
	}
	tbl := bareExcludedTLDBucket(n)
	if tbl == "" {
		return false
	}
	var buf [maxBareExcludedTLDLen]byte
	for i := 0; i < n; i++ {
		b := s[i]
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		} else if b < 'a' || b > 'z' {
			return false
		}
		buf[i] = b
	}
	return binarySearchPacked(tbl, buf[:n])
}

// matchLongestIDNTLDPrefix returns the byte length in s of the longest prefix matching an official
// IANA UTF-8 IDN TLD (case-insensitive, 0 alloc). Returns 0 if no IDN TLD prefix matches.
func matchLongestIDNTLDPrefix(s string) int {
	if len(s) == 0 {
		return 0
	}
	if s[0] < utf8.RuneSelf {
		lb := toLowerASCII(s[0])
		if lb < 'a' || lb > 'z' || (idnFirstASCIILetterMask&(1<<uint(lb-'a'))) == 0 {
			return 0
		}
	}

	var (
		lowerBuf  [maxIDNTLDBytes + 4]byte
		origEnds  [maxIDNTLDRunes]int
		lowerEnds [maxIDNTLDRunes]int
		count     int
		origPos   int
		lowerPos  int
	)
	for origPos < len(s) && count < maxIDNTLDRunes {
		r, size := utf8.DecodeRuneInString(s[origPos:])
		if r == utf8.RuneError && size == 1 {
			break
		}
		lr := unicode.ToLower(r)
		rl := utf8.RuneLen(lr)
		if rl <= 0 || lowerPos+rl > maxIDNTLDBytes {
			break
		}
		utf8.EncodeRune(lowerBuf[lowerPos:], lr)
		origPos += size
		lowerPos += rl
		origEnds[count] = origPos
		lowerEnds[count] = lowerPos
		count++
	}
	for i := count - 1; i >= 0; i-- {
		ll := lowerEnds[i]
		tbl := idnTLDBucket(ll)
		if tbl != "" && binarySearchPacked(tbl, lowerBuf[:ll]) {
			return origEnds[i]
		}
	}
	return 0
}

// matchHTTPScheme returns 7 for "http://" or 8 for "https://" (ASCII case-insensitive), else 0.
func matchHTTPScheme(s string) int {
	if len(s) < 7 {
		return 0
	}
	if toLowerASCII(s[0]) != 'h' || toLowerASCII(s[1]) != 't' || toLowerASCII(s[2]) != 't' || toLowerASCII(s[3]) != 'p' {
		return 0
	}
	if s[4] == ':' && s[5] == '/' && s[6] == '/' {
		return 7
	}
	if len(s) >= 8 && toLowerASCII(s[4]) == 's' && s[5] == ':' && s[6] == '/' && s[7] == '/' {
		return 8
	}
	return 0
}

// replaceMarkdownLinks replaces Discord Markdown links [label](https?://...) and [label](<https?://...>)
// with their label text while supporting balanced parentheses, non-ASCII URLs, and bounded linear scanning.
func replaceMarkdownLinks(s string) string {
	if strings.IndexByte(s, '[') < 0 || !strings.Contains(s, "](") {
		return s
	}
	lastParen := strings.LastIndexByte(s, ')')
	if lastParen < 0 {
		return s
	}
	var (
		b       strings.Builder
		written int
		changed bool
	)
	i := 0
	for i < lastParen {
		if s[i] != '[' {
			i++
			continue
		}
		closeBracket := -1
		labelLimit := min(lastParen, i+1+maxMarkdownLinkLabelBytes)
		for j := i + 1; j < labelLimit; j++ {
			if s[j] == ']' {
				closeBracket = j
				break
			}
			if s[j] == '[' || s[j] == '\n' || s[j] == '\r' {
				break
			}
		}
		if closeBracket <= i+1 || closeBracket+2 >= lastParen || s[closeBracket+1] != '(' {
			i++
			continue
		}
		urlPos := closeBracket + 2
		urlLimit := min(lastParen+1, urlPos+maxMarkdownLinkURLBytes)
		endParen := -1
		if s[urlPos] == '<' {
			schemeLen := matchHTTPScheme(s[urlPos+1:])
			if schemeLen > 0 {
				j := urlPos + 1 + schemeLen
				for j < urlLimit {
					r, sz := utf8.DecodeRuneInString(s[j:])
					if r == '>' {
						if j > urlPos+1+schemeLen && j+1 < len(s) && s[j+1] == ')' {
							endParen = j + 1
						}
						break
					}
					if r == '<' || unicode.IsSpace(r) || r < 0x20 || r == 0x7f {
						break
					}
					j += sz
				}
			}
		} else {
			schemeLen := matchHTTPScheme(s[urlPos:])
			if schemeLen > 0 {
				j := urlPos + schemeLen
				depth := 1
				valid := true
				for j < urlLimit {
					r, sz := utf8.DecodeRuneInString(s[j:])
					if unicode.IsSpace(r) || r < 0x20 || r == 0x7f || r == '<' || r == '>' {
						valid = false
						break
					}
					if r == '(' {
						depth++
						if depth > maxMarkdownLinkParenDepth {
							valid = false
							break
						}
					} else if r == ')' {
						depth--
						if depth == 0 {
							if j > urlPos+schemeLen {
								endParen = j
							}
							break
						}
					}
					j += sz
				}
				if !valid {
					endParen = -1
				}
			}
		}
		if endParen < 0 {
			i++
			continue
		}
		if !changed {
			b.Grow(len(s))
			changed = true
		}
		b.WriteString(s[written:i])
		b.WriteByte(' ')
		b.WriteString(s[i+1 : closeBracket])
		b.WriteByte(' ')
		written = endParen + 1
		i = written
	}
	if !changed {
		return s
	}
	b.WriteString(s[written:])
	return b.String()
}

func isJapaneseURLDelimiter(r rune) bool {
	switch r {
	case '。', '、', '，', '．', '！', '？', '：', '；',
		'「', '」', '『', '』', '【', '】', '（', '）',
		'［', '］', '｛', '｝', '〈', '〉', '《', '》',
		'〔', '〕', '〝', '〟', '…', '　',
		'“', '”', '‘', '’',
		'→', '⇒', '←', '｜', '／', '※':
		return true
	default:
		return false
	}
}

// isCJKOrGluedProseRune identifies scripts commonly written without spaces around URLs in Japanese/CJK chat.
// Latin diacritic runes (e.g. 'é', 'ö') return false so words like "café" or "vermögensberatung" stay intact.
func isCJKOrGluedProseRune(r rune) bool {
	if (r >= 0x3040 && r <= 0x30FF) || (r >= 0xFF66 && r <= 0xFF9F) {
		return true
	}
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hangul, r)
}

func isNonASCIIHostRune(r rune) bool {
	if r < utf8.RuneSelf {
		return false
	}
	if isJapaneseURLDelimiter(r) || unicode.IsSpace(r) || isStrippedEmojiOrModifier(r) || isStrippedControl(r) {
		return false
	}
	if r == 'ー' {
		return true
	}
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Mc, r)
}

func isURLPathRune(r rune) bool {
	if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
		return false
	}
	switch r {
	case '<', '>', '"', '`', placeholderSentinel:
		return false
	}
	if r >= utf8.RuneSelf {
		if isJapaneseURLDelimiter(r) || isStrippedEmojiOrModifier(r) || isStrippedControl(r) {
			return false
		}
	}
	return true
}

func isBareStartDisallowedPrev(r rune) bool {
	if r < utf8.RuneSelf {
		b := byte(r)
		if isASCIIAlphaNumByte(b) {
			return true
		}
		switch b {
		case '@', '/', '\\', '.', '_', ':', '#', '$', '%', '&', '=', '+':
			return true
		}
	}
	return false
}

func isBareNonASCIIStartBoundary(r rune) bool {
	if r == 0 || unicode.IsSpace(r) {
		return true
	}
	if isJapaneseURLDelimiter(r) {
		return true
	}
	switch r {
	case '(', '[', '{', '<', '\'', '"', ',', ';', ':', '-', '・', '*', '~', '|':
		return true
	}
	return false
}

// isAcceptableBareTLDCase allows all-lowercase ("com") or all-uppercase ("COM") ASCII TLDs,
// rejecting TitleCase/MixedCase tokens like "Hello.World" or "File.Open" in standalone bare domains.
func isAcceptableBareTLDCase(s string) bool {
	hasLower := false
	hasUpper := false
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b >= 'a' && b <= 'z' {
			hasLower = true
		} else if b >= 'A' && b <= 'Z' {
			hasUpper = true
		}
		if hasLower && hasUpper {
			return false
		}
	}
	return true
}

// scanPort parses an optional TCP port suffix (:1..:65535, no leading zero).
func scanPort(s string, pos int) int {
	if pos >= len(s) || s[pos] != ':' {
		return pos
	}
	j := pos + 1
	if j >= len(s) || s[j] == '0' || !isASCIIDigitByte(s[j]) {
		return pos
	}
	val := 0
	digits := 0
	for j < len(s) && isASCIIDigitByte(s[j]) && digits < 6 {
		val = val*10 + int(s[j]-'0')
		j++
		digits++
	}
	if digits < 1 || digits > 5 || val < 1 || val > 65535 {
		return pos
	}
	// Reject if immediately followed by ASCII alnum (e.g. ":123abc").
	if j < len(s) && isASCIIAlphaNumByte(s[j]) {
		return pos
	}
	return j
}

func scanPathQueryFragment(s string, pos int) int {
	if pos >= len(s) || (s[pos] != '/' && s[pos] != '?' && s[pos] != '#') {
		return pos
	}
	j := pos
	parenDepth := 0
	bracketDepth := 0
	braceDepth := 0
	for j < len(s) {
		b := s[j]
		if b < utf8.RuneSelf {
			if !isURLPathRune(rune(b)) {
				break
			}
			switch b {
			case '(':
				parenDepth++
			case ')':
				if parenDepth == 0 {
					return j
				}
				parenDepth--
			case '[':
				bracketDepth++
			case ']':
				if bracketDepth == 0 {
					return j
				}
				bracketDepth--
			case '{':
				braceDepth++
			case '}':
				if braceDepth == 0 {
					return j
				}
				braceDepth--
			case ',':
				// Break before ",https://..." or ",日本語..." while keeping ASCII lists like "?ids=1,2,3" or "@35.68,139.76".
				if j+1 < len(s) {
					if matchHTTPScheme(s[j+1:]) > 0 {
						return j
					}
					if s[j+1] >= utf8.RuneSelf {
						nr, _ := utf8.DecodeRuneInString(s[j+1:])
						if isCJKOrGluedProseRune(nr) {
							return j
						}
					}
				}
			}
			j++
			continue
		}
		r, sz := utf8.DecodeRuneInString(s[j:])
		if !isURLPathRune(r) {
			break
		}
		j += sz
	}
	return j
}

func hasMatchingOpeningBracket(s string, start, end int, openByte, closeByte byte) bool {
	opens := 0
	closes := 0
	for i := start; i < end; i++ {
		if s[i] == openByte {
			opens++
		} else if s[i] == closeByte {
			closes++
		}
	}
	return opens > closes
}

// hasUnclosedLineDoubleDelim reports whether delim ("**", "~~", or "__") occurs an odd number of
// times on the current line strictly before urlStart, indicating an unclosed Markdown emphasis span.
func hasUnclosedLineDoubleDelim(s string, urlStart int, delim string) bool {
	lineStart := strings.LastIndexByte(s[:urlStart], '\n') + 1
	count := 0
	for i := lineStart; i+1 < urlStart; {
		if s[i] == delim[0] && s[i+1] == delim[1] {
			count++
			i += 2
			continue
		}
		i++
	}
	return count%2 == 1
}

// hasUnclosedLineSingleAsterisk reports whether a standalone '*' (not part of "**") occurs an odd
// number of times on the current line strictly before urlStart.
func hasUnclosedLineSingleAsterisk(s string, urlStart int) bool {
	lineStart := strings.LastIndexByte(s[:urlStart], '\n') + 1
	count := 0
	for i := lineStart; i < urlStart; {
		if s[i] == '*' {
			if i+1 < urlStart && s[i+1] == '*' {
				i += 2
				continue
			}
			count++
		}
		i++
	}
	return count%2 == 1
}

func trimTrailingURLPunctuation(s string, urlStart, end int) int {
	for end > urlStart {
		// Strip matching outer Discord Markdown emphasis delimiters on the same line
		// (e.g. "**foo https://example.com/a**" or "**https://a.example/x https://b.example/y**").
		if end-urlStart >= 2 {
			last2 := s[end-2 : end]
			if (last2 == "**" || last2 == "~~" || last2 == "__") && hasUnclosedLineDoubleDelim(s, urlStart, last2) {
				end -= 2
				continue
			}
		}
		if s[end-1] == '*' && hasUnclosedLineSingleAsterisk(s, urlStart) {
			end--
			continue
		}

		// Strip trailing middot (U+30FB '・') if it sits at the very end of the URL.
		r, sz := utf8.DecodeLastRuneInString(s[urlStart:end])
		if r == '・' {
			end -= sz
			continue
		}
		if r >= utf8.RuneSelf {
			break
		}
		last := byte(r)
		switch last {
		case '.', ',', '!', '?', ';', ':', '\'':
			end--
			continue
		case ')':
			if !hasMatchingOpeningBracket(s, urlStart, end-1, '(', ')') {
				end--
				continue
			}
		case ']':
			if !hasMatchingOpeningBracket(s, urlStart, end-1, '[', ']') {
				end--
				continue
			}
		case '}':
			if !hasMatchingOpeningBracket(s, urlStart, end-1, '{', '}') {
				end--
				continue
			}
		}
		break
	}
	return end
}

// hasDotFollowedByHostChar reports whether scanning valid non-ASCII/ASCII host characters from pos
// hits '.' followed by another host label character (indicating an intermediate IDN label like "日本語.jp").
func hasDotFollowedByHostChar(s string, pos int) bool {
	j := pos
	for j < len(s) {
		if s[j] == '.' {
			if j+1 >= len(s) {
				return false
			}
			if s[j+1] < utf8.RuneSelf {
				return isASCIIHostChar(s[j+1]) && s[j+1] != '-'
			}
			r, _ := utf8.DecodeRuneInString(s[j+1:])
			return isNonASCIIHostRune(r)
		}
		if s[j] < utf8.RuneSelf {
			if !isASCIIHostChar(s[j]) {
				return false
			}
			j++
			continue
		}
		r, sz := utf8.DecodeRuneInString(s[j:])
		if !isNonASCIIHostRune(r) {
			return false
		}
		j += sz
	}
	return false
}

// looksLikeEmailLocalPartContinuation reports whether s[pos:] continues an email local-part
// (e.g. "+tag@example.com") so bare domains like "user.dev+tag@example.com" are not misclassified.
func looksLikeEmailLocalPartContinuation(s string, pos int) bool {
	if pos >= len(s) || s[pos] != '+' {
		return false
	}
	j := pos + 1
	for j < len(s) && s[j] < utf8.RuneSelf && isEmailLocalPartByte(s[j]) {
		j++
	}
	return j < len(s) && s[j] == '@' && j+1 < len(s) && s[j+1] < utf8.RuneSelf && isASCIIAlphaNumByte(s[j+1])
}

// scanHostLabels scans dotted host labels starting at start.
// When schemed is true, unknown TLDs (like .example, .test, localhost, IPv4) are permitted while
// still cleanly separating glued trailing Japanese prose after an ASCII or known IDN TLD.
// When schemed is false, the final label must be a valid official IANA TLD (ASCII, Punycode, or UTF-8 IDN).
// On a final-validation failure after reading a contiguous bare label chain cleanly, failedChainEnd
// returns pos so the caller can skip re-scanning interior '-' positions in O(N) total time.
func scanHostLabels(s string, start int, schemed bool) (hostEnd, lastLabelStart, lastLabelEnd, labelCount, failedChainEnd int, firstIsWWW, finalIsIDN, ok bool) {
	pos := start
	for {
		if pos >= len(s) {
			break
		}
		lStart := pos
		lChars := 0
		hasNonASCII := false
		hitMixedEnd := false

		// Check if this final label starts with a valid IDN TLD (including ASCII+umlaut TLDs like
		// vermögensberatung) when no further dot follows.
		if labelCount >= 1 && !hasDotFollowedByHostChar(s, lStart) {
			if idnLen := matchLongestIDNTLDPrefix(s[lStart:]); idnLen > 0 {
				after := lStart + idnLen
				asciiLeadingIDN := s[lStart] < utf8.RuneSelf
				nextIsASCIIHost := after < len(s) && s[after] < utf8.RuneSelf && isASCIIHostChar(s[after])
				// For pure non-ASCII IDN TLDs (e.g. "みんな"), schemed URLs can split glued trailing ASCII
				// prose ("https://example.みんなID教えて"), while bare URLs and ASCII-leading IDN TLDs
				// ("vermögensberatung123") require no trailing ASCII host char.
				if !nextIsASCIIHost || (schemed && !asciiLeadingIDN) {
					pos = after
					lastLabelStart = lStart
					lastLabelEnd = after
					labelCount++
					finalIsIDN = true
					break
				}
			}
		}

		for pos < len(s) {
			if !schemed && lChars >= 63 {
				break
			}
			b := s[pos]
			if b == '.' {
				break
			}
			if b < utf8.RuneSelf {
				if !isASCIIHostChar(b) {
					break
				}
				if !schemed && hasNonASCII {
					// Disallow non-ASCII -> ASCII transition within a single bare label so
					// Japanese prose glued before an ASCII host (e.g. "公式サイトはexample.comです")
					// does not swallow the prose. Do not set failedChainEnd here so scanning can
					// resume at the ASCII host start.
					return 0, 0, 0, 0, 0, false, false, false
				}
				pos++
				lChars++
				continue
			}
			r, sz := utf8.DecodeRuneInString(s[pos:])
			if !isNonASCIIHostRune(r) {
				break
			}
			// If we already read ASCII characters in this label and now hit CJK/glued prose:
			// allow mixing only when this is an intermediate label (followed by ".<next>").
			// Keep Latin diacritics (e.g. "café", "vermögensberatung123") intact as part of the label.
			if pos > lStart && !hasNonASCII && isCJKOrGluedProseRune(r) && !hasDotFollowedByHostChar(s, pos) {
				hitMixedEnd = true
				break
			}
			hasNonASCII = true
			pos += sz
			lChars++
		}

		if pos == lStart {
			// Empty label: if we already had labels and hit a trailing '.', roll back the '.'.
			if labelCount > 0 && lStart > start && s[lStart-1] == '.' {
				pos = lStart - 1
			}
			break
		}
		// Reject label with leading or trailing hyphen.
		if s[lStart] == '-' || s[pos-1] == '-' {
			if !schemed {
				return 0, 0, 0, 0, pos, false, false, false
			}
			return 0, 0, 0, 0, 0, false, false, false
		}
		// Reject bare domain containing '@' right after a label (email address like user@example.com).
		if !schemed && pos < len(s) && s[pos] == '@' {
			return 0, 0, 0, 0, pos, false, false, false
		}
		if labelCount == 0 && pos-lStart == 3 &&
			toLowerASCII(s[lStart]) == 'w' && toLowerASCII(s[lStart+1]) == 'w' && toLowerASCII(s[lStart+2]) == 'w' {
			firstIsWWW = true
		}

		lastLabelStart = lStart
		lastLabelEnd = pos
		labelCount++
		finalIsIDN = hasNonASCII

		if hitMixedEnd {
			break
		}
		if pos < len(s) && s[pos] == '.' {
			// Peek whether a valid next label starts after '.'.
			if pos+1 < len(s) {
				nb := s[pos+1]
				if nb < utf8.RuneSelf {
					if isASCIIHostChar(nb) && nb != '-' {
						pos++
						continue
					}
				} else {
					nr, _ := utf8.DecodeRuneInString(s[pos+1:])
					if isNonASCIIHostRune(nr) {
						pos++
						continue
					}
				}
			}
		}
		break
	}

	if labelCount == 0 || pos == start {
		return 0, 0, 0, 0, 0, false, false, false
	}
	if !schemed {
		if labelCount < 2 {
			return 0, 0, 0, 0, pos, false, false, false
		}
		// If another ASCII host char, underscore, email '@', or "+tag@..." continues immediately,
		// the token is not cleanly terminated (e.g. "foo.com_bar", >63-char label, "user.dev+tag@example.com").
		if pos < len(s) {
			if s[pos] < utf8.RuneSelf {
				if isASCIIAlphaNumByte(s[pos]) || s[pos] == '_' || s[pos] == '@' || looksLikeEmailLocalPartContinuation(s, pos) {
					return 0, 0, 0, 0, pos, false, false, false
				}
			} else if !finalIsIDN {
				nr, _ := utf8.DecodeRuneInString(s[pos:])
				if isNonASCIIHostRune(nr) && !isCJKOrGluedProseRune(nr) {
					return 0, 0, 0, 0, pos, false, false, false
				}
			}
		}
		lastLabel := s[lastLabelStart:lastLabelEnd]
		if finalIsIDN {
			if matchLongestIDNTLDPrefix(lastLabel) != len(lastLabel) {
				return 0, 0, 0, 0, pos, false, false, false
			}
		} else {
			if !isIANAAsciiTLD(lastLabel) && !isIANAPunycodeTLD(lastLabel) {
				return 0, 0, 0, 0, pos, false, false, false
			}
		}
	}
	return pos, lastLabelStart, lastLabelEnd, labelCount, 0, firstIsWWW, finalIsIDN, true
}

func scanSchemedURL(s string, urlStart, afterScheme int) int {
	hostStart := afterScheme
	if hostStart >= len(s) {
		return 0
	}

	// Optional RFC 3986 ASCII userinfo@ before host (stops immediately on non-ASCII, brackets, ',', ';', spaces).
	for j := hostStart; j < len(s); j++ {
		b := s[j]
		if b == '@' {
			if j > hostStart && j+1 < len(s) {
				hostStart = j + 1
			}
			break
		}
		if b >= utf8.RuneSelf || !isUserinfoByte(b) {
			break
		}
	}

	if hostStart >= len(s) {
		return 0
	}

	var hostEnd int
	if s[hostStart] == '[' {
		// IPv6 literal host like http://[::1]:8080/path
		j := hostStart + 1
		for j < len(s) && s[j] != ']' {
			b := s[j]
			if !((b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F') || b == ':' || b == '.') {
				return 0
			}
			j++
		}
		if j >= len(s) || j == hostStart+1 || s[j] != ']' {
			return 0
		}
		hostEnd = j + 1
	} else {
		var ok bool
		hostEnd, _, _, _, _, _, _, ok = scanHostLabels(s, hostStart, true)
		if !ok {
			return 0
		}
	}

	pos := scanPort(s, hostEnd)
	pos = scanPathQueryFragment(s, pos)
	end := trimTrailingURLPunctuation(s, urlStart, pos)
	if end <= afterScheme {
		return 0
	}
	return end
}

func scanBareURL(s string, start int, prevRune rune) (end, failedChainEnd int) {
	if isBareStartDisallowedPrev(prevRune) {
		return 0, 0
	}
	if start >= len(s) {
		return 0, 0
	}
	if s[start] < utf8.RuneSelf {
		if !isASCIIAlphaNumByte(s[start]) {
			return 0, 0
		}
	} else {
		// Non-ASCII leading label (e.g. "日本語.jp") requires a clear delimiter before it so
		// glued Japanese prose is not swallowed.
		if !isBareNonASCIIStartBoundary(prevRune) {
			return 0, 0
		}
		r, _ := utf8.DecodeRuneInString(s[start:])
		if !isNonASCIIHostRune(r) {
			return 0, 0
		}
	}

	hostEnd, lastLabelStart, lastLabelEnd, labelCount, chainFailEnd, firstIsWWW, finalIsIDN, ok := scanHostLabels(s, start, false)
	if !ok {
		return 0, chainFailEnd
	}

	afterPort := scanPort(s, hostEnd)
	pos := scanPathQueryFragment(s, afterPort)
	end = trimTrailingURLPunctuation(s, start, pos)
	if end < hostEnd {
		return 0, hostEnd
	}

	// Only actual /path, ?query, #fragment (not bare :digits like "main.rs:42") or "www." prefix
	// bypasses the standalone collision-TLD and casing filters.
	hasPathOrQuery := end > afterPort
	hasWWW := firstIsWWW && labelCount >= 3

	if !hasPathOrQuery && !hasWWW && !finalIsIDN {
		lastLabel := s[lastLabelStart:lastLabelEnd]
		if !isAcceptableBareTLDCase(lastLabel) {
			return 0, hostEnd
		}
		if isBareExcludedTLD(lastLabel) {
			return 0, hostEnd
		}
	}
	return end, 0
}

func scanAngleURL(s string, start int) int {
	if len(s)-start < 10 || s[start] != '<' {
		return 0
	}
	schemeLen := matchHTTPScheme(s[start+1:])
	if schemeLen == 0 {
		return 0
	}
	j := start + 1 + schemeLen
	for j < len(s) {
		r, sz := utf8.DecodeRuneInString(s[j:])
		if r == '>' {
			if j > start+1+schemeLen {
				return j + 1
			}
			return 0
		}
		if r == '<' || unicode.IsSpace(r) || r < 0x20 || r == 0x7f || r == placeholderSentinel {
			return 0
		}
		j += sz
	}
	return 0
}

func writeURLPlaceholder(b *strings.Builder, s string, written, start, end int) {
	b.WriteString(s[written:start])
	if start > 0 && s[start-1] != '*' {
		b.WriteByte(' ')
	}
	b.WriteString(placeholderURLToken)
	if end < len(s) && s[end] != '*' {
		b.WriteByte(' ')
	}
}

// replaceURLs replaces <https?://...>, https?://..., and schemeless URLs (using the full IANA TLD set)
// with placeholderURLToken in a single linear pass. Plain strings without '.' or "://" return immediately (0 alloc).
func replaceURLs(s string) string {
	if strings.IndexByte(s, '.') < 0 && !strings.Contains(s, "://") {
		return s
	}

	var (
		b                 strings.Builder
		written           int
		changed           bool
		failedBareHostEnd int
		prevRune          rune
	)
	i := 0
	for i < len(s) {
		// 1. Angle-bracketed URL: <https?://...>
		if s[i] == '<' {
			if end := scanAngleURL(s, i); end > i {
				if !changed {
					b.Grow(len(s))
					changed = true
				}
				writeURLPlaceholder(&b, s, written, i, end)
				written = end
				i = end
				prevRune = ' '
				continue
			}
		}

		// 2. Schemed URL: http://... or https://...
		if (s[i] == 'h' || s[i] == 'H') && (prevRune == 0 || prevRune >= utf8.RuneSelf || !isASCIIAlphaNumByte(byte(prevRune))) {
			if schemeLen := matchHTTPScheme(s[i:]); schemeLen > 0 {
				if end := scanSchemedURL(s, i, i+schemeLen); end > i+schemeLen {
					if !changed {
						b.Grow(len(s))
						changed = true
					}
					writeURLPlaceholder(&b, s, written, i, end)
					written = end
					i = end
					prevRune = ' '
					continue
				}
			}
		}

		// 3. Schemeless URL: example.com, example.みんな, youtu.be/abc, 日本語.jp, etc.
		if i >= failedBareHostEnd {
			end, chainFailEnd := scanBareURL(s, i, prevRune)
			if end > i {
				if !changed {
					b.Grow(len(s))
					changed = true
				}
				writeURLPlaceholder(&b, s, written, i, end)
				written = end
				i = end
				prevRune = ' '
				continue
			}
			if chainFailEnd > failedBareHostEnd {
				failedBareHostEnd = chainFailEnd
			}
		}

		if s[i] < utf8.RuneSelf {
			prevRune = rune(s[i])
			i++
		} else {
			r, sz := utf8.DecodeRuneInString(s[i:])
			prevRune = r
			i += sz
		}
	}

	if !changed {
		return s
	}
	b.WriteString(s[written:])
	return b.String()
}

func isURLListSeparatorRune(r rune) bool {
	if unicode.IsSpace(r) {
		return true
	}
	switch r {
	case ',', '、', '/', '・', '-':
		return true
	default:
		return false
	}
}

func skipSpaces(s string, pos int) int {
	for pos < len(s) {
		if s[pos] < utf8.RuneSelf {
			if s[pos] == ' ' || s[pos] == '\t' || s[pos] == '\n' || s[pos] == '\r' || s[pos] == '\v' || s[pos] == '\f' {
				pos++
				continue
			}
			break
		}
		r, sz := utf8.DecodeRuneInString(s[pos:])
		if !unicode.IsSpace(r) {
			break
		}
		pos += sz
	}
	return pos
}

func skipURLListSeparators(s string, pos int) int {
	for pos < len(s) {
		if s[pos] < utf8.RuneSelf {
			if isURLListSeparatorRune(rune(s[pos])) {
				pos++
				continue
			}
			break
		}
		r, sz := utf8.DecodeRuneInString(s[pos:])
		if !isURLListSeparatorRune(r) {
			break
		}
		pos += sz
	}
	return pos
}

// URLPolicy controls how detected URL sentinels (\x1eU) are rendered during sanitization.
type URLPolicy uint8

const (
	// URLPolicyOmitCounted replaces URLs with "URL省略" / "URLをN件省略" (Discord default).
	URLPolicyOmitCounted URLPolicy = iota
	// URLPolicyStrip drops URL tokens completely so URL-only spam becomes empty and incurs 0 TTS CPU (livestream default).
	URLPolicyStrip
)

// expandAndCollapsePlaceholders normalizes whitespace and expands internal sentinel tokens in one pass:
//   - 1 URL sentinel -> "URL省略", N >= 2 adjacent URL sentinels -> "URLをN件省略"
//   - adjacent code sentinels -> single "コード省略"
//   - adjacent spoiler sentinels -> single "伏せ字"
//
// Inputs with no sentinels delegate directly to collapseWhitespace (0 alloc fast-path).
func expandAndCollapsePlaceholders(s string) string {
	return expandAndCollapsePlaceholdersWithPolicy(s, URLPolicyOmitCounted)
}

// expandAndCollapsePlaceholdersWithPolicy is the shared sentinel expander parameterized by URLPolicy.
func expandAndCollapsePlaceholdersWithPolicy(s string, urlPolicy URLPolicy) string {
	if strings.IndexByte(s, placeholderSentinel) < 0 {
		return collapseWhitespace(s)
	}

	var b strings.Builder
	b.Grow(len(s) + 32)
	pos := skipSpaces(s, 0)
	for pos < len(s) {
		if s[pos] == placeholderSentinel {
			if pos+1 >= len(s) {
				pos++
				continue
			}
			kind := s[pos+1]
			switch kind {
			case 'U':
				count := 1
				pos += 2
				for {
					next := skipURLListSeparators(s, pos)
					if next+1 < len(s) && s[next] == placeholderSentinel && s[next+1] == 'U' {
						count++
						pos = next + 2
						continue
					}
					break
				}
				if urlPolicy != URLPolicyStrip {
					if b.Len() > 0 {
						b.WriteByte(' ')
					}
					if count == 1 {
						b.WriteString("URL省略")
					} else {
						b.WriteString("URLを")
						b.WriteString(strconv.Itoa(count))
						b.WriteString("件省略")
					}
				}
				pos = skipSpaces(s, pos)
				continue
			case 'C', 'S':
				pos += 2
				for {
					next := skipSpaces(s, pos)
					if next+1 < len(s) && s[next] == placeholderSentinel && s[next+1] == kind {
						pos = next + 2
						continue
					}
					break
				}
				if b.Len() > 0 {
					b.WriteByte(' ')
				}
				if kind == 'C' {
					b.WriteString("コード省略")
				} else {
					b.WriteString("伏せ字")
				}
				pos = skipSpaces(s, pos)
				continue
			default:
				// Defensive skip for any unexpected sentinel byte.
				pos++
				continue
			}
		}

		// Read one non-space, non-sentinel text segment.
		segStart := pos
		for pos < len(s) {
			if s[pos] == placeholderSentinel {
				break
			}
			if s[pos] < utf8.RuneSelf {
				if s[pos] == ' ' || s[pos] == '\t' || s[pos] == '\n' || s[pos] == '\r' || s[pos] == '\v' || s[pos] == '\f' {
					break
				}
				pos++
				continue
			}
			r, sz := utf8.DecodeRuneInString(s[pos:])
			if unicode.IsSpace(r) {
				break
			}
			pos += sz
		}
		if pos > segStart {
			if b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(s[segStart:pos])
		}
		pos = skipSpaces(s, pos)
	}
	return b.String()
}
