package security

import (
	"testing"
	"unicode/utf8"
)

func FuzzClampField(f *testing.F) {
	f.Add("normal-text", 32, true)
	f.Add("line1\r\nline2\x00\x1b[31mred\x7f", 16, false)
	f.Add("あいうえおかきくけこ", 5, true)
	f.Add("", 0, false)
	f.Add("x", -5, false)
	f.Fuzz(func(t *testing.T, raw string, maxRunes int, detach bool) {
		if maxRunes < -10 || maxRunes > 4096 {
			maxRunes = maxRunes % 256
		}
		got := clampField(raw, maxRunes, detach)
		for _, r := range got {
			if r < 0x20 || r == 0x7f {
				t.Fatalf("clampField retained ASCII control char U+%04X in %q", r, got)
			}
		}
		if maxRunes > 0 && utf8.RuneCountInString(got) > maxRunes {
			t.Fatalf("clampField exceeded maxRunes=%d: got %d runes", maxRunes, utf8.RuneCountInString(got))
		}
	})
}
