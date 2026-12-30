package store

import (
	"testing"
	"unicode/utf8"
)

func FuzzExtractChangelogLeadParagraph(f *testing.F) {
	f.Add("# Heading\n\nFirst lead paragraph.\n\n## Details\n- bullet")
	f.Add("- list item only\n- second item")
	f.Add("```go\nfmt.Println()\n```\n\nActual lead.")
	f.Add("")
	f.Fuzz(func(t *testing.T, md string) {
		got := ExtractChangelogLeadParagraph(md)
		if utf8.ValidString(md) && !utf8.ValidString(got) {
			t.Fatalf("ExtractChangelogLeadParagraph returned invalid UTF-8")
		}
	})
}
