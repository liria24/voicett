package speech

import (
	"encoding/binary"
	"errors"
	"strings"
	"unicode"
)

const (
	// maxSentenceSplitSegments caps prosody-safe sentence splitting so long multi-sentence bursts
	// never fan out into excessive micro-requests (H6).
	maxSentenceSplitSegments = 6
	// sentenceSplitSilenceFrames inserts 12 Opus 20ms silence frames (240ms) between joined sentences
	// per the 10-14 frame prosody pause target in H6.
	sentenceSplitSilenceFrames = 12
	// maxSentenceSplitSilenceFrames bounds caller-supplied silence frames (5 seconds max) to guard
	// against integer overflow or excessive allocations.
	maxSentenceSplitSilenceFrames = 250
)

var opusDTXSilencePacket = [3]byte{0xF8, 0xFF, 0xFE}

func isSentenceTerminalRune(r rune) bool {
	switch r {
	case '。', '！', '？', '!', '?', '\n':
		return true
	default:
		return false
	}
}

func isTrailingClosingQuote(r rune) bool {
	switch r {
	case '」', '』', '）', ')', '】', '》', '”', '’', '"', '\'':
		return true
	default:
		return false
	}
}

// SplitSentenceTerminal splits text strictly on sentence-terminal boundaries ('。', '！', '？',
// '!', '?', '\n'), preserving terminal punctuation runs and immediately following closing quotes
// on the sentence they terminate. It NEVER splits on commas ('、', ',') or mid-clause pauses so
// Japanese accent/prosody remains intact (H6).
//
// Punctuation-only segments are merged onto the preceding sentence (or abort splitting when leading)
// so downstream TTS providers never receive empty/unpronounceable text.
// Returns nil when the input has fewer than 2 pronounceable segments or exceeds maxSentenceSplitSegments.
func SplitSentenceTerminal(text string) []string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	runes := []rune(trimmed)
	n := len(runes)
	var segments []string

	appendSeg := func(seg string) bool {
		if seg == "" {
			return true
		}
		if !hasPronounceableRune(seg) {
			if len(segments) == 0 {
				return false
			}
			segments[len(segments)-1] += seg
			return true
		}
		segments = append(segments, seg)
		return len(segments) <= maxSentenceSplitSegments
	}

	segStart := 0
	for i := 0; i < n; {
		r := runes[i]
		if !isSentenceTerminalRune(r) {
			i++
			continue
		}
		if r == '\n' {
			seg := strings.TrimSpace(string(runes[segStart:i]))
			if !appendSeg(seg) {
				return nil
			}
			for i < n && (runes[i] == '\n' || unicode.IsSpace(runes[i])) {
				i++
			}
			segStart = i
			continue
		}

		// Consume consecutive terminal punctuation (e.g. "！？", "!!") and immediately following
		// closing quotes/brackets (e.g. "「ありがとう！」") into the same sentence.
		end := i + 1
		for end < n && isSentenceTerminalRune(runes[end]) && runes[end] != '\n' {
			end++
		}
		for end < n && isTrailingClosingQuote(runes[end]) {
			end++
		}
		seg := strings.TrimSpace(string(runes[segStart:end]))
		if !appendSeg(seg) {
			return nil
		}
		i = end
		for i < n && unicode.IsSpace(runes[i]) {
			i++
		}
		segStart = i
	}
	if segStart < n {
		if tail := strings.TrimSpace(string(runes[segStart:])); tail != "" {
			if !appendSeg(tail) {
				return nil
			}
		}
	}
	if len(segments) < 2 {
		return nil
	}
	return segments
}

// JoinLE32OpusWithSilence validates and concatenates canonical 4-byte LE length-prefixed Opus blobs,
// inserting silenceFrames of standard 20ms Opus DTX silence packets (0xF8, 0xFF, 0xFE) between
// consecutive non-empty segments (H6).
func JoinLE32OpusWithSilence(blobs [][]byte, silenceFrames int) ([]byte, error) {
	if silenceFrames < 0 {
		silenceFrames = 0
	}
	if silenceFrames > maxSentenceSplitSilenceFrames {
		silenceFrames = maxSentenceSplitSilenceFrames
	}
	nonEmpty := make([][]byte, 0, len(blobs))
	totalBytes := 0
	for _, b := range blobs {
		if len(b) == 0 {
			continue
		}
		if err := validateLE32OpusStream(b); err != nil {
			return nil, err
		}
		nonEmpty = append(nonEmpty, b)
		totalBytes += len(b)
	}
	if len(nonEmpty) == 0 {
		return nil, errors.New("speech: no valid opus segments to join")
	}
	if len(nonEmpty) == 1 {
		out := make([]byte, len(nonEmpty[0]))
		copy(out, nonEmpty[0])
		return out, nil
	}

	const silenceRecordBytes = 4 + len(opusDTXSilencePacket)
	gapBytes := silenceFrames * silenceRecordBytes
	totalBytes += (len(nonEmpty) - 1) * gapBytes

	out := make([]byte, 0, totalBytes)
	var lenHdr [4]byte
	binary.LittleEndian.PutUint32(lenHdr[:], uint32(len(opusDTXSilencePacket)))
	for i, seg := range nonEmpty {
		if i > 0 && silenceFrames > 0 {
			for range silenceFrames {
				out = append(out, lenHdr[:]...)
				out = append(out, opusDTXSilencePacket[:]...)
			}
		}
		out = append(out, seg...)
	}
	return out, nil
}
