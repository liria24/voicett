package textutil

import "testing"

func TestTruncateRunes(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		in       string
		maxRunes int
		want     string
	}{
		{"multibyte_truncate", "あいうえお", 3, "あいう"},
		{"ascii_shorter", "ab", 10, "ab"},
		{"exact_boundary", "あいう", 3, "あいう"},
		{"empty", "", 5, ""},
		{"zero_max_returns_input", "あいう", 0, "あいう"},
		{"negative_max_returns_input", "あいう", -1, "あいう"},
		{"emoji_surrogate_safe", "🎙️🎵🗣️", 2, "🎙\ufe0f"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := TruncateRunes(tc.in, tc.maxRunes); got != tc.want {
				t.Fatalf("TruncateRunes(%q, %d) = %q, want %q", tc.in, tc.maxRunes, got, tc.want)
			}
		})
	}
}
