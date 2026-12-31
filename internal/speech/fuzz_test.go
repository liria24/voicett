package speech

import (
	"testing"
	"unicode/utf8"
)

func FuzzSanitizeDiscordText(f *testing.F) {
	seeds := []string{
		"",
		"こんにちは世界",
		"> ## **重要** ||ネタバレ https://secret.example|| [公式サイト](https://example.com) <:super_zunda:123> ~~取消~~",
		"```\ncode\n``` `inline` <@123456> <#789> <@&456> https://a.test https://b.test",
		"\u0300\u0301こ\u200bん\uFEFFに\u202Eち\u2066は\u0007 か\u3099 a\u0300\u0301\u0302\u0303",
		string([]byte{0xff, 0xfe, 0x80, 'a', 'b'}),
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		got := SanitizeDiscordText(raw)
		if !utf8.ValidString(got) && utf8.ValidString(raw) {
			t.Fatalf("SanitizeDiscordText produced invalid UTF-8 from valid input %q -> %q", raw, got)
		}
	})
}

func FuzzSanitizeLivestreamText(f *testing.F) {
	f.Add("こんにちは PogChamp https://example.com", 16, 24)
	f.Add("Hello :emoji: !command", 0, 100)
	f.Add("", -5, 5)
	f.Add("あいうえお", 4, 2)
	f.Fuzz(func(t *testing.T, raw string, spanStart, spanEnd int) {
		opts := LivestreamSanitizeOptions{
			URLPolicy:  URLPolicyStrip,
			EmoteSpans: []TextSpan{{Start: spanStart, End: spanEnd}},
		}
		got := SanitizeLivestreamText(raw, opts)
		if !utf8.ValidString(got) && utf8.ValidString(raw) {
			t.Fatalf("SanitizeLivestreamText produced invalid UTF-8: %q -> %q", raw, got)
		}
	})
}

func FuzzApplyDictRules(f *testing.F) {
	f.Add("VRChat楽しいwww", "VRChat", "ブイアールチャット", false)
	f.Add("草www", `w{2,}`, "わらわら", true)
	f.Add("aaaaaaa", "a", "ああああああああああ", false)
	f.Add("test", "[invalid", "x", true)
	f.Add("test", ".*", "boom", true)
	f.Fuzz(func(t *testing.T, text, pattern, replacement string, isRegex bool) {
		rules := []DictRule{{
			Pattern:     pattern,
			Replacement: replacement,
			IsRegex:     isRegex,
		}}
		got := ApplyDictRules(text, rules)
		if utf8.ValidString(text) && utf8.ValidString(pattern) && utf8.ValidString(replacement) && !utf8.ValidString(got) {
			t.Fatalf("ApplyDictRules produced invalid UTF-8")
		}
		if utf8.RuneCountInString(text) <= MaxDictResultRunes && utf8.RuneCountInString(got) > MaxDictResultRunes {
			t.Fatalf("ApplyDictRules exceeded MaxDictResultRunes: %d > %d", utf8.RuneCountInString(got), MaxDictResultRunes)
		}
	})
}

func FuzzParsePCM48kMonoWAV(f *testing.F) {
	f.Add(makeTestWAV48kMono(4))
	f.Add(makeTestWAV(4, 2))
	f.Add([]byte("RIFF\x00\x00\x00\x00WAVE"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, raw []byte) {
		pcm, err := ParsePCM48kMonoWAV(raw)
		if err == nil {
			if len(pcm)%2 != 0 {
				t.Fatalf("valid PCM length must be even, got %d", len(pcm))
			}
			if len(pcm) > len(raw) {
				t.Fatalf("PCM length %d exceeds WAV input length %d", len(pcm), len(raw))
			}
		}
	})
}

func FuzzOpusFraming(f *testing.F) {
	f.Add(makeDummyOpusLE32(3))
	f.Add([]byte{})
	f.Add([]byte{0xFF, 0xFF, 0xFF, 0xFF})
	f.Add([]byte{0x00, 0x00, 0x00, 0x00, 0x01, 0x02})
	f.Fuzz(func(t *testing.T, raw []byte) {
		count := CountLE32OpusFrames(raw)
		if count < 0 {
			t.Fatalf("negative frame count %d", count)
		}
		offset := 0
		steps := 0
		for offset < len(raw) {
			_, next, err := readNextLE32OpusFrame(raw, offset)
			if err != nil {
				break
			}
			if next <= offset {
				t.Fatalf("readNextLE32OpusFrame did not advance offset: %d -> %d", offset, next)
			}
			offset = next
			steps++
			if steps > len(raw) {
				t.Fatalf("frame loop exceeded input byte length")
			}
		}
	})
}

func FuzzSplitSentenceTerminal(f *testing.F) {
	f.Add("こんにちは。今日は良い天気ですね！明日も晴れるかな？")
	f.Add("Hello world. Next sentence! Really?!")
	f.Add("")
	f.Add("。。。！！！")
	f.Fuzz(func(t *testing.T, text string) {
		parts := SplitSentenceTerminal(text)
		if utf8.ValidString(text) {
			for _, p := range parts {
				if !utf8.ValidString(p) {
					t.Fatalf("SplitSentenceTerminal returned invalid UTF-8 part %q", p)
				}
			}
		}
	})
}

func FuzzPreprocessChibiText(f *testing.F) {
	f.Add("こんにちは。VRChatで123点！")
	f.Add("Hello world 100% test...")
	f.Add("")
	f.Add("！？「テスト」（括弧）")
	f.Fuzz(func(t *testing.T, raw string) {
		got := preprocessChibiText(raw)
		if utf8.ValidString(raw) && !utf8.ValidString(got) {
			t.Fatalf("preprocessChibiText produced invalid UTF-8: %q -> %q", raw, got)
		}
	})
}
