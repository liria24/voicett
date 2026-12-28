package textutil

import "testing"

func TestTruncateRunes(t *testing.T) {
	if got := TruncateRunes("あいうえお", 3); got != "あいう" {
		t.Fatalf("TruncateRunes = %q, want あいう", got)
	}
	if got := TruncateRunes("ab", 10); got != "ab" {
		t.Fatalf("TruncateRunes short = %q, want ab", got)
	}
}
