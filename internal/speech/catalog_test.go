package speech

import (
	"context"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/liria24/voicett/internal/store"
)

func TestBundledVoiceCatalogLookupsAndSearch(t *testing.T) {
	t.Parallel()

	chibiAll := ChibiVoices()
	if len(chibiAll) == 0 {
		t.Fatal("ChibiVoices returned empty slice")
	}
	// Returned slice must be a clone (mutation-isolated).
	chibiAll[0].Name = "mutated"
	if got, ok := LookupChibiVoice(" MIO "); !ok || got.Name == "mutated" {
		t.Fatalf("LookupChibiVoice failed or leaked mutation: %+v ok=%v", got, ok)
	}
	if _, ok := LookupChibiVoice("nonexistent"); ok {
		t.Fatal("expected unknown chibi voice to return false")
	}
	if res := SearchChibiVoices("ヤマト", 5); len(res) != 1 || res[0].ID != "yamato" {
		t.Fatalf("SearchChibiVoices(ヤマト) = %+v", res)
	}
	if res := SearchChibiVoices("", 1); len(res) != 1 {
		t.Fatalf("SearchChibiVoices limit=1 returned %d", len(res))
	}

	ojtAll := OpenJTalkVoices()
	if len(ojtAll) < 2 {
		t.Fatalf("OpenJTalkVoices returned %d voices", len(ojtAll))
	}
	if got, ok := LookupOpenJTalkVoice(" mei_normal "); !ok || got.RelPath == "" {
		t.Fatalf("LookupOpenJTalkVoice(mei_normal) = %+v ok=%v", got, ok)
	}
	if res := SearchOpenJTalkVoices("タクミ", 10); len(res) == 0 {
		t.Fatal("expected SearchOpenJTalkVoices(タクミ) to return matches")
	}
	if res := SearchOpenJTalkVoices("", 99); len(res) != len(ojtAll) {
		t.Fatalf("SearchOpenJTalkVoices clamping >25 returned %d, want %d", len(res), len(ojtAll))
	}
}

func TestRandomVoicePoolAndPickerFairness(t *testing.T) {
	t.Parallel()

	if !IsClearVoicevoxStyleName("ノーマル") || !IsClearVoicevoxStyleName("あまあま") {
		t.Fatal("expected clear styles accepted")
	}
	if IsClearVoicevoxStyleName("ささやき") || IsClearVoicevoxStyleName("絶叫") || IsClearVoicevoxStyleName("謎スタイル") {
		t.Fatal("expected excluded/unknown styles rejected")
	}

	if got := RandomVoicePool(ProviderChibi, nil); len(got) == 0 {
		t.Fatal("expected non-empty chibi random pool")
	}
	if got := RandomVoicePool(ProviderOpenJTalk, nil); len(got) == 0 {
		t.Fatal("expected non-empty openjtalk random pool")
	}
	if got := RandomVoicePool(ProviderVoicevox, nil); len(got) == 0 {
		t.Fatal("expected non-empty voicevox random pool without catalog")
	}

	// Catalog without base IDs falls back to clear styles; without clear styles falls back to DefaultStyleID.
	catClear := NewSpeakerCatalog(nil, nil)
	_ = catClear.UpdateFromSpeakers(context.Background(), []Style{
		{ID: 100, SpeakerName: "A", StyleName: "元気"},
		{ID: 101, SpeakerName: "B", StyleName: "ささやき"},
	})
	poolClear := RandomVoicePool(ProviderVoicevox, catClear)
	if len(poolClear) != 1 || poolClear[0].StyleID != 100 {
		t.Fatalf("expected clear style fallback [100], got %+v", poolClear)
	}

	catExcluded := NewSpeakerCatalog(nil, nil)
	_ = catExcluded.UpdateFromSpeakers(context.Background(), []Style{
		{ID: 200, SpeakerName: "C", StyleName: "ささやき"},
	})
	poolDefault := RandomVoicePool(ProviderVoicevox, catExcluded)
	if len(poolDefault) != 1 || poolDefault[0].StyleID != DefaultStyleID {
		t.Fatalf("expected DefaultStyleID fallback, got %+v", poolDefault)
	}

	// PickRandomVoiceCandidate prefers lowest usage count and respects exclude when alternatives exist.
	c1 := RandomVoiceCandidate{Provider: ProviderChibi, VoiceID: "mio"}
	c2 := RandomVoiceCandidate{Provider: ProviderChibi, VoiceID: "yamato"}
	if _, ok := PickRandomVoiceCandidate(nil, nil, nil, nil); ok {
		t.Fatal("expected empty pool to return ok=false")
	}
	rng := rand.New(rand.NewPCG(1, 2))
	got, ok := PickRandomVoiceCandidate([]RandomVoiceCandidate{c1, c2}, map[RandomVoiceCandidate]int{c1: 3, c2: 0}, nil, rng)
	if !ok || got != c2 {
		t.Fatalf("expected lowest-used candidate %+v, got %+v (ok=%v)", c2, got, ok)
	}
	got, ok = PickRandomVoiceCandidate([]RandomVoiceCandidate{c1, c2}, map[RandomVoiceCandidate]int{c1: 0, c2: 0}, &c1, rng)
	if !ok || got != c2 {
		t.Fatalf("expected exclude to pick %+v, got %+v", c2, got)
	}
	got, ok = PickRandomVoiceCandidate([]RandomVoiceCandidate{c1}, nil, &c1, rng)
	if !ok || got != c1 {
		t.Fatalf("single-item pool should ignore exclude and return %+v, got %+v", c1, got)
	}
}

func TestSpeakerCatalogSearchGroupingNeedsSyncAndPersistence(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })

	baseTime := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	cat := NewSpeakerCatalog(st, nil)
	cat.nowFn = func() time.Time { return baseTime }

	if cat.IsSynced() {
		t.Fatal("fresh catalog without DB rows should not report IsSynced=true")
	}
	if !cat.NeedsSync(baseTime, time.Hour) {
		t.Fatal("unsynced catalog must report NeedsSync=true")
	}

	// Style DisplayName edge cases.
	if got := (Style{ID: 42}).DisplayName(); got != "スタイル 42" {
		t.Fatalf("empty Style.DisplayName() = %q", got)
	}
	if got := (Style{ID: 42, StyleName: "元気"}).DisplayName(); got != "元気" {
		t.Fatalf("style-only DisplayName() = %q", got)
	}
	if got := (Style{ID: 42, SpeakerName: "ずんだもん"}).DisplayName(); got != "ずんだもん" {
		t.Fatalf("speaker-only DisplayName() = %q", got)
	}

	styles := []Style{
		{ID: 10, SpeakerName: "Alpha", StyleName: "あまあま", SpeakerUUID: "u-alpha"},
		{ID: 5, SpeakerName: "Alpha", StyleName: "ノーマル", SpeakerUUID: "u-alpha"},
		{ID: 20, SpeakerName: "Beta", StyleName: "元気", SpeakerUUID: "u-beta"},
	}
	if err := cat.UpdateFromSpeakersWithMeta(ctx, styles, store.CatalogMeta{
		VVMTier:        "minimal",
		BinFingerprint: "fp-1",
		SyncedAt:       baseTime,
	}); err != nil {
		t.Fatalf("UpdateFromSpeakersWithMeta: %v", err)
	}

	if !cat.IsSynced() {
		t.Fatal("expected IsSynced=true after update")
	}
	if cat.NeedsSync(baseTime.Add(30*time.Minute), time.Hour) {
		t.Fatal("catalog within TTL should not need sync")
	}
	if !cat.NeedsSync(baseTime.Add(time.Hour), time.Hour) {
		t.Fatal("catalog at/past TTL should need sync")
	}
	if cat.NeedsSync(baseTime.Add(24*time.Hour), 0) {
		t.Fatal("ttl<=0 should disable age-based resync once synced")
	}

	groups := cat.Speakers()
	if len(groups) != 2 || groups[0].SpeakerName != "Alpha" || groups[0].PreferredStyle().ID != 5 {
		t.Fatalf("unexpected speaker groups: %+v", groups)
	}
	if groups[1].PreferredStyle().ID != 20 {
		t.Fatalf("speaker without ノーマル should prefer first style, got %+v", groups[1].PreferredStyle())
	}
	if emptyPref := (SpeakerGroup{}).PreferredStyle(); emptyPref.ID != 0 {
		t.Fatalf("empty group PreferredStyle = %+v", emptyPref)
	}
	if alphaStyles := cat.StylesForSpeaker("Alpha"); len(alphaStyles) != 2 || alphaStyles[0].ID != 5 || alphaStyles[1].ID != 10 {
		t.Fatalf("StylesForSpeaker(Alpha) = %+v", alphaStyles)
	}
	if res := cat.Search("20", 10); len(res) != 1 || res[0].ID != 20 {
		t.Fatalf("Search by ID = %+v", res)
	}
	if res := cat.Search("alpha", 1); len(res) != 1 {
		t.Fatalf("Search by speaker limit=1 = %+v", res)
	}

	// Reload from SQLite without network calls.
	reloaded := NewSpeakerCatalog(st, nil)
	if !reloaded.IsSynced() {
		t.Fatal("reloaded catalog should be synced from SQLite")
	}
	if _, ok := reloaded.Lookup(20); !ok {
		t.Fatal("reloaded catalog missing persisted style 20")
	}
}

func TestRandomVoicePoolFilteringAndCollisionAvoidance(t *testing.T) {
	t.Parallel()
	ojtPool := RandomVoicePool(ProviderOpenJTalk, nil)
	if len(ojtPool) < 2 {
		t.Fatalf("expected at least 2 curated Open JTalk voices, got %d", len(ojtPool))
	}
	for _, c := range ojtPool {
		if _, ok := LookupOpenJTalkVoice(c.VoiceID); !ok {
			t.Fatalf("random Open JTalk pool voice %q not registered in catalog", c.VoiceID)
		}
		if strings.Contains(c.VoiceID, "angry") || strings.Contains(c.VoiceID, "sad") {
			t.Fatalf("special style %q must be excluded from random pool", c.VoiceID)
		}
	}

	// VOICEVOX stays strictly within bundled 0.vvm clear styles [3,2,8,10,1,0].
	vvPool := RandomVoicePool(ProviderVoicevox, nil)
	allowedVV := map[int]bool{3: true, 2: true, 8: true, 10: true, 1: true, 0: true}
	for _, c := range vvPool {
		if !allowedVV[c.StyleID] {
			t.Fatalf("VOICEVOX random pool must stay inside 0.vvm clear styles, got %d", c.StyleID)
		}
	}

	// Custom catalog with none of the 0.vvm IDs falls back to clear styles excluding whisper/crying/etc.
	cat := NewSpeakerCatalog(nil, nil)
	_ = cat.UpdateFromSpeakers(context.Background(), []Style{
		{ID: 50, SpeakerName: "A", StyleName: "ノーマル"},
		{ID: 51, SpeakerName: "A", StyleName: "ささやき"},
		{ID: 52, SpeakerName: "A", StyleName: "泣き"},
		{ID: 53, SpeakerName: "B", StyleName: "元気"},
	})
	customVV := RandomVoicePool(ProviderVoicevox, cat)
	if len(customVV) != 2 || customVV[0].StyleID != 50 || customVV[1].StyleID != 53 {
		t.Fatalf("expected only clear custom styles [50, 53], got %+v", customVV)
	}

	// PickRandomVoiceCandidate prefers unused candidates and excludes previous voice on reroll.
	target := ojtPool[len(ojtPool)-1]
	used := make(map[RandomVoiceCandidate]int, len(ojtPool)-1)
	for i := range len(ojtPool) - 1 {
		used[ojtPool[i]] = 1 + (i % 2)
	}
	pick, ok := PickRandomVoiceCandidate(ojtPool, used, nil, nil)
	if !ok || pick != target {
		t.Fatalf("expected least-used candidate %+v, got %+v (ok=%v)", target, pick, ok)
	}
	excl := target
	pick2, ok := PickRandomVoiceCandidate(ojtPool, used, &excl, nil)
	if !ok || pick2 == excl {
		t.Fatalf("expected reroll to exclude %+v, got %+v (ok=%v)", excl, pick2, ok)
	}
}

func TestSpeakerCatalogGrouping(t *testing.T) {
	t.Parallel()
	cat := NewSpeakerCatalog(nil, nil)
	if err := cat.UpdateFromSpeakers(context.Background(), []Style{
		{ID: 1, SpeakerName: "ずんだもん", StyleName: "あまあま", SpeakerUUID: "z"},
		{ID: 3, SpeakerName: "ずんだもん", StyleName: "ノーマル", SpeakerUUID: "z"},
		{ID: 2, SpeakerName: "四国めたん", StyleName: "ノーマル", SpeakerUUID: "m"},
		{ID: 8, SpeakerName: "春日部つむぎ", StyleName: "あまあま", SpeakerUUID: "t"},
	}); err != nil {
		t.Fatalf("UpdateFromSpeakers: %v", err)
	}

	groups := cat.Speakers()
	if len(groups) != 3 {
		t.Fatalf("expected 3 speaker groups, got %d", len(groups))
	}
	if groups[0].SpeakerName != "ずんだもん" || groups[0].PreferredStyle().ID != 3 {
		t.Fatalf("expected zundamon first with preferred style 3, got %+v", groups[0])
	}
	if groups[1].SpeakerName != "四国めたん" || groups[1].PreferredStyle().ID != 2 {
		t.Fatalf("expected metan second with preferred style 2, got %+v", groups[1])
	}
	if groups[2].SpeakerName != "春日部つむぎ" || groups[2].PreferredStyle().ID != 8 {
		t.Fatalf("expected tsumugi third falling back to first style 8, got %+v", groups[2])
	}
	zStyles := cat.StylesForSpeaker("ずんだもん")
	if len(zStyles) != 2 || zStyles[0].ID != 1 || zStyles[1].ID != 3 {
		t.Fatalf("unexpected zundamon styles: %+v", zStyles)
	}
}
