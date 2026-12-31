package speech

import (
	"strings"
	"testing"
	"time"
)

func TestSanitizeDiscordURLsNonASCIIAndSchemeless(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   string
		want string
	}{
		// Schemed URLs with ASCII / IDN / non-ASCII paths & queries
		{
			name: "schemed_idn_japanese_tld",
			in:   "https://example.みんな",
			want: "URL省略",
		},
		{
			name: "schemed_idn_japanese_tld_with_path",
			in:   "https://example.みんな/ページ/テスト",
			want: "URL省略",
		},
		{
			name: "schemed_idn_japanese_tld_trailing_prose",
			in:   "https://example.みんなです",
			want: "URL省略 です",
		},
		{
			name: "schemed_idn_japanese_tld_trailing_ascii_prose",
			in:   "https://example.みんなID教えて",
			want: "URL省略 ID教えて",
		},
		{
			name: "schemed_japanese_query",
			in:   "https://example.com?search=検索語句",
			want: "URL省略",
		},
		{
			name: "schemed_japanese_query_and_fragment",
			in:   "https://example.com/search?q=検索語句&lang=ja#見出し",
			want: "URL省略",
		},
		{
			name: "schemed_wikipedia_japanese_path",
			in:   "https://ja.wikipedia.org/wiki/日本の文化",
			want: "URL省略",
		},
		{
			name: "schemed_wikipedia_long_vowel_and_middot",
			in:   "https://ja.wikipedia.org/wiki/スター・ウォーズとラーメン",
			want: "URL省略",
		},
		{
			name: "schemed_wikipedia_balanced_parens",
			in:   "https://en.wikipedia.org/wiki/Go_(programming_language)",
			want: "URL省略",
		},
		{
			name: "schemed_wrapped_in_ascii_parens",
			in:   "(https://example.com/foo)",
			want: "( URL省略 )",
		},
		{
			name: "schemed_wrapped_in_ascii_parens_trailing_prose",
			in:   "(https://example.com/foo)です",
			want: "( URL省略 )です",
		},
		{
			name: "schemed_wrapped_in_parens_with_inner_parens",
			in:   "(https://en.wikipedia.org/wiki/Go_(lang))",
			want: "( URL省略 )",
		},
		{
			name: "schemed_wrapped_in_curly_quotes_and_arrow",
			in:   "“https://example.com/foo”を見てね https://example.com/bar→ここ見て",
			want: "“ URL省略 ”を見てね URL省略 →ここ見て",
		},
		{
			name: "schemed_comma_before_prose_and_second_url",
			in:   "https://example.com/foo,次の文 と https://a.example/path,https://b.example/path",
			want: "URL省略 ,次の文 と URLを2件省略",
		},
		{
			name: "schemed_comma_inside_query_and_coords_preserved",
			in:   "https://maps.google.com/@35.68,139.76 と https://example.com/api?ids=1,2,3",
			want: "URL省略 と URL省略",
		},
		{
			name: "schemed_userinfo_does_not_swallow_prose_or_email",
			in:   "https://example.comメールはfoo@example.org と (https://example.com)user@example.org と https://example.com,foo@example.org",
			want: "URL省略 メールはfoo@example.org と ( URL省略 )user@example.org と URL省略 ,foo@example.org",
		},
		{
			name: "schemed_valid_userinfo",
			in:   "https://user:pass@example.com/path",
			want: "URL省略",
		},
		{
			name: "schemed_japanese_host_and_trailing_prose",
			in:   "https://日本語.jpです",
			want: "URL省略 です",
		},
		{
			name: "schemed_japanese_delimiter_stops_query",
			in:   "https://example.com?search=検索語句。次の文です",
			want: "URL省略 。次の文です",
		},
		{
			name: "schemed_japanese_brackets_wrap_url",
			in:   "「https://example.みんな/テスト」を見てね",
			want: "「 URL省略 」を見てね",
		},
		{
			name: "schemed_angle_bracket_non_ascii",
			in:   "<https://example.みんな?q=テスト>",
			want: "URL省略",
		},
		{
			name: "schemed_german_umlaut_idn_tld_and_latin_diacritic",
			in:   "https://example.vermögensberatung と https://sub.café と https://example.vermögensberatung123",
			want: "URL省略 と URL省略 と URL省略",
		},
		{
			name: "schemed_overlong_label_not_double_counted",
			in:   "https://" + strings.Repeat("a", 63) + "b.com",
			want: "URL省略",
		},
		{
			name: "schemed_punycode_tld",
			in:   "https://example.xn--q9jyb4c",
			want: "URL省略",
		},
		{
			name: "schemed_uppercase_scheme",
			in:   "HTTPS://EXAMPLE.COM/Path",
			want: "URL省略",
		},
		{
			name: "schemed_localhost_and_ipv6",
			in:   "http://localhost:3000/api と http://[::1]:8080/health",
			want: "URL省略 と URL省略",
		},
		{
			name: "schemed_markdown_emphasis_wrapped",
			in:   "**https://example.com/foo** と ~~https://example.com/bar~~",
			want: "URL省略 と URL省略",
		},
		{
			name: "schemed_markdown_emphasis_wrapping_prose_and_urls",
			in:   "**foo https://example.com/a** ~~check https://example.com/b~~ __see https://example.com/c__ *look https://example.com/d* と **https://a.example/x https://b.example/y**",
			want: "foo URL省略 check URL省略 see URL省略 look URL省略 と URLを2件省略",
		},
		{
			name: "schemed_tilde_path_not_stripped",
			in:   "https://example.com/~user",
			want: "URL省略",
		},
		{
			name: "markdown_link_with_non_ascii_and_parens",
			in:   "[Go言語](https://en.wikipedia.org/wiki/Go_(programming_language)) と [検索](https://example.com?search=検索語句)",
			want: "Go言語 と 検索",
		},
		{
			name: "markdown_link_with_angle_url",
			in:   "[公式](<https://example.みんな/テスト>)",
			want: "公式",
		},

		// Schemeless (bare) URLs that MUST be recognized
		{
			name: "bare_example_com",
			in:   "example.com",
			want: "URL省略",
		},
		{
			name: "bare_with_path_and_japanese_query",
			in:   "example.com/search?q=検索語句",
			want: "URL省略",
		},
		{
			name: "bare_with_port_non_excluded_tld",
			in:   "example.com:8080",
			want: "URL省略",
		},
		{
			name: "bare_idn_japanese_tld",
			in:   "example.みんな",
			want: "URL省略",
		},
		{
			name: "bare_idn_japanese_tld_trailing_prose",
			in:   "example.みんなです",
			want: "URL省略 です",
		},
		{
			name: "bare_idn_japanese_host",
			in:   "日本語.jp",
			want: "URL省略",
		},
		{
			name: "bare_ascii_host_glued_between_japanese",
			in:   "公式サイトはexample.comです",
			want: "公式サイトは URL省略 です",
		},
		{
			name: "bare_ascii_host_after_japanese_hyphen",
			in:   "日本語-example.com",
			want: "日本語- URL省略",
		},
		{
			name: "bare_ascii_host_idn_tld_glued_between_japanese",
			in:   "公式サイトはexample.みんなです",
			want: "公式サイトは URL省略 です",
		},
		{
			name: "bare_minor_iana_gtld",
			in:   "example.photography",
			want: "URL省略",
		},
		{
			name: "bare_www_overrides_excluded_tld",
			in:   "www.example.zip と www.example.md:8080",
			want: "URL省略 と URL省略",
		},
		{
			name: "bare_path_overrides_excluded_tld",
			in:   "archive.zip/download と youtu.be/dQw4w9WgXcQ と example.md:8080/api",
			want: "URL省略 と URL省略 と URL省略",
		},
		{
			name: "bare_common_discord_domains",
			in:   "discord.gg/abc と github.com/liria24/voicett と x.com",
			want: "URL省略 と URL省略 と URL省略",
		},
		{
			name: "bare_camel_host_lower_tld",
			in:   "GitHub.com と YouTube.com",
			want: "URL省略 と URL省略",
		},
		{
			name: "bare_all_caps_domain",
			in:   "EXAMPLE.COM",
			want: "URL省略",
		},
		{
			name: "bare_longest_idn_prefix_match",
			in:   "example.嘉里大酒店です",
			want: "URL省略 です",
		},
		{
			name: "bare_markdown_emphasis_wrapping_prose",
			in:   "**foo example.com/a**",
			want: "foo URL省略",
		},
		{
			name: "bare_idn_onamae_and_spaced_japanese_host",
			in:   "見てね 日本語.jp と お名前.com です",
			want: "見てね URL省略 と URL省略 です",
		},

		// False positives that MUST NOT be treated as URLs
		{
			name: "fp_numbers_and_versions",
			in:   "円周率は3.14でバージョンはv1.2.3です",
			want: "円周率は3.14でバージョンはv1.2.3です",
		},
		{
			name: "fp_bare_ipv4",
			in:   "ローカルは 192.168.1.1 です",
			want: "ローカルは 192.168.1.1 です",
		},
		{
			name: "fp_file_extensions_colliding_with_tlds",
			in:   "README.md archive.zip movie.mov test.py main.rs run.sh lib.so Hello.java app.properties",
			want: "README.md archive.zip movie.mov test.py main.rs run.sh lib.so Hello.java app.properties",
		},
		{
			name: "fp_file_ext_line_numbers_and_out_of_range_ports",
			in:   "main.rs:42 test.py:10 README.md:12 Hello.java:50 app.properties:15 test.py:99999",
			want: "main.rs:42 test.py:10 README.md:12 Hello.java:50 app.properties:15 test.py:99999",
		},
		{
			name: "fp_file_extension_with_question_mark",
			in:   "README.md? それとも archive.zip?",
			want: "README.md? それとも archive.zip?",
		},
		{
			name: "fp_relative_file_paths",
			in:   "src/README.md docs/index.html main.go config.json",
			want: "src/README.md docs/index.html main.go config.json",
		},
		{
			name: "fp_code_properties_and_methods",
			in:   "user.name obj.id file.open app.run fmt.Println Hello.World Foo.Bar",
			want: "user.name obj.id file.open app.run fmt.Println Hello.World Foo.Bar",
		},
		{
			name: "fp_two_letter_english_collisions",
			in:   "hello.is go.to come.in yes.no",
			want: "hello.is go.to come.in yes.no",
		},
		{
			name: "fp_email_address_and_plus_subaddressing",
			in:   "連絡先は user@example.com と user.dev+tag@example.com と taro.info+news@gmail.com と foo.com+1@example.com です",
			want: "連絡先は user@example.com と user.dev+tag@example.com と taro.info+news@gmail.com と foo.com+1@example.com です",
		},
		{
			name: "fp_underscore_and_non_tld_suffix",
			in:   "foo_bar.com app.com.local foo.com_bar",
			want: "foo_bar.com app.com.local foo.com_bar",
		},
		{
			name: "fp_japanese_text_with_non_tld_dot",
			in:   "見てね日本語.あいう",
			want: "見てね日本語.あいう",
		},
		{
			name: "fp_literal_url_omitted_text_preserved",
			in:   "URL省略 URL省略 って読んで",
			want: "URL省略 URL省略 って読んで",
		},
		{
			name: "fp_sentinel_spoofing_stripped",
			in:   "\x1eU \x1eU https://example.com",
			want: "U U URL省略",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := SanitizeDiscordText(tc.in)
			if got != tc.want {
				t.Fatalf("SanitizeDiscordText(%q)\ngot:  %q\nwant: %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestSanitizeDiscordMultipleURLCounting(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "single_url",
			in:   "https://a.example",
			want: "URL省略",
		},
		{
			name: "two_space_separated",
			in:   "https://a.example https://b.example",
			want: "URLを2件省略",
		},
		{
			name: "two_newline_separated_mixed_scheme",
			in:   "https://a.example\nexample.com",
			want: "URLを2件省略",
		},
		{
			name: "three_japanese_comma_separated",
			in:   "https://a.example、example.com、https://example.みんな",
			want: "URLを3件省略",
		},
		{
			name: "two_slash_separated",
			in:   "example.com / example.jp",
			want: "URLを2件省略",
		},
		{
			name: "two_separated_by_emoji_and_mention",
			in:   "https://a.example 🔥 <@12345> https://b.example",
			want: "URLを2件省略",
		},
		{
			name: "ten_consecutive_urls",
			in:   strings.Repeat("https://example.com ", 10),
			want: "URLを10件省略",
		},
		{
			name: "twelve_consecutive_urls",
			in:   strings.Repeat("example.com\n", 12),
			want: "URLを12件省略",
		},
		{
			name: "separated_by_prose_kept_separate",
			in:   "前の資料 https://a.example と新しい資料 https://b.example です",
			want: "前の資料 URL省略 と新しい資料 URL省略 です",
		},
		{
			name: "mixed_groups_in_same_message",
			in:   "参考 https://a.example https://b.example あと example.com",
			want: "参考 URLを2件省略 あと URL省略",
		},
		{
			name: "trailing_comma_not_eaten_when_prose_follows",
			in:   "見て https://a.example、これも良いよ",
			want: "見て URL省略 、これも良いよ",
		},
		{
			name: "markdown_link_not_counted_as_omitted_url",
			in:   "https://a.example [公式](https://b.example) https://c.example",
			want: "URL省略 公式 URL省略",
		},
		{
			name: "code_and_spoiler_urls_not_counted_as_urls",
			in:   "`https://a.example` ||https://b.example|| https://c.example",
			want: "コード省略 伏せ字 URL省略",
		},
		{
			name: "sentence_period_splits_groups",
			in:   "https://a.example。https://b.example",
			want: "URL省略 。 URL省略",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := SanitizeDiscordText(tc.in)
			if got != tc.want {
				t.Fatalf("SanitizeDiscordText(%q)\ngot:  %q\nwant: %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestExpandPlaceholdersTrailingSentinelNoHang(t *testing.T) {
	t.Parallel()
	if got := expandAndCollapsePlaceholders("abc\x1e"); got != "abc" {
		t.Fatalf("expandAndCollapsePlaceholders(trailing sentinel) = %q, want %q", got, "abc")
	}
	if got := expandAndCollapsePlaceholders("\x1e"); got != "" {
		t.Fatalf("expandAndCollapsePlaceholders(lone sentinel) = %q, want %q", got, "")
	}
}

func TestSanitizeDiscordAdversarialLinearTime(t *testing.T) {
	t.Parallel()

	inputs := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "hyphenated_dotted_invalid_chain",
			in:   strings.Repeat("a-a.", 5000) + "invalid",
			want: strings.Repeat("a-a.", 5000) + "invalid",
		},
		{
			name: "hyphenated_dotted_underscore_tail",
			in:   strings.Repeat("a-a.", 5000) + "com_x",
			want: strings.Repeat("a-a.", 5000) + "com_x",
		},
		{
			name: "hyphenated_dotted_idn_invalid_chain",
			in:   strings.Repeat("あ-あ.", 3000) + "invalid",
			want: strings.Repeat("あ-あ.", 3000) + "invalid",
		},
		{
			name: "unclosed_markdown_links_no_paren",
			in:   strings.Repeat("[a](https://x", 1000),
		},
		{
			name: "unclosed_markdown_links_trailing_paren",
			in:   strings.Repeat("[a](https://x", 1000) + ")",
		},
	}

	for _, tc := range inputs {
		start := time.Now()
		got := SanitizeDiscordText(tc.in)
		elapsed := time.Since(start)
		if elapsed > 200*time.Millisecond {
			t.Fatalf("%s took %s (>200ms), possible quadratic scan", tc.name, elapsed)
		}
		if tc.want != "" && got != tc.want {
			t.Fatalf("%s altered non-URL input", tc.name)
		}
	}
}

func TestTLDLookupZeroAlloc(t *testing.T) {
	if !isIANAAsciiTLD("com") || !isIANAAsciiTLD("COM") || !isIANAAsciiTLD("photography") || isIANAAsciiTLD("notatld") {
		t.Fatal("unexpected isIANAAsciiTLD results")
	}
	if !isIANAPunycodeTLD("xn--q9jyb4c") || !isIANAPunycodeTLD("XN--Q9JYB4C") || isIANAPunycodeTLD("xn--invalid") {
		t.Fatal("unexpected isIANAPunycodeTLD results")
	}
	if got := matchLongestIDNTLDPrefix("みんなです"); got != len("みんな") {
		t.Fatalf("matchLongestIDNTLDPrefix(みんなです) = %d, want %d", got, len("みんな"))
	}
	if got := matchLongestIDNTLDPrefix("嘉里大酒店です"); got != len("嘉里大酒店") {
		t.Fatalf("matchLongestIDNTLDPrefix(嘉里大酒店です) = %d, want %d", got, len("嘉里大酒店"))
	}
	if got := matchLongestIDNTLDPrefix("vermögensberatungです"); got != len("vermögensberatung") {
		t.Fatalf("matchLongestIDNTLDPrefix(vermögensberatungです) = %d, want %d", got, len("vermögensberatung"))
	}
	if got := matchLongestIDNTLDPrefix("comです"); got != 0 {
		t.Fatalf("matchLongestIDNTLDPrefix(comです) = %d, want 0", got)
	}

	if allocs := testing.AllocsPerRun(100, func() {
		_ = isIANAAsciiTLD("PHOTOGRAPHY")
		_ = isIANAPunycodeTLD("XN--Q9JYB4C")
		_ = matchLongestIDNTLDPrefix("みんなです")
		_ = isBareExcludedTLD("zip")
		_ = SanitizeDiscordText("今日はいい天気ですね。明日も晴れるといいな。")
		_ = SanitizeDiscordText("円周率は3.14でREADME.mdとmain.rs:42を確認")
	}); allocs != 0 {
		t.Fatalf("expected 0 allocs/op on TLD lookup and non-URL text fast-paths, got %.2f", allocs)
	}
}

func BenchmarkTLDLookup(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = isIANAAsciiTLD("photography")
		_ = isIANAPunycodeTLD("xn--q9jyb4c")
		_ = matchLongestIDNTLDPrefix("みんなです")
	}
}

func BenchmarkSanitizeDiscordTextURLs(b *testing.B) {
	b.ReportAllocs()
	msg := "これ見て https://example.みんな/テスト?q=検索語句 と example.com https://a.example https://b.example です"
	for i := 0; i < b.N; i++ {
		_ = SanitizeDiscordText(msg)
	}
}

// URL-1: Adversarial hyphen-terminated labels must execute in O(N) time without quadratic backtracking.
func TestURLSanitizeAdversarialHyphenLabelsLinearTime(t *testing.T) {
	t.Parallel()
	input := strings.Repeat("a-a.", 1000) + "b-"
	start := time.Now()
	out := SanitizeDiscordText(input)
	elapsed := time.Since(start)
	if out == "" {
		t.Fatal("expected non-empty sanitized output")
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("URL-1 regression: SanitizeDiscordText took %s on 1000 hyphen-terminated labels (expected O(N))", elapsed)
	}
}
