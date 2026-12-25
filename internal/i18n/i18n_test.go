package i18n

import (
	"reflect"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
)

func ptrLocale(l discord.Locale) *discord.Locale { return &l }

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
			guildLocale: ptrLocale(discord.LocaleEnglishUS),
			userLocale:  discord.LocaleJapanese,
			want:        LocaleJA,
		},
		{
			name:        "Japanese guild locale keeps Japanese even if English UI user invokes /join",
			setting:     "",
			guildLocale: ptrLocale(discord.LocaleJapanese),
			userLocale:  discord.LocaleEnglishUS,
			want:        LocaleJA,
		},
		{
			name:        "English server with English user uses English",
			setting:     "",
			guildLocale: ptrLocale(discord.LocaleEnglishUS),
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
			guildLocale: ptrLocale(discord.LocaleFrench),
			userLocale:  discord.LocaleFrench,
			want:        LocaleJA,
		},
		{
			name:        "Explicit ja overrides English server and English user",
			setting:     "ja",
			guildLocale: ptrLocale(discord.LocaleEnglishUS),
			userLocale:  discord.LocaleEnglishUS,
			want:        LocaleJA,
		},
		{
			name:        "Explicit en overrides Japanese server and Japanese user",
			setting:     "en",
			guildLocale: ptrLocale(discord.LocaleJapanese),
			userLocale:  discord.LocaleJapanese,
			want:        LocaleEN,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveGuildLocale(tc.setting, tc.guildLocale, tc.userLocale); got != tc.want {
				t.Fatalf("ResolveGuildLocale(%q, %v, %q) = %q, want %q", tc.setting, tc.guildLocale, tc.userLocale, got, tc.want)
			}
		})
	}
}

func TestCatalogCompletenessAndSafety(t *testing.T) {
	t.Parallel()
	forbidden := []string{"voicevox-go", "ManageGuild", "CHANGE_NICKNAME", "RE2", "$0", "alpha"}
	for _, loc := range []Locale{LocaleJA, LocaleEN} {
		msg := Catalog(loc)
		rv := reflect.ValueOf(*msg)
		rt := rv.Type()
		for i := range rv.NumField() {
			field := rt.Field(i)
			if field.Type.Kind() != reflect.String || field.Name == "Locale" {
				continue
			}
			val := rv.Field(i).String()
			if val == "" && field.Name != "ChangelogFallbackJaSuffix" {
				t.Errorf("locale %q missing value for field %s", loc, field.Name)
			}
			lower := strings.ToLower(val)
			for _, bad := range forbidden {
				if strings.Contains(lower, strings.ToLower(bad)) {
					t.Errorf("locale %q field %s leaks internal token %q: %q", loc, field.Name, bad, val)
				}
			}
		}
	}
}
