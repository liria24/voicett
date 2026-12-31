package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
	ttsui "github.com/liria24/voicett/internal/ui"
)

func TestParseVoiceSelectionAndValidationAndAutocomplete(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close(ctx)

	b := NewBot(Config{}, st, nil, nil)
	defer func() { _ = b.Shutdown(context.Background()) }()

	// PR7-H2: Unsynced catalog allows numeric fallback; synced catalog rejects unknown IDs.
	if _, id, _, err := b.parseVoiceSelection(i18n.LocaleJA, speech.ProviderVoicevox, "99999"); err != nil || id != 99999 {
		t.Fatalf("expected unsynced numeric fallback allowed, got id=%d err=%v", id, err)
	}
	if err := b.catalog.UpdateFromSpeakers(ctx, []speech.Style{{ID: 3, SpeakerName: "ずんだもん", StyleName: "ノーマル"}}); err != nil {
		t.Fatalf("UpdateFromSpeakers: %v", err)
	}
	if _, _, _, err := b.parseVoiceSelection(i18n.LocaleJA, speech.ProviderVoicevox, "99999"); err == nil {
		t.Fatal("PR7-H2: expected unknown numeric style_id rejected when catalog is synced")
	}
	if _, id, _, err := b.parseVoiceSelection(i18n.LocaleJA, speech.ProviderVoicevox, "3"); err != nil || id != 3 {
		t.Fatalf("expected known style_id 3 accepted, got id=%d err=%v", id, err)
	}

	// M-4: VOICEVOX rejects out-of-range pitch and any alpha rather than silently rounding/dropping.
	badPitch := 1.0
	alpha := 0.55
	if _, _, err := validateVoiceSetParams(i18n.LocaleJA, speech.ProviderVoicevox, &badPitch, nil); err == nil {
		t.Fatal("M-4: expected VOICEVOX pitch > 0.15 rejected")
	}
	if _, _, err := validateVoiceSetParams(i18n.LocaleJA, speech.ProviderVoicevox, nil, &alpha); err == nil {
		t.Fatal("M-4: expected VOICEVOX alpha rejected")
	}
	okPitch := 0.10
	if p, a, err := validateVoiceSetParams(i18n.LocaleJA, speech.ProviderVoicevox, &okPitch, nil); err != nil || p != 0.10 || a != nil {
		t.Fatalf("expected valid VOICEVOX pitch accepted, got p=%v a=%v err=%v", p, a, err)
	}

	// L-1: Autocomplete uses user/guild effective provider when provider option is omitted.
	_ = st.UpsertGuildSettings(ctx, store.GuildSettings{
		GuildID: "g1", DefaultProvider: speech.ProviderVoicevox, StyleID: 3, SpeedScale: 1.0, VolumePercent: 100, MaxChars: 90,
	})
	if got := b.resolveAutocompleteProvider(ctx, "g1", "u1", "settings", ""); got != speech.ProviderVoicevox {
		t.Fatalf("L-1: expected settings autocomplete provider voicevox, got %s", got)
	}
	_ = st.UpsertUserPref(ctx, store.UserPref{
		GuildID: "", UserID: "u1", Provider: speech.ProviderOpenJTalk, VoiceID: "mei_happy", SpeedScale: 1.0,
	})
	if got := b.resolveAutocompleteProvider(ctx, "g1", "u1", "voice", ""); got != speech.ProviderOpenJTalk {
		t.Fatalf("L-1: expected user effective provider openjtalk for voice set autocomplete, got %s", got)
	}
}

func TestVoiceResolutionPriorityAndPrewarmRollbackAndDBErrorGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close(context.Background()) }()

	type prewarmCall struct {
		StyleIDs  []int `json:"style_ids"`
		Unclaimed bool  `json:"unclaimed"`
	}
	var (
		mu          sync.Mutex
		calls       []prewarmCall
		failPrewarm atomic.Bool
		verHits     atomic.Int32
	)
	failPrewarm.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			verHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`"0.17.1"`))
		case "/v1/prewarm":
			if failPrewarm.CompareAndSwap(true, false) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"detail":"temp err"}`))
				return
			}
			var c prewarmCall
			_ = json.NewDecoder(r.Body).Decode(&c)
			mu.Lock()
			calls = append(calls, c)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		case "/speakers":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"name":"ずんだもん","speaker_uuid":"z","styles":[{"id":3,"name":"ノーマル","type":"streaming_talk"}]}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	b := NewBot(Config{Voicevox: VoicevoxConfig{URL: srv.URL}}, st, nil, nil)
	defer func() { _ = b.Shutdown(context.Background()) }()
	b.pipeline.SetVoiceManager(fakeVoiceMgr{}, snowflake.ID(999))

	guildID := snowflake.ID(100)
	vcID := snowflake.ID(200)
	tcID := snowflake.ID(300)
	userOJT := snowflake.ID(1)
	userVV := snowflake.ID(2)

	_ = st.UpsertGuildSettings(ctx, store.GuildSettings{
		GuildID: guildID.String(), DefaultProvider: speech.ProviderOpenJTalk, DefaultVoiceID: "mei_normal",
		AutoAssignVoice: true, StyleID: 3, SpeedScale: 1.0, VolumePercent: 100, MaxChars: 90, AutoReadTextInVoice: false,
	})
	_ = st.UpsertUserPref(ctx, store.UserPref{
		GuildID: guildID.String(), UserID: userVV.String(), Provider: speech.ProviderVoicevox, StyleID: 14, SpeedScale: 1.2,
	})

	ready := make(chan error, 1)
	if err := b.pipeline.Join(ctx, guildID, vcID, tcID, map[snowflake.ID]struct{}{userOJT: {}, userVV: {}}, func(err error) { ready <- err }); err != nil {
		t.Fatalf("Join: %v", err)
	}
	<-ready

	// M-1: First /join prewarm fails (400) -> cooldown rolls back -> immediate retry succeeds with unclaimed=true.
	b.runJoinPrewarm(guildID, 14)
	b.runJoinPrewarm(guildID, 14)
	mu.Lock()
	if len(calls) != 1 || !calls[0].Unclaimed || calls[0].StyleIDs[0] != 14 {
		mu.Unlock()
		t.Fatalf("M-1: expected retry after failed prewarm rollback to succeed with unclaimed=true, got %+v", calls)
	}
	mu.Unlock()

	// M-2: Closing DB causes settings lookup error for uncached entries -> resolveUserSynthesisRequest returns err and /join prewarm skips.
	b.invalidateGuildSettings(guildID.String())
	b.invalidateUserPref("", userVV.String())
	_ = st.Close(ctx)
	fallbackReq, _, _, err := b.resolveUserSynthesisRequest(ctx, guildID.String(), userVV.String())
	if err == nil {
		t.Fatal("M-2: expected error from resolveUserSynthesisRequest when store is closed")
	}
	if fallbackReq.Provider != speech.DefaultProvider || fallbackReq.StyleID != speech.DefaultStyleID {
		t.Fatalf("M-2: expected error fallback to preserve DefaultProvider and DefaultStyleID, got %+v", fallbackReq)
	}
	callsBefore := verHits.Load()
	b.handleJoinPrewarm(guildID, userVV)
	time.Sleep(50 * time.Millisecond)
	if verHits.Load() != callsBefore {
		t.Fatal("M-2: expected /join prewarm skipped on DB lookup error")
	}
}

func TestChibiTTSValidationSelectionAndResolution(t *testing.T) {
	t.Parallel()
	if !isValidProvider(speech.ProviderOpenJTalk) || !isValidProvider(speech.ProviderChibi) || !isValidProvider(speech.ProviderVoicevox) {
		t.Fatal("expected openjtalk, chibi, and voicevox to be valid providers")
	}
	if isValidProvider("unknown") {
		t.Fatal("expected unknown provider to be invalid")
	}

	if got := ttsui.NextProvider(speech.ProviderOpenJTalk); got != speech.ProviderChibi {
		t.Fatalf("NextProvider(openjtalk) = %q, want chibi", got)
	}
	if got := ttsui.NextProvider(speech.ProviderChibi); got != speech.ProviderVoicevox {
		t.Fatalf("NextProvider(chibi) = %q, want voicevox", got)
	}
	if got := ttsui.NextProvider(speech.ProviderVoicevox); got != speech.ProviderOpenJTalk {
		t.Fatalf("NextProvider(voicevox) = %q, want openjtalk", got)
	}

	// Pitch bounds [-6.0, +6.0] accepted; out-of-range and alpha rejected.
	for _, p := range []float64{-6.0, 0.0, 3.5, 6.0} {
		val := p
		gotPitch, gotAlpha, err := validateVoiceSetParams(i18n.LocaleJA, speech.ProviderChibi, &val, nil)
		if err != nil || gotPitch != p || gotAlpha != nil {
			t.Fatalf("validateVoiceSetParams(chibi, %v) = (%v, %v, %v), want (%v, nil, nil)", p, gotPitch, gotAlpha, err, p)
		}
	}
	for _, bad := range []float64{-6.1, 6.1, 12.0} {
		val := bad
		if _, _, err := validateVoiceSetParams(i18n.LocaleJA, speech.ProviderChibi, &val, nil); err == nil {
			t.Fatalf("expected Chibi pitch %v rejected", bad)
		}
	}
	alpha := 0.55
	if _, _, err := validateVoiceSetParams(i18n.LocaleJA, speech.ProviderChibi, nil, &alpha); err == nil {
		t.Fatal("expected alpha rejected for Chibi-TTS")
	}

	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close(ctx)

	b := NewBot(Config{Chibi: ChibiConfig{ModelsDir: t.TempDir()}}, st, nil, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	voiceID, styleID, label, err := b.parseVoiceSelection(i18n.LocaleJA, speech.ProviderChibi, "mio")
	if err != nil || voiceID != "mio" || styleID != speech.DefaultStyleID || !strings.Contains(label, "ミオ") {
		t.Fatalf("parseVoiceSelection(mio) = (%q, %d, %q, %v)", voiceID, styleID, label, err)
	}
	voiceID, styleID, label, err = b.parseVoiceSelection(i18n.LocaleJA, speech.ProviderChibi, "yamato")
	if err != nil || voiceID != "yamato" || styleID != speech.DefaultStyleID || !strings.Contains(label, "ヤマト") {
		t.Fatalf("parseVoiceSelection(yamato) = (%q, %d, %q, %v)", voiceID, styleID, label, err)
	}
	for _, badVoice := range []string{"mei_normal", "3", "nonexistent"} {
		if _, _, _, err := b.parseVoiceSelection(i18n.LocaleJA, speech.ProviderChibi, badVoice); err == nil {
			t.Fatalf("expected invalid Chibi voice %q rejected", badVoice)
		}
	}

	if got := b.formatVoiceLabel(i18n.LocaleJA, speech.ProviderChibi, "yamato", 0); !strings.Contains(got, "ヤマト") {
		t.Fatalf("unexpected yamato label: %q", got)
	}
	if got := b.formatVoiceLabel(i18n.LocaleJA, speech.ProviderChibi, "invalid_id", 0); !strings.Contains(got, "ミオ") {
		t.Fatalf("expected unknown Chibi voice to fall back to default mio label, got %q", got)
	}

	guildCfg := store.GuildSettings{
		GuildID:         "g-chibi",
		DefaultProvider: speech.ProviderChibi,
		DefaultVoiceID:  "mei_normal",
		StyleID:         speech.DefaultStyleID,
		SpeedScale:      1.1,
		VolumePercent:   100,
		MaxChars:        90,
		AutoAssignVoice: true,
	}
	if err := st.UpsertGuildSettings(ctx, guildCfg); err != nil {
		t.Fatalf("UpsertGuildSettings: %v", err)
	}
	if got := b.resolveAutocompleteProvider(ctx, "g-chibi", "u1", "settings", ""); got != speech.ProviderChibi {
		t.Fatalf("expected guild settings autocomplete provider chibi, got %s", got)
	}
	req, _, src, err := b.resolveUserSynthesisRequest(ctx, "g-chibi", "u1")
	if err != nil {
		t.Fatalf("resolveUserSynthesisRequest: %v", err)
	}
	if src != "guild_auto_pending" || req.Provider != speech.ProviderChibi || req.VoiceID != speech.DefaultChibiVoiceID || req.PitchScale != 0 {
		t.Fatalf("unexpected chibi guild default resolution: req=%+v src=%q", req, src)
	}

	if err := st.UpsertUserPref(ctx, store.UserPref{
		GuildID: "", UserID: "u-chibi", Provider: speech.ProviderChibi, VoiceID: "yamato", SpeedScale: 1.0,
	}); err != nil {
		t.Fatalf("UpsertUserPref: %v", err)
	}
	if got := b.resolveAutocompleteProvider(ctx, "g-other", "u-chibi", "voice", ""); got != speech.ProviderChibi {
		t.Fatalf("expected user pref autocomplete provider chibi, got %s", got)
	}
}

func TestChibiTTSVoiceSelectOptions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close(ctx)

	b := NewBot(Config{Chibi: ChibiConfig{ModelsDir: t.TempDir()}}, st, nil, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	voiceOpts := b.buildVoiceSelectOptions(i18n.LocaleJA, speech.ProviderChibi, "yamato", 0)
	if len(voiceOpts) != 2 {
		t.Fatalf("expected 2 Chibi voice options, got %d", len(voiceOpts))
	}
	var sawYamatoDefault bool
	for _, opt := range voiceOpts {
		if opt.Value == "yamato" && opt.Default {
			sawYamatoDefault = true
		}
	}
	if !sawYamatoDefault {
		t.Fatalf("expected yamato option marked default, got %+v", voiceOpts)
	}
}

func TestCrossEngineVoiceSearchAndPatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close(ctx)

	b := NewBot(Config{Chibi: ChibiConfig{ModelsDir: t.TempDir()}}, st, nil, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	// Empty query returns balanced mix across all 3 engines capped at 25.
	emptyChoices := b.searchCrossEngineVoices("", 25)
	if len(emptyChoices) == 0 || len(emptyChoices) > 25 {
		t.Fatalf("unexpected empty choice count: %d", len(emptyChoices))
	}
	var sawOJT, sawChibi, sawVV bool
	for _, c := range emptyChoices {
		cs := c.(discord.AutocompleteChoiceString)
		switch {
		case strings.HasPrefix(cs.Value, "openjtalk:"):
			sawOJT = true
		case strings.HasPrefix(cs.Value, "chibi:"):
			sawChibi = true
		case strings.HasPrefix(cs.Value, "voicevox:"):
			sawVV = true
		}
	}
	if !sawOJT || !sawChibi || !sawVV {
		t.Fatalf("expected all 3 engines in empty autocomplete choices: ojt=%v chibi=%v vv=%v", sawOJT, sawChibi, sawVV)
	}

	// Query matching across engines.
	vvChoices := b.searchCrossEngineVoices("ずんだもん", 25)
	if len(vvChoices) == 0 {
		t.Fatal("expected zundamon matches")
	}
	if !strings.HasPrefix(vvChoices[0].(discord.AutocompleteChoiceString).Value, "voicevox:") {
		t.Fatalf("unexpected first zundamon match: %+v", vvChoices[0])
	}

	// Parse prefixed, display-name, and speaker-name inputs.
	prov, vID, sID, _, err := b.parseCrossEngineVoiceSelection(i18n.LocaleJA, "chibi:yamato")
	if err != nil || prov != speech.ProviderChibi || vID != "yamato" {
		t.Fatalf("parse chibi:yamato failed: prov=%s vID=%s err=%v", prov, vID, err)
	}
	prov, _, sID, _, err = b.parseCrossEngineVoiceSelection(i18n.LocaleJA, "ずんだもん")
	if err != nil || prov != speech.ProviderVoicevox || sID != 3 {
		t.Fatalf("parse speaker name failed: prov=%s sID=%d err=%v", prov, sID, err)
	}

	// Patch preserves speed & converts pitch across engines.
	alpha := 0.52
	if err := st.UpsertUserPref(ctx, store.UserPref{
		GuildID: "", UserID: "u-patch", Provider: speech.ProviderOpenJTalk,
		VoiceID: "mei_normal", SpeedScale: 1.35, PitchScale: 6.0, AlphaScale: &alpha,
	}); err != nil {
		t.Fatal(err)
	}
	newVoice := "chibi:yamato"
	updated, _, src, notice, err := b.patchUserVoice(ctx, i18n.LocaleJA, "g-patch", "u-patch", &newVoice, nil)
	if err != nil {
		t.Fatalf("patchUserVoice voice only: %v", err)
	}
	if updated.Provider != speech.ProviderChibi || updated.VoiceID != "yamato" || updated.SpeedScale != 1.35 || updated.PitchScale != 3.0 || updated.AlphaScale != nil {
		t.Fatalf("unexpected patched request: %+v src=%s notice=%s", updated, src, notice)
	}

	// Patch speed only preserves voice and pitch.
	newSpeed := 1.55
	updated2, _, _, _, err := b.patchUserVoice(ctx, i18n.LocaleJA, "g-patch", "u-patch", nil, &newSpeed)
	if err != nil {
		t.Fatalf("patchUserVoice speed only: %v", err)
	}
	if updated2.Provider != speech.ProviderChibi || updated2.VoiceID != "yamato" || updated2.SpeedScale != 1.55 || updated2.PitchScale != 3.0 {
		t.Fatalf("unexpected speed-only patched request: %+v", updated2)
	}
}

func TestLazyRandomVoiceAssignmentImmutabilityOverrideAndReroll(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close(ctx)

	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote}}, st, nil, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	guildID := "g-rand"
	if err := st.UpsertGuildSettings(ctx, store.GuildSettings{
		GuildID:             guildID,
		DefaultProvider:     speech.ProviderOpenJTalk,
		DefaultVoiceID:      speech.DefaultOpenJTalkVoiceID,
		AutoAssignVoice:     true,
		StyleID:             speech.DefaultStyleID,
		SpeedScale:          1.0,
		VolumePercent:       100,
		MaxChars:            90,
		AutoReadTextInVoice: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Read-only lookup before first speech returns guild_auto_pending without persisting.
	_, _, srcPending, err := b.resolveUserSynthesisRequest(ctx, guildID, "u1")
	if err != nil || srcPending != "guild_auto_pending" {
		t.Fatalf("expected guild_auto_pending before first speech, got %q err=%v", srcPending, err)
	}
	if saved, _ := st.GetUserPref(ctx, guildID, "u1"); saved != nil {
		t.Fatalf("expected no DB row persisted on read-only lookup, got %+v", saved)
	}

	// First 6 distinct users each get unique voices from the 6-voice Open JTalk clear pool!
	assigned := make(map[string]bool)
	var u1Voice string
	for i := 1; i <= 6; i++ {
		uid := fmt.Sprintf("u%d", i)
		req, _, src, err := b.resolveOrAssignUserSynthesisRequest(ctx, guildID, uid)
		if err != nil || src != "guild_auto_assigned" {
			t.Fatalf("user %s first assignment failed: src=%q err=%v", uid, src, err)
		}
		if assigned[req.VoiceID] {
			t.Fatalf("expected collision-free initial assignment, duplicate %q for %s", req.VoiceID, uid)
		}
		assigned[req.VoiceID] = true
		if uid == "u1" {
			u1Voice = req.VoiceID
		}
	}

	// Subsequent lookups for u1 remain immutable.
	reqAgain, _, srcAgain, err := b.resolveOrAssignUserSynthesisRequest(ctx, guildID, "u1")
	if err != nil || srcAgain != "guild_auto_assigned" || reqAgain.VoiceID != u1Voice {
		t.Fatalf("expected u1 voice immutable (%q), got %q src=%q err=%v", u1Voice, reqAgain.VoiceID, srcAgain, err)
	}

	// Reroll picks a different voice and keeps IsAuto=true when no manual global pref exists.
	rerolled, _, srcReroll, notice, err := b.rerollUserRandomVoice(ctx, i18n.LocaleJA, guildID, "u1")
	if err != nil || srcReroll != "guild_auto_assigned" || rerolled.VoiceID == u1Voice || !strings.Contains(notice, "引き直しました") {
		t.Fatalf("unexpected reroll result: voice=%q (was %q) src=%q notice=%q err=%v", rerolled.VoiceID, u1Voice, srcReroll, notice, err)
	}

	// BOT-09: Manual /voice override for a guild_auto_assigned user saves scoped to the current guild
	// (guild_override, IsAuto=false) without silently overwriting global guild_id="".
	manualVoice := "chibi:yamato"
	_, _, srcManual, _, err := b.patchUserVoice(ctx, i18n.LocaleJA, guildID, "u2", &manualVoice, nil)
	if err != nil || srcManual != "guild_override" {
		t.Fatalf("manual patch for guild_auto_assigned user failed: src=%q err=%v", srcManual, err)
	}
	u2GuildPref, _ := st.GetUserPref(ctx, guildID, "u2")
	if u2GuildPref == nil || u2GuildPref.IsAuto {
		t.Fatalf("expected manual guild override IsAuto=false, got %+v", u2GuildPref)
	}
	if u2GlobalUnexpected, _ := st.GetUserPref(ctx, "", "u2"); u2GlobalUnexpected != nil {
		t.Fatalf("expected global pref untouched when editing guild_auto_assigned user, got %+v", u2GlobalUnexpected)
	}

	// Turning auto_assign OFF reverts u1 (IsAuto=true) to guild default, while keeping u2's manual override.
	cfg, _ := st.GetGuildSettings(ctx, guildID)
	cfg.AutoAssignVoice = false
	_ = st.UpsertGuildSettings(ctx, cfg)
	b.invalidateGuildSettings(guildID)

	u1Off, _, srcU1Off, err := b.resolveUserSynthesisRequest(ctx, guildID, "u1")
	if err != nil || srcU1Off != "guild_default" || u1Off.VoiceID != speech.DefaultOpenJTalkVoiceID {
		t.Fatalf("expected u1 auto pref ignored when auto_assign=OFF, got voice=%q src=%q err=%v", u1Off.VoiceID, srcU1Off, err)
	}
	u2Off, _, srcU2Off, err := b.resolveUserSynthesisRequest(ctx, guildID, "u2")
	if err != nil || srcU2Off != "guild_override" || u2Off.Provider != speech.ProviderChibi || u2Off.VoiceID != "yamato" {
		t.Fatalf("expected u2 manual override preserved when auto_assign=OFF, got req=%+v src=%q err=%v", u2Off, srcU2Off, err)
	}

	// Reroll for a user with a manual global pref writes a manual guild override (IsAuto=false) so other guilds stay intact.
	if err := st.UpsertUserPref(ctx, store.UserPref{
		GuildID: "", UserID: "u-global", Provider: speech.ProviderChibi, VoiceID: "yamato", SpeedScale: 1.0,
	}); err != nil {
		t.Fatal(err)
	}
	uGlobReroll, _, srcUGlobReroll, _, err := b.rerollUserRandomVoice(ctx, i18n.LocaleJA, guildID, "u-global")
	if err != nil || srcUGlobReroll != "guild_override" || uGlobReroll.Provider != speech.ProviderOpenJTalk {
		t.Fatalf("expected guild_override on reroll with manual global pref, got req=%+v src=%q err=%v", uGlobReroll, srcUGlobReroll, err)
	}
	uGlobStill, _ := st.GetUserPref(ctx, "", "u-global")
	if uGlobStill == nil || uGlobStill.Provider != speech.ProviderChibi || uGlobStill.VoiceID != "yamato" {
		t.Fatalf("expected u-global global pref untouched, got %+v", uGlobStill)
	}

	// Card renders (自動割り当て) indicator and reroll button.
	card := ttsui.BuildVoiceCard(i18n.LocaleJA, rerolled, cfg, "guild_auto_assigned", "メイ（ノーマル）", "", "", nil, nil, 0, nil)
	rawCard, _ := json.Marshal(card)
	if !strings.Contains(string(rawCard), "自動割り当て") || !strings.Contains(string(rawCard), ttsui.CustomIDVoiceReroll) {
		t.Fatalf("expected voice card to show auto-assign indicator and reroll button: %s", string(rawCard))
	}
}

func TestTTSRejectsNaNAndInfParams(t *testing.T) {
	t.Parallel()
	nan := math.NaN()
	inf := math.Inf(1)
	if _, _, err := validateVoiceSetParams(i18n.LocaleJA, speech.ProviderOpenJTalk, &nan, nil); err == nil {
		t.Fatal("expected NaN pitch rejected")
	}
	if _, _, err := validateVoiceSetParams(i18n.LocaleJA, speech.ProviderOpenJTalk, &inf, nil); err == nil {
		t.Fatal("expected Inf pitch rejected")
	}
	if _, _, err := validateVoiceSetParams(i18n.LocaleJA, speech.ProviderOpenJTalk, nil, &nan); err == nil {
		t.Fatal("expected NaN alpha rejected")
	}

	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close(ctx)
	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote}}, st, nil, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	if _, _, _, _, err := b.patchUserVoice(ctx, i18n.LocaleJA, "g1", "u1", nil, &nan); err == nil {
		t.Fatal("expected NaN speed rejected by patchUserVoice")
	}
	if _, _, _, _, err := b.patchUserVoice(ctx, i18n.LocaleJA, "g1", "u1", nil, &inf); err == nil {
		t.Fatal("expected Inf speed rejected by patchUserVoice")
	}
}

func TestNewGuildDefaultsToVoicevoxWhilePreservingExistingOpenJTalk(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close(ctx)

	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote}}, st, nil, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	// Unconfigured guild resolves to VOICEVOX StyleID=3 (Zundamon Normal).
	reqNew, cfgNew, srcNew, err := b.resolveUserSynthesisRequest(ctx, "guild-brand-new", "user-1")
	if err != nil {
		t.Fatalf("resolveUserSynthesisRequest new guild: %v", err)
	}
	if srcNew != "guild_default" || cfgNew.DefaultProvider != speech.ProviderVoicevox ||
		reqNew.Provider != speech.ProviderVoicevox || reqNew.StyleID != speech.DefaultStyleID {
		t.Fatalf("expected new guild VOICEVOX default (style=%d), got req=%+v cfg=%+v src=%q",
			speech.DefaultStyleID, reqNew, cfgNew, srcNew)
	}
	if got := b.resolveAutocompleteProvider(ctx, "guild-brand-new", "user-1", "settings", ""); got != speech.ProviderVoicevox {
		t.Fatalf("expected autocomplete provider voicevox for new guild, got %q", got)
	}

	// Existing guild configured as Open JTalk stays Open JTalk untouched.
	if err := st.UpsertGuildSettings(ctx, store.GuildSettings{
		GuildID: "guild-legacy-ojt", DefaultProvider: speech.ProviderOpenJTalk, DefaultVoiceID: speech.DefaultOpenJTalkVoiceID,
		StyleID: speech.DefaultStyleID, SpeedScale: 1.0, VolumePercent: 100, MaxChars: 90, AutoReadTextInVoice: true,
	}); err != nil {
		t.Fatal(err)
	}
	reqOld, _, srcOld, err := b.resolveUserSynthesisRequest(ctx, "guild-legacy-ojt", "user-2")
	if err != nil {
		t.Fatalf("resolveUserSynthesisRequest legacy guild: %v", err)
	}
	if srcOld != "guild_default" || reqOld.Provider != speech.ProviderOpenJTalk || reqOld.VoiceID != speech.DefaultOpenJTalkVoiceID {
		t.Fatalf("expected existing Open JTalk guild preserved, got req=%+v src=%q", reqOld, srcOld)
	}
}

func TestValidateVoiceSetParamsHidesInternalAlphaName(t *testing.T) {
	t.Parallel()
	alpha := 0.5
	for _, prov := range []string{speech.ProviderVoicevox, speech.ProviderChibi} {
		_, _, err := validateVoiceSetParams(i18n.LocaleJA, prov, nil, &alpha)
		if err == nil {
			t.Fatalf("expected error rejecting alpha on %s", prov)
		}
		if strings.Contains(strings.ToLower(err.Error()), "alpha") {
			t.Fatalf("user-facing error for %s must not leak internal name 'alpha': %q", prov, err.Error())
		}
	}
}
