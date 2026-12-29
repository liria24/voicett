package speech

import (
	"slices"
	"testing"
)

func TestSanitizeLivestreamTextReusesPR80URLScannerWithStripPolicy(t *testing.T) {
	t.Parallel()
	opts := DefaultLivestreamSanitizeOptions()

	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "https_url_only_dropped_zero_cpu",
			raw:  "https://example.com/watch?v=123",
			want: "",
		},
		{
			name: "bare_schemeless_domain_dropped",
			raw:  "example.com",
			want: "",
		},
		{
			name: "multiple_bare_domains_dropped",
			raw:  "example.com, example.org / test.jp",
			want: "",
		},
		{
			name: "non_ascii_idn_url_dropped",
			raw:  "https://日本語.jp/パス",
			want: "",
		},
		{
			name: "text_surrounding_bare_domain_preserved",
			raw:  "見て example.com/foo すごいね",
			want: "見て すごいね",
		},
		{
			name: "bot_command_dropped",
			raw:  "!dice 100",
			want: "",
		},
		{
			name: "exclamation_only_not_bot_command",
			raw:  "! こんにちは",
			want: "! こんにちは",
		},
		{
			name: "mention_stripped_text_kept",
			raw:  "@streamer_01 ナイスプレイ！",
			want: "ナイスプレイ！",
		},
		{
			name: "emoji_only_dropped",
			raw:  "🔥🔥🔥😂😂",
			want: "",
		},
		{
			name: "livestream_runs_folded",
			raw:  "草草草草草 888888 wwww 〜〜〜〜 ーーーー",
			want: "草草 888 www 〜〜 ーー",
		},
		{
			name: "sentinel_spoofing_stripped",
			raw:  "hello \x1eU world",
			want: "hello U world",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SanitizeLivestreamText(tc.raw, opts); got != tc.want {
				t.Fatalf("SanitizeLivestreamText(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestSanitizeLivestreamTextOmitCountedOptInAndEmoteSpans(t *testing.T) {
	t.Parallel()
	opts := DefaultLivestreamSanitizeOptions()
	opts.URLPolicy = URLPolicyOmitCounted
	if got := SanitizeLivestreamText("これ見て https://example.com と example.org", opts); got != "これ見て URL省略 と URL省略" {
		t.Fatalf("unexpected omit-counted output: %q", got)
	}
	if got := SanitizeLivestreamText("https://example.com https://example.org", opts); got != "URLを2件省略" {
		t.Fatalf("unexpected adjacent omit-counted output: %q", got)
	}

	// Emote span stripping including out-of-range and mid-UTF8 boundary safety.
	raw := "ナイス Kappa だよ！"
	kappaIdx := len("ナイス ")
	optsStrip := DefaultLivestreamSanitizeOptions()
	optsStrip.EmoteSpans = []TextSpan{
		{Start: kappaIdx, End: kappaIdx + len("Kappa")},
		{Start: -5, End: 0},
		{Start: 999, End: 1005},
	}
	if got := SanitizeLivestreamText(raw, optsStrip); got != "ナイス だよ！" {
		t.Fatalf("emote span strip got %q, want %q", got, "ナイス だよ！")
	}

	// Mid-rune byte offset must not corrupt UTF-8 or panic.
	optsMid := DefaultLivestreamSanitizeOptions()
	optsMid.EmoteSpans = []TextSpan{{Start: 1, End: 2}}
	gotMid := SanitizeLivestreamText("あいう", optsMid)
	if gotMid != "いう" {
		t.Fatalf("expected UTF-8 aligned removal of first rune, got %q", gotMid)
	}
}

func TestChunkLivestreamTextCapsAtTwoChunksAndPreservesDiscordDefault(t *testing.T) {
	t.Parallel()
	long := "これは配信チャット向けの長文テストメッセージです。一文目が終わって二文目に入ります。さらに三文目も長々と続けてチャンク上限を確実に超過させます。四文目まで続けて省略記号が付くことを検証します。"
	chunks := ChunkLivestreamTextWithRules(long, nil, 0, 0, DefaultLivestreamSanitizeOptions())
	if len(chunks) != DefaultLivestreamMaxMessageChunks {
		t.Fatalf("expected %d livestream chunks, got %d: %v", DefaultLivestreamMaxMessageChunks, len(chunks), chunks)
	}
	// Ensure Discord default still uses counted URL omission.
	if got := SanitizeDiscordText("https://example.com https://example.org"); got != "URLを2件省略" {
		t.Fatalf("Discord SanitizeDiscordText regressed: %q", got)
	}
	// Ensure URL-only livestream chunking returns nil.
	if got := ChunkLivestreamTextWithRules("example.com", nil, 0, 0, DefaultLivestreamSanitizeOptions()); !slices.Equal(got, nil) {
		t.Fatalf("expected nil chunks for bare-domain livestream spam, got %v", got)
	}
}
