package i18n

import (
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/disgoorg/disgo/discord"
	"github.com/liria24/voicett/internal/testkit"
)

func TestLocaleHelpersAndNormalization(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		in   discord.Locale
		isEN bool
		isJA bool
	}{
		{discord.LocaleJapanese, false, true},
		{discord.Locale("ja-JP"), false, true},
		{discord.Locale(" JA "), false, true},
		{discord.LocaleEnglishUS, true, false},
		{discord.LocaleEnglishGB, true, false},
		{discord.Locale("en-AU"), true, false},
		{discord.Locale("en"), true, false},
		{discord.LocaleFrench, false, false},
		{discord.Locale(""), false, false},
	} {
		if got := IsEnglishDiscordLocale(tc.in); got != tc.isEN {
			t.Errorf("IsEnglishDiscordLocale(%q) = %v, want %v", tc.in, got, tc.isEN)
		}
		if got := IsJapaneseDiscordLocale(tc.in); got != tc.isJA {
			t.Errorf("IsJapaneseDiscordLocale(%q) = %v, want %v", tc.in, got, tc.isJA)
		}
	}

	for _, tc := range []struct {
		in       string
		wantNorm string
		wantVal  string
		wantOK   bool
	}{
		{"", GuildLocaleAuto, GuildLocaleAuto, true},
		{" AUTO ", GuildLocaleAuto, GuildLocaleAuto, true},
		{"ja", "ja", "ja", true},
		{"JA-JP", "ja", "ja", true},
		{"en", "en", "en", true},
		{"en-US", "en", "en", true},
		{"en-gb", "en", "en", true},
		{"fr", GuildLocaleAuto, "", false},
	} {
		if got := NormalizeGuildLocaleSetting(tc.in); got != tc.wantNorm {
			t.Errorf("NormalizeGuildLocaleSetting(%q) = %q, want %q", tc.in, got, tc.wantNorm)
		}
		val, ok := ParseGuildLocaleSetting(tc.in)
		if ok != tc.wantOK || val != tc.wantVal {
			t.Errorf("ParseGuildLocaleSetting(%q) = (%q, %v), want (%q, %v)", tc.in, val, ok, tc.wantVal, tc.wantOK)
		}
	}
}

func TestResolveUserLocale(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   discord.Locale
		want Locale
	}{
		{discord.LocaleJapanese, LocaleJA},
		{discord.LocaleEnglishUS, LocaleEN},
		{discord.LocaleEnglishGB, LocaleEN},
		{discord.LocaleFrench, LocaleJA},
		{discord.LocaleKorean, LocaleJA},
		{discord.Locale(""), LocaleJA},
	}
	for _, tc := range cases {
		if got := ResolveUserLocale(tc.in); got != tc.want {
			t.Errorf("ResolveUserLocale(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestResolveGuildLocale(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		setting     string
		guildLocale *discord.Locale
		userLocale  discord.Locale
		want        Locale
	}{
		{
			name:        "Japanese server with default en-US guild locale and ja user stays Japanese",
			setting:     "",
			guildLocale: testkit.Ptr(discord.LocaleEnglishUS),
			userLocale:  discord.LocaleJapanese,
			want:        LocaleJA,
		},
		{
			name:        "Japanese guild locale keeps Japanese even if English UI user invokes /join",
			setting:     "",
			guildLocale: testkit.Ptr(discord.LocaleJapanese),
			userLocale:  discord.LocaleEnglishUS,
			want:        LocaleJA,
		},
		{
			name:        "English server with English user uses English",
			setting:     "",
			guildLocale: testkit.Ptr(discord.LocaleEnglishUS),
			userLocale:  discord.LocaleEnglishUS,
			want:        LocaleEN,
		},
		{
			name:        "Nil guild locale with English user uses English",
			setting:     "",
			guildLocale: nil,
			userLocale:  discord.LocaleEnglishGB,
			want:        LocaleEN,
		},
		{
			name:        "Non-ja/en guild and user fall back to Japanese",
			setting:     "",
			guildLocale: testkit.Ptr(discord.LocaleFrench),
			userLocale:  discord.LocaleFrench,
			want:        LocaleJA,
		},
		{
			name:        "Explicit ja overrides English server and English user",
			setting:     "ja",
			guildLocale: testkit.Ptr(discord.LocaleEnglishUS),
			userLocale:  discord.LocaleEnglishUS,
			want:        LocaleJA,
		},
		{
			name:        "Explicit en overrides Japanese server and Japanese user",
			setting:     "en",
			guildLocale: testkit.Ptr(discord.LocaleJapanese),
			userLocale:  discord.LocaleJapanese,
			want:        LocaleEN,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ResolveGuildLocale(tc.setting, tc.guildLocale, tc.userLocale); got != tc.want {
				t.Fatalf("ResolveGuildLocale(%q, %v, %q) = %q, want %q", tc.setting, tc.guildLocale, tc.userLocale, got, tc.want)
			}
		})
	}
}

var printfVerbRe = regexp.MustCompile(`%(?:%|(?:\[\d+\])?[-+# 0]*(?:\*|\d+)?(?:\.(?:\*|\d+))?[vTtbcdoOqxXUeEfFgGsp])`)

func extractFormatVerbs(s string) []string {
	matches := printfVerbRe.FindAllString(s, -1)
	var verbs []string
	for _, m := range matches {
		if m == "%%" {
			continue
		}
		verbs = append(verbs, m)
	}
	return verbs
}

func containsJapaneseScript(s string) bool {
	for _, r := range s {
		if unicode.In(r, unicode.Hiragana, unicode.Katakana, unicode.Han) {
			return true
		}
	}
	return false
}

func TestCatalogCompletenessFormatVerbParityAndSafety(t *testing.T) {
	t.Parallel()

	forbidden := append(slices.Clone(testkit.DefaultForbiddenUserTokens), "alpha")
	jaMsg := reflect.ValueOf(*Catalog(LocaleJA))
	enMsg := reflect.ValueOf(*Catalog(LocaleEN))
	rt := jaMsg.Type()

	// Intentional Japanese substrings inside English catalog:
	// - GuildLocaleJALabel: "日本語 (Japanese)"
	// - HelpSecLicensesBody: required example credit (`VOICEVOX:ずんだもん`)
	enCJKAllowlist := map[string]bool{
		"GuildLocaleJALabel":  true,
		"HelpSecLicensesBody": true,
	}

	for i := range jaMsg.NumField() {
		field := rt.Field(i)
		if field.Type.Kind() != reflect.String || field.Name == "Locale" {
			continue
		}
		jaVal := jaMsg.Field(i).String()
		enVal := enMsg.Field(i).String()

		for _, pair := range []struct {
			loc Locale
			val string
		}{
			{LocaleJA, jaVal},
			{LocaleEN, enVal},
		} {
			if pair.val == "" && field.Name != "ChangelogFallbackJaSuffix" {
				t.Errorf("locale %q missing value for field %s", pair.loc, field.Name)
			}
			lower := strings.ToLower(pair.val)
			for _, bad := range forbidden {
				if strings.Contains(lower, strings.ToLower(bad)) {
					t.Errorf("locale %q field %s leaks internal token %q: %q", pair.loc, field.Name, bad, pair.val)
				}
			}
		}

		// Hard invariant: JA and EN format strings must share identical fmt.Sprintf verb signatures.
		jaVerbs := extractFormatVerbs(jaVal)
		enVerbs := extractFormatVerbs(enVal)
		if !slices.Equal(jaVerbs, enVerbs) {
			t.Errorf("field %s fmt.Sprintf verb mismatch: JA=%v EN=%v (JA=%q EN=%q)", field.Name, jaVerbs, enVerbs, jaVal, enVal)
		}

		// Hard invariant: EN strings must not accidentally leave untranslated Japanese script.
		if !enCJKAllowlist[field.Name] && containsJapaneseScript(enVal) {
			t.Errorf("EN field %s contains unexpected Japanese characters: %q", field.Name, enVal)
		}
	}
}
