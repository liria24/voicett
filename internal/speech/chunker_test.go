package speech

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/liria24/voicett/internal/store"
)

func TestChunkerURLAndMathAsterisks(t *testing.T) {
	t.Parallel()
	// URL must NOT swallow trailing Japanese text.
	gotURL := SanitizeDiscordText("https://example.comです")
	if gotURL != "URL省略 です" {
		t.Fatalf("SanitizeDiscordText trailing Japanese after URL = %q, want %q", gotURL, "URL省略 です")
	}

	// Math expressions like 2*3*4 must NOT lose asterisks, while *italic* still strips asterisks.
	if gotMath := SanitizeDiscordText("答えは 2*3*4 です"); gotMath != "答えは 2*3*4 です" {
		t.Fatalf("SanitizeDiscordText math = %q, want preserved asterisks", gotMath)
	}
	if gotSpaced := SanitizeDiscordText("2 * 3 * 4"); gotSpaced != "2 * 3 * 4" {
		t.Fatalf("SanitizeDiscordText spaced math = %q, want preserved asterisks", gotSpaced)
	}
	if gotItalic := SanitizeDiscordText("これは*強調*です"); gotItalic != "これは強調です" {
		t.Fatalf("SanitizeDiscordText italic = %q, want %q", gotItalic, "これは強調です")
	}
}

func TestSanitizeDiscordSpoilerLinksEmojiAndDictionaryAndChunkCap(t *testing.T) {
	raw := "> ## **重要** ||ネタバレ https://secret.example|| [公式サイト](https://example.com) <:super_zunda:123> ~~取消~~"
	got := SanitizeDiscordText(raw)
	want := "重要 伏せ字 公式サイト super zunda 取消"
	if got != want {
		t.Fatalf("SanitizeDiscordText(%q) = %q, want %q", raw, got, want)
	}
	if err := ValidateDictPattern("", false); err == nil {
		t.Fatal("expected empty dict pattern rejected")
	}
	if err := ValidateDictPattern(".*", true); err == nil {
		t.Fatal("expected empty-matching regex rejected")
	}
	if _, err := ValidateAndCompileDictEntry(store.DictEntry{Pattern: ".*", IsRegex: true}); err == nil {
		t.Fatal("expected empty-matching regex rejected by ValidateAndCompileDictEntry")
	}
	if err := ValidateDictPattern("[invalid", true); err == nil {
		t.Fatal("expected invalid regex rejected")
	}
	rules := []DictRule{
		{Pattern: "VRChat", Replacement: "ブイアールチャット"},
		{Pattern: "VRC", Replacement: "ブイアールシー"},
		{Pattern: `(?i)w{2,}`, Replacement: "わらわら", IsRegex: true},
	}
	chunks := ChunkTextWithRules("VRChat楽しいwww VRC最高", rules, DefaultMaxChunkRunes)
	if len(chunks) != 1 || chunks[0] != "ブイアールチャット楽しいわらわら ブイアールシー最高" {
		t.Fatalf("unexpected dictionary chunk output: %+v", chunks)
	}
	many := make([]string, 8)
	for i := range many {
		many[i] = strings.Repeat("あ", HardMaxChunkRunes)
	}
	capped := CapMessageChunks(many, DefaultMaxMessageChunks)
	if len(capped) != DefaultMaxMessageChunks || !strings.HasSuffix(capped[len(capped)-1], "以下省略") || utf8.RuneCountInString(capped[len(capped)-1]) > HardMaxChunkRunes {
		t.Fatalf("unexpected capped chunks: %+v", capped)
	}
}

func TestDictBoundedExpansionAndSanitizeControlCombining(t *testing.T) {
	// Literal 1 -> 128 rule on long input must stop strictly at MaxDictResultRunes.
	repl128 := strings.Repeat("あ", MaxDictReplacementRunes)
	longIn := strings.Repeat("a", 500)
	got := ApplyDictRules(longIn, []DictRule{{Pattern: "a", Replacement: repl128}})
	if n := utf8.RuneCountInString(got); n != MaxDictResultRunes {
		t.Fatalf("expected literal bounded expansion to %d runes, got %d", MaxDictResultRunes, n)
	}

	// Regex capture-group expansion must preserve capture semantics and cap at MaxDictResultRunes.
	compiled, err := ValidateAndCompileDictEntry(store.DictEntry{
		Pattern:     `(x+)`,
		Replacement: "${1}" + strings.Repeat("い", 120),
		IsRegex:     true,
	})
	if err != nil {
		t.Fatalf("compile regex rule: %v", err)
	}
	gotRe := ApplyDictRules(strings.Repeat("x ", 100), []DictRule{compiled})
	if n := utf8.RuneCountInString(gotRe); n > MaxDictResultRunes {
		t.Fatalf("expected regex bounded expansion <= %d runes, got %d", MaxDictResultRunes, n)
	}
	if !strings.HasPrefix(gotRe, "xい") {
		t.Fatalf("expected capture group preserved at start, got %q", gotRe[:min(len(gotRe), 20)])
	}

	// Zero-width/BiDi format controls stripped; leading combining marks stripped; consecutive marks capped at 2;
	// Japanese voiced mark (か + U+3099) preserved.
	raw := "\u0300\u0301こ\u200bん\uFEFFに\u202Eち\u2066は\u0007 か\u3099 a\u0300\u0301\u0302\u0303\u0304"
	cleaned := SanitizeDiscordText(raw)
	want := "こんにちは か\u3099 a\u0300\u0301"
	if cleaned != want {
		t.Fatalf("unexpected sanitized output:\ngot:  %q\nwant: %q", cleaned, want)
	}
}

func TestTextProcessingFastPathAndMultibyteSplit(t *testing.T) {
	plain := "今日はいい天気ですね。明日も晴れるといいな。"
	if got := SanitizeDiscordText(plain); got != plain {
		t.Fatalf("plain fast path altered text: got %q want %q", got, plain)
	}
	rich := "```\ncode\n``` `inline` ||secret|| [リンク](https://example.com) <https://a.test> https://b.test <:wave_hand:123> <@456> **太字** __下線__ ~~取消~~ *斜体* ❗❗"
	gotRich := SanitizeDiscordText(rich)
	for _, want := range []string{"コード省略", "伏せ字", "リンク", "URLを2件省略", "wave hand", "太字", "下線", "取消", "斜体", "！"} {
		if !strings.Contains(gotRich, want) {
			t.Fatalf("missing %q in sanitized output %q", want, gotRich)
		}
	}
	if strings.Contains(gotRich, "！！") {
		t.Fatalf("expected deduplicated exclamation in %q", gotRich)
	}

	// Byte-offset hard split on multi-byte UTF-8 text without punctuation must preserve all runes.
	longJP := strings.Repeat("あいうえお", 30) // 150 runes
	chunks := chunkSanitizedText(longJP, 60)
	if len(chunks) != 3 || strings.Join(chunks, "") != longJP {
		t.Fatalf("unexpected chunk split: count=%d totalLen=%d want=%d", len(chunks), len(strings.Join(chunks, "")), len(longJP))
	}
	for i, c := range chunks {
		if !utf8.ValidString(c) {
			t.Fatalf("chunk %d invalid UTF-8", i)
		}
	}
}

func BenchmarkSanitizeDiscordTextPlain(b *testing.B) {
	plain := "今日はいい天気ですね。明日も晴れるといいな。ボイスチャンネルで少し話しましょう。"
	for i := 0; i < b.N; i++ {
		_ = SanitizeDiscordText(plain)
	}
}

func BenchmarkChunkTextWithRules(b *testing.B) {
	rules := []DictRule{
		{Pattern: "VRChat", Replacement: "ブイアールチャット"},
		{Pattern: "VC", Replacement: "ブイシー"},
	}
	text := "VRChatのVCで今日のアップデートについて話しましょう。とても面白い機能が増えました！"
	for i := 0; i < b.N; i++ {
		_ = ChunkTextWithRules(text, rules, DefaultMaxChunkRunes)
	}
}

func TestChunkerPreservesSpacesInLongSentences(t *testing.T) {
	longEN := "This is a very long English sentence with many words that definitely exceeds ninety runes in total length for TTS testing"
	chunks := ChunkTextWithRules(longEN, nil, 90)
	if len(chunks) < 2 {
		t.Fatalf("expected long English sentence split into >=2 chunks, got %v", chunks)
	}
	joined := strings.Join(chunks, " ")
	if joined != longEN {
		t.Fatalf("expected spaces preserved across long English chunking:\ngot:  %q\nwant: %q", joined, longEN)
	}

	jp := "こんにちは、今日はとてもいい天気ですね、散歩に行きましょう、公園でコーヒーを飲んでゆっくり休んでから家に帰ります、明日も早いので早めに寝ましょう、明後日は友達と映画を見に行く予定なので楽しみです、準備もしっかり済ませておきます"
	jpChunks := ChunkTextWithRules(jp, nil, 90)
	if len(jpChunks) < 2 || strings.Contains(jpChunks[0], "、 ") {
		t.Fatalf("expected Japanese comma-delimited clauses joined without extra spaces: %v", jpChunks)
	}
}

func TestChunkerPostDictRepetitionCapDuplicatePlaceholderAndSymbolSkip(t *testing.T) {
	if DefaultMaxMessageChunks < 1 {
		t.Fatalf("expected DefaultMaxMessageChunks >= 1, got %d", DefaultMaxMessageChunks)
	}

	// Adjacent duplicate placeholders collapse into a single spoken token (counted for URLs).
	if got := SanitizeDiscordText("https://a.example https://b.example https://c.example"); got != "URLを3件省略" {
		t.Fatalf("expected duplicate URLs collapsed to URLを3件省略, got %q", got)
	}
	if got := SanitizeDiscordText("```\na\n``` ```\nb\n```"); got != "コード省略" {
		t.Fatalf("expected duplicate code blocks collapsed to single コード省略, got %q", got)
	}
	if got := SanitizeDiscordText("||secret1|| ||secret2||"); got != "伏せ字" {
		t.Fatalf("expected duplicate spoilers collapsed to single 伏せ字, got %q", got)
	}

	// Digits are never capped; non-digit runs >= 5 cap to 4; regex dict runs BEFORE capping.
	rules := []DictRule{
		{Pattern: `w{5,}`, Replacement: "だいそうげん", IsRegex: true},
	}
	chunks := ChunkTextWithRules("100000円 あああああああ wwwwww", rules, DefaultMaxChunkRunes)
	if len(chunks) != 1 || chunks[0] != "100000円 ああああ だいそうげん" {
		t.Fatalf("unexpected post-dict normalized chunk: %+v", chunks)
	}

	// Symbol/punctuation-only chunks are skipped.
	for _, symOnly := range []string{"...", "???", "！！！", "・・・"} {
		if got := ChunkTextWithRules(symOnly, nil, DefaultMaxChunkRunes); len(got) != 0 {
			t.Fatalf("expected symbol-only %q skipped, got %+v", symOnly, got)
		}
	}
}
