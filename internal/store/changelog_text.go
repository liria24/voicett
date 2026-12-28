package store

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	// Pride Versioning format: v<major>.<minor>.<patch> (non-negative integers without leading zeros).
	changelogVersionPattern = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	gitSHAPattern           = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)
	snowflakeDigitsPattern  = regexp.MustCompile(`^[0-9]{15,22}$`)

	mdImagePattern      = regexp.MustCompile(`!\[([^\]]*)\]\([^)]*\)`)
	mdLinkPattern       = regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`)
	mdInlineCodePattern = regexp.MustCompile("`([^`]+)`")
	mdStrongStarPattern = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	mdStrongUndPattern  = regexp.MustCompile(`(^|[^\p{L}\p{N}_])__([^_]+)__([^\p{L}\p{N}_]|$)`)
	mdEmStarPattern     = regexp.MustCompile(`\*([^*\n]+)\*`)
	mdEmUndPattern      = regexp.MustCompile(`(^|[^\p{L}\p{N}_])_([^_\n]+)_([^\p{L}\p{N}_]|$)`)
	mdStrikePattern     = regexp.MustCompile(`~~([^~]+)~~`)
	mdEscapePattern     = regexp.MustCompile(`\\([\\` + "`" + `*_~#\[\]()>+-])`)
	mdOrderedListPrefix = regexp.MustCompile(`^\d+[.)]\s+`)
)

// NormalizeChangelogVersion validates and normalizes a Pride Versioning identifier (vX.Y.Z).
// A bare "X.Y.Z" or uppercase "VX.Y.Z" is normalized to lowercase "vX.Y.Z".
func NormalizeChangelogVersion(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	if strings.HasPrefix(s, "V") {
		s = "v" + s[1:]
	} else if !strings.HasPrefix(s, "v") && s[0] >= '0' && s[0] <= '9' {
		s = "v" + s
	}
	if utf8.RuneCountInString(s) > MaxChangelogVersionRunes {
		return "", false
	}
	if !changelogVersionPattern.MatchString(s) {
		return "", false
	}
	return s, true
}

// NormalizeChangelogSlug validates and normalizes a changelog slug.
// Slug is always identical to the Pride Versioning tag (e.g. "v1.0.0").
func NormalizeChangelogSlug(raw string) (string, bool) {
	return NormalizeChangelogVersion(raw)
}

// NormalizeChangelogCategories validates and deduplicates a slice of changelog categories.
func NormalizeChangelogCategories(raw []string) ([]string, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		norm, ok := NormalizeChangelogCategory(item)
		if !ok {
			return nil, false
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

func isThematicBreak(trimmed string) bool {
	if len(trimmed) < 3 {
		return false
	}
	var ch byte
	count := 0
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if c == ' ' || c == '\t' {
			continue
		}
		if c != '-' && c != '*' && c != '_' {
			return false
		}
		if ch == 0 {
			ch = c
		} else if c != ch {
			return false
		}
		count++
	}
	return count >= 3
}

func isCodeFence(trimmed string) bool {
	return strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")
}

func isATXHeading(trimmed string) bool {
	if !strings.HasPrefix(trimmed, "#") {
		return false
	}
	n := 0
	for n < len(trimmed) && n < 6 && trimmed[n] == '#' {
		n++
	}
	return n < len(trimmed) && (trimmed[n] == ' ' || trimmed[n] == '\t')
}

func isUnorderedListItem(trimmed string) bool {
	if len(trimmed) < 2 {
		return false
	}
	return (trimmed[0] == '-' || trimmed[0] == '*' || trimmed[0] == '+') && (trimmed[1] == ' ' || trimmed[1] == '\t')
}

func isOrderedListItem(trimmed string) bool {
	return mdOrderedListPrefix.MatchString(trimmed)
}

func isBlockStarter(trimmed string) bool {
	return isATXHeading(trimmed) ||
		isThematicBreak(trimmed) ||
		isCodeFence(trimmed) ||
		isUnorderedListItem(trimmed) ||
		isOrderedListItem(trimmed) ||
		strings.HasPrefix(trimmed, ">") ||
		strings.HasPrefix(trimmed, "|")
}

// StripInlineMarkdown removes common inline Markdown syntax and collapses whitespace to a single plain-text line.
func StripInlineMarkdown(text string) string {
	s := strings.TrimSpace(text)
	if s == "" {
		return ""
	}
	s = mdImagePattern.ReplaceAllString(s, "$1")
	s = mdLinkPattern.ReplaceAllString(s, "$1")
	s = mdInlineCodePattern.ReplaceAllString(s, "$1")
	s = mdStrongStarPattern.ReplaceAllString(s, "$1")
	s = mdStrongUndPattern.ReplaceAllString(s, "$1$2$3")
	s = mdEmStarPattern.ReplaceAllString(s, "$1")
	s = mdEmUndPattern.ReplaceAllString(s, "$1$2$3")
	s = mdStrikePattern.ReplaceAllString(s, "$1")
	s = mdEscapePattern.ReplaceAllString(s, "$1")
	return strings.Join(strings.Fields(s), " ")
}

// ExtractChangelogLeadParagraph extracts the leading plain-text paragraph from structured release Markdown,
// matching comark's title-description behavior (skipping thematic breaks and optional leading H1, taking the
// first paragraph, and falling back to the first readable text/list line if no intro paragraph exists).
func ExtractChangelogLeadParagraph(markdown string) string {
	normalized := strings.ReplaceAll(markdown, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	lines := strings.Split(normalized, "\n")

	// Pass 1: Match comark/plugins/title-description — skip blank lines, thematic breaks, and an optional leading H1,
	// then collect the immediately following plain paragraph block.
	i := 0
	for i < len(lines) {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" || isThematicBreak(trimmed) {
			i++
			continue
		}
		if strings.HasPrefix(trimmed, "# ") {
			i++
			continue
		}
		break
	}
	if i < len(lines) {
		first := strings.TrimSpace(lines[i])
		if first != "" && !isBlockStarter(first) {
			parts := []string{first}
			for j := i + 1; j < len(lines); j++ {
				next := strings.TrimSpace(lines[j])
				if next == "" || isBlockStarter(next) {
					break
				}
				parts = append(parts, next)
			}
			if lead := StripInlineMarkdown(strings.Join(parts, " ")); lead != "" {
				return lead
			}
		}
	}

	// Pass 2 (fallback): If the author started directly with a heading or bullet list, pick the first
	// readable paragraph or bullet line outside code fences so summaries are never unexpectedly empty.
	inFence := false
	for _, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if isCodeFence(trimmed) {
			inFence = !inFence
			continue
		}
		if inFence || trimmed == "" || isThematicBreak(trimmed) || isATXHeading(trimmed) || strings.HasPrefix(trimmed, "|") {
			continue
		}
		candidate := trimmed
		if strings.HasPrefix(candidate, ">") {
			candidate = strings.TrimSpace(strings.TrimLeft(candidate, ">"))
		} else if isUnorderedListItem(candidate) {
			candidate = strings.TrimSpace(candidate[2:])
		} else if isOrderedListItem(candidate) {
			candidate = strings.TrimSpace(mdOrderedListPrefix.ReplaceAllString(candidate, ""))
		}
		if lead := StripInlineMarkdown(candidate); lead != "" {
			return lead
		}
	}
	return ""
}
