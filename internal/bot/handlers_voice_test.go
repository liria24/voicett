package bot

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
	"github.com/liria24/voicett/internal/testkit"
	ttsui "github.com/liria24/voicett/internal/ui"
)

func TestApplyUserAndGuildProviderSwitch(t *testing.T) {
	t.Parallel()

	alpha := 0.55
	curOJT := speech.SynthesisRequest{
		Provider:   speech.ProviderOpenJTalk,
		VoiceID:    speech.DefaultOpenJTalkVoiceID,
		SpeedScale: 1.25,
		PitchScale: 0.0,
		AlphaScale: &alpha,
	}

	// Open JTalk -> VOICEVOX: resets VoiceID, clears AlphaScale, preserves SpeedScale, normalizes pitch.
	vvPref := applyUserProviderSwitch("g1", "u1", curOJT, speech.ProviderVoicevox)
	if vvPref.Provider != speech.ProviderVoicevox || vvPref.VoiceID != "" || vvPref.StyleID != speech.DefaultStyleID || vvPref.SpeedScale != 1.25 || vvPref.AlphaScale != nil {
		t.Fatalf("OJT->VOICEVOX unexpected pref: %+v", vvPref)
	}

	// VOICEVOX -> Chibi: sets DefaultChibiVoiceID and preserves speed.
	chibiPref := applyUserProviderSwitch("", "u1", speech.SynthesisRequest{
		Provider:   speech.ProviderVoicevox,
		StyleID:    3,
		SpeedScale: 1.1,
		PitchScale: 0.05,
	}, speech.ProviderChibi)
	if chibiPref.Provider != speech.ProviderChibi || chibiPref.VoiceID != speech.DefaultChibiVoiceID || chibiPref.SpeedScale != 1.1 {
		t.Fatalf("VOICEVOX->Chibi unexpected pref: %+v", chibiPref)
	}
	if math.IsNaN(chibiPref.PitchScale) || chibiPref.PitchScale < speech.MinChibiPitch || chibiPref.PitchScale > speech.MaxChibiPitch {
		t.Fatalf("VOICEVOX->Chibi pitch out of range: %v", chibiPref.PitchScale)
	}

	// Chibi -> Open JTalk: sets DefaultOpenJTalkVoiceID.
	ojtPref := applyUserProviderSwitch("g1", "u1", speech.SynthesisRequest{
		Provider:   speech.ProviderChibi,
		VoiceID:    "yamato",
		SpeedScale: 0.9,
		PitchScale: 1.0,
	}, speech.ProviderOpenJTalk)
	if ojtPref.Provider != speech.ProviderOpenJTalk || ojtPref.VoiceID != speech.DefaultOpenJTalkVoiceID || ojtPref.SpeedScale != 0.9 {
		t.Fatalf("Chibi->OJT unexpected pref: %+v", ojtPref)
	}

	// applyGuildProviderSwitch preserves valid voice IDs and resets invalid ones.
	cfg := store.GuildSettings{DefaultProvider: speech.ProviderOpenJTalk, DefaultVoiceID: "invalid_voice", StyleID: -5}
	applyGuildProviderSwitch(&cfg, speech.ProviderOpenJTalk)
	if cfg.DefaultVoiceID != speech.DefaultOpenJTalkVoiceID {
		t.Fatalf("expected invalid OJT voice reset to default, got %q", cfg.DefaultVoiceID)
	}
	applyGuildProviderSwitch(&cfg, speech.ProviderChibi)
	if cfg.DefaultVoiceID != speech.DefaultChibiVoiceID {
		t.Fatalf("expected non-Chibi voice reset to DefaultChibiVoiceID, got %q", cfg.DefaultVoiceID)
	}
	cfg.DefaultVoiceID = "yamato"
	applyGuildProviderSwitch(&cfg, speech.ProviderChibi)
	if cfg.DefaultVoiceID != "yamato" {
		t.Fatalf("expected valid Chibi voice preserved, got %q", cfg.DefaultVoiceID)
	}
	applyGuildProviderSwitch(&cfg, speech.ProviderVoicevox)
	if cfg.StyleID != speech.DefaultStyleID {
		t.Fatalf("expected negative StyleID reset to DefaultStyleID, got %d", cfg.StyleID)
	}
}

func TestVoiceSlashCommandViewPatchAndValidation(t *testing.T) {
	t.Parallel()
	fix := newTestBotFixture(t, nil, nil, nil)
	ctx := context.Background()
	const (
		guildID = "610001"
		userID  = "610010"
	)

	if err := fix.bot.catalog.UpdateFromSpeakers(ctx, []speech.Style{
		{ID: 3, SpeakerName: "ずんだもん", StyleName: "ノーマル"},
		{ID: 2, SpeakerName: "四国めたん", StyleName: "ノーマル"},
	}); err != nil {
		t.Fatalf("UpdateFromSpeakers: %v", err)
	}

	assertDeferredEphemeral := func(label string, resps []capturedInteractionResponse) {
		t.Helper()
		if len(resps) != 1 || resps[0].respType != discord.InteractionResponseTypeDeferredCreateMessage {
			t.Fatalf("%s expected 1 DeferredCreateMessage, got %+v", label, resps)
		}
		mc, ok := resps[0].data.(discord.MessageCreate)
		if !ok || !mc.Flags.Has(discord.MessageFlagEphemeral) {
			t.Fatalf("%s deferred response must be Ephemeral, got %+v", label, resps[0].data)
		}
	}

	// 1. /voice with no args displays current voice card via deferred Ephemeral V2 response.
	prevUpdates := len(fix.rest.Updates())
	viewEv, viewResps := makeSlashCommandEvent(t, interactionOpts{client: fix.client, guildID: guildID, userID: userID, cmdName: "voice"})
	fix.bot.handleCommand(viewEv)
	assertDeferredEphemeral("/voice view", *viewResps)
	ups := fix.rest.Updates()
	if len(ups) <= prevUpdates || ups[len(ups)-1].Components == nil {
		t.Fatalf("/voice view expected V2 card update, got %+v", ups)
	}
	testkit.AssertComponentsV2(t, *ups[len(ups)-1].Components)

	// 2. /voice voice + speed persists pref across engines and returns valid V2 card.
	prevUpdates = len(fix.rest.Updates())
	patchEv, patchResps := makeSlashCommandEvent(t, interactionOpts{
		client:  fix.client,
		guildID: guildID,
		userID:  userID,
		cmdName: "voice",
		options: []map[string]any{
			{"name": "voice", "type": 3, "value": "voicevox:3"},
			{"name": "speed", "type": 10, "value": 1.25},
		},
	})
	fix.bot.handleCommand(patchEv)
	assertDeferredEphemeral("/voice patch", *patchResps)
	ups = fix.rest.Updates()
	if len(ups) <= prevUpdates || ups[len(ups)-1].Components == nil {
		t.Fatalf("/voice patch expected V2 card update, got %+v", ups)
	}
	testkit.AssertComponentsV2(t, *ups[len(ups)-1].Components)
	saved, err := fix.store.GetUserPref(ctx, "", userID)
	if err != nil || saved == nil || saved.Provider != speech.ProviderVoicevox || saved.StyleID != 3 || saved.SpeedScale != 1.25 {
		t.Fatalf("expected persisted global voicevox:3 speed=1.25, got %+v err=%v", saved, err)
	}

	// 3. Invalid voice and out-of-range speed return deferred ephemeral errors without corrupting stored pref.
	prevUpdates = len(fix.rest.Updates())
	badVoiceEv, badVoiceResps := makeSlashCommandEvent(t, interactionOpts{
		client:  fix.client,
		guildID: guildID,
		userID:  userID,
		cmdName: "voice",
		options: []map[string]any{{"name": "voice", "type": 3, "value": "nonexistent_voice_xyz"}},
	})
	fix.bot.handleCommand(badVoiceEv)
	assertDeferredEphemeral("/voice invalid voice", *badVoiceResps)
	if ups := fix.rest.Updates(); len(ups) <= prevUpdates || ups[len(ups)-1].Content == nil || !strings.HasPrefix(*ups[len(ups)-1].Content, "⚠️ ") {
		t.Fatalf("/voice invalid voice expected warning text update, got %+v", ups)
	}

	prevUpdates = len(fix.rest.Updates())
	badSpeedEv, badSpeedResps := makeSlashCommandEvent(t, interactionOpts{
		client:  fix.client,
		guildID: guildID,
		userID:  userID,
		cmdName: "voice",
		options: []map[string]any{{"name": "speed", "type": 10, "value": 9.9}},
	})
	fix.bot.handleCommand(badSpeedEv)
	assertDeferredEphemeral("/voice bad speed", *badSpeedResps)
	if ups := fix.rest.Updates(); len(ups) <= prevUpdates || ups[len(ups)-1].Content == nil || *ups[len(ups)-1].Content == "" {
		t.Fatalf("/voice out-of-range speed expected error text update, got %+v", ups)
	}
	stillSaved, err := fix.store.GetUserPref(ctx, "", userID)
	if err != nil || stillSaved == nil || stillSaved.SpeedScale != 1.25 || stillSaved.StyleID != 3 {
		t.Fatalf("invalid /voice inputs must not mutate persisted pref, got %+v err=%v", stillSaved, err)
	}
}

func TestVoiceComponentHandlersRerollProviderVoiceAndReset(t *testing.T) {
	t.Parallel()
	fix := newTestBotFixture(t, nil, nil, nil)
	ctx := context.Background()
	const (
		guildID = "611001"
		userID  = "611010"
	)

	if err := fix.bot.catalog.UpdateFromSpeakers(ctx, []speech.Style{
		{ID: 3, SpeakerName: "ずんだもん", StyleName: "ノーマル"},
		{ID: 2, SpeakerName: "四国めたん", StyleName: "ノーマル"},
	}); err != nil {
		t.Fatalf("UpdateFromSpeakers: %v", err)
	}

	assertV2Update := func(label string, resps []capturedInteractionResponse) string {
		t.Helper()
		if len(resps) != 1 || resps[0].respType != discord.InteractionResponseTypeUpdateMessage {
			t.Fatalf("%s expected 1 UpdateMessage response, got %+v", label, resps)
		}
		upd, ok := resps[0].data.(discord.MessageUpdate)
		if !ok || upd.Components == nil {
			t.Fatalf("%s expected V2 components in MessageUpdate, got %+v", label, resps[0].data)
		}
		testkit.AssertComponentsV2(t, *upd.Components)
		raw, _ := json.Marshal(*upd.Components)
		return string(raw)
	}

	assertEphemeralReply := func(label string, resps []capturedInteractionResponse) {
		t.Helper()
		if len(resps) != 1 || resps[0].respType != discord.InteractionResponseTypeCreateMessage {
			t.Fatalf("%s expected 1 CreateMessage response, got %+v", label, resps)
		}
		mc, ok := resps[0].data.(discord.MessageCreate)
		if !ok || !mc.Flags.Has(discord.MessageFlagEphemeral) || mc.Content == "" {
			t.Fatalf("%s expected non-empty Ephemeral message, got %+v", label, resps[0].data)
		}
	}

	// 1. Toggle provider cycles from default provider and persists.
	wantToggleProv := ttsui.NextProvider(speech.DefaultProvider)
	togEv, togResps := makeComponentEvent(t, interactionOpts{client: fix.client, guildID: guildID, userID: userID, customID: ttsui.CustomIDVoiceToggleProvider})
	fix.bot.handleComponent(togEv)
	assertV2Update("voice toggle provider", *togResps)
	if p, err := fix.store.GetUserPref(ctx, "", userID); err != nil || p == nil || p.Provider != wantToggleProv {
		t.Fatalf("voice toggle provider persisted %+v (err=%v), want %q", p, err, wantToggleProv)
	}

	// 2. Select provider: invalid rejected ephemerally, valid persisted.
	badProvEv, badProvResps := makeComponentEvent(t, interactionOpts{
		client:   fix.client,
		guildID:  guildID,
		userID:   userID,
		compType: int(discord.ComponentTypeStringSelectMenu),
		customID: ttsui.CustomIDVoiceSelectProvider,
		values:   []string{"bogus_engine"},
	})
	fix.bot.handleComponent(badProvEv)
	assertEphemeralReply("voice select invalid provider", *badProvResps)

	selProvEv, selProvResps := makeComponentEvent(t, interactionOpts{
		client:   fix.client,
		guildID:  guildID,
		userID:   userID,
		compType: int(discord.ComponentTypeStringSelectMenu),
		customID: ttsui.CustomIDVoiceSelectProvider,
		values:   []string{speech.ProviderChibi},
	})
	fix.bot.handleComponent(selProvEv)
	assertV2Update("voice select provider chibi", *selProvResps)
	if p, err := fix.store.GetUserPref(ctx, "", userID); err != nil || p == nil || p.Provider != speech.ProviderChibi {
		t.Fatalf("voice select provider chibi persisted %+v (err=%v)", p, err)
	}

	// 3. Select voice: valid Chibi voice persisted, invalid rejected ephemerally.
	selVoiceEv, selVoiceResps := makeComponentEvent(t, interactionOpts{
		client:   fix.client,
		guildID:  guildID,
		userID:   userID,
		compType: int(discord.ComponentTypeStringSelectMenu),
		customID: ttsui.CustomIDVoiceSelect,
		values:   []string{"yamato"},
	})
	fix.bot.handleComponent(selVoiceEv)
	assertV2Update("voice select yamato", *selVoiceResps)
	if p, err := fix.store.GetUserPref(ctx, "", userID); err != nil || p == nil || p.Provider != speech.ProviderChibi || p.VoiceID != "yamato" {
		t.Fatalf("voice select yamato persisted %+v (err=%v)", p, err)
	}

	badSelEv, badSelResps := makeComponentEvent(t, interactionOpts{
		client:   fix.client,
		guildID:  guildID,
		userID:   userID,
		compType: int(discord.ComponentTypeStringSelectMenu),
		customID: ttsui.CustomIDVoiceSelect,
		values:   []string{"not_a_real_chibi_voice"},
	})
	fix.bot.handleComponent(badSelEv)
	assertEphemeralReply("voice select invalid voice", *badSelResps)

	// 4. Select speaker forces VOICEVOX provider and persists style ID.
	selSpeakerEv, selSpeakerResps := makeComponentEvent(t, interactionOpts{
		client:   fix.client,
		guildID:  guildID,
		userID:   userID,
		compType: int(discord.ComponentTypeStringSelectMenu),
		customID: ttsui.CustomIDVoiceSelectSpeaker,
		values:   []string{"2"},
	})
	fix.bot.handleComponent(selSpeakerEv)
	assertV2Update("voice select speaker", *selSpeakerResps)
	globalPref, err := fix.store.GetUserPref(ctx, "", userID)
	if err != nil || globalPref == nil || globalPref.Provider != speech.ProviderVoicevox || globalPref.StyleID != 2 {
		t.Fatalf("expected global VOICEVOX style 2, got %+v err=%v", globalPref, err)
	}

	// 5. Reroll creates a guild-scoped pref while leaving global pref intact.
	rerollEv, rerollResps := makeComponentEvent(t, interactionOpts{client: fix.client, guildID: guildID, userID: userID, customID: ttsui.CustomIDVoiceReroll})
	fix.bot.handleComponent(rerollEv)
	assertV2Update("voice reroll", *rerollResps)
	guildPref, err := fix.store.GetUserPref(ctx, guildID, userID)
	if err != nil || guildPref == nil {
		t.Fatalf("expected reroll to persist guild-scoped pref, got %+v err=%v", guildPref, err)
	}
	if globalStill, err := fix.store.GetUserPref(ctx, "", userID); err != nil || globalStill == nil || globalStill.Provider != speech.ProviderVoicevox || globalStill.StyleID != 2 {
		t.Fatalf("reroll must leave global pref intact, got %+v err=%v", globalStill, err)
	}

	// 6. Reset guild deletes guild override while preserving global pref; second reset reports none cleanly.
	mJA := i18n.Catalog(i18n.LocaleJA)
	resetGuildEv, resetGuildResps := makeComponentEvent(t, interactionOpts{client: fix.client, guildID: guildID, userID: userID, customID: ttsui.CustomIDVoiceResetGuild})
	fix.bot.handleComponent(resetGuildEv)
	assertV2Update("voice reset guild", *resetGuildResps)
	if gp, err := fix.store.GetUserPref(ctx, guildID, userID); err != nil || gp != nil {
		t.Fatalf("expected guild pref deleted, got %+v err=%v", gp, err)
	}
	if glp, err := fix.store.GetUserPref(ctx, "", userID); err != nil || glp == nil {
		t.Fatalf("reset guild must preserve global pref, got %+v err=%v", glp, err)
	}

	resetGuildAgainEv, resetGuildAgainResps := makeComponentEvent(t, interactionOpts{client: fix.client, guildID: guildID, userID: userID, customID: ttsui.CustomIDVoiceResetGuild})
	fix.bot.handleComponent(resetGuildAgainEv)
	if raw := assertV2Update("voice reset guild empty", *resetGuildAgainResps); !strings.Contains(raw, mJA.VoiceResetGuildNone) {
		t.Fatalf("expected VoiceResetGuildNone notice in card, got %s", raw)
	}

	// 7. Reset global deletes global pref; reset all handles empty and populated cleanly.
	resetGlobalEv, resetGlobalResps := makeComponentEvent(t, interactionOpts{client: fix.client, guildID: guildID, userID: userID, customID: ttsui.CustomIDVoiceResetGlobal})
	fix.bot.handleComponent(resetGlobalEv)
	assertV2Update("voice reset global", *resetGlobalResps)
	if glp, err := fix.store.GetUserPref(ctx, "", userID); err != nil || glp != nil {
		t.Fatalf("expected global pref deleted, got %+v err=%v", glp, err)
	}

	resetAllEmptyEv, resetAllEmptyResps := makeComponentEvent(t, interactionOpts{client: fix.client, guildID: guildID, userID: userID, customID: ttsui.CustomIDVoiceResetAll})
	fix.bot.handleComponent(resetAllEmptyEv)
	if raw := assertV2Update("voice reset all empty", *resetAllEmptyResps); !strings.Contains(raw, mJA.VoiceResetAllNone) {
		t.Fatalf("expected VoiceResetAllNone notice in card, got %s", raw)
	}

	// Seed both scopes and verify ResetAll removes both.
	if err := fix.store.UpsertUserPref(ctx, store.UserPref{GuildID: "", UserID: userID, Provider: speech.ProviderOpenJTalk, VoiceID: speech.DefaultOpenJTalkVoiceID, SpeedScale: 1.0}); err != nil {
		t.Fatalf("seed global pref: %v", err)
	}
	if err := fix.store.UpsertUserPref(ctx, store.UserPref{GuildID: guildID, UserID: userID, Provider: speech.ProviderChibi, VoiceID: "yamato", SpeedScale: 1.0}); err != nil {
		t.Fatalf("seed guild pref: %v", err)
	}
	resetAllEv, resetAllResps := makeComponentEvent(t, interactionOpts{client: fix.client, guildID: guildID, userID: userID, customID: ttsui.CustomIDVoiceResetAll})
	fix.bot.handleComponent(resetAllEv)
	assertV2Update("voice reset all populated", *resetAllResps)
	if p1, err := fix.store.GetUserPref(ctx, "", userID); err != nil || p1 != nil {
		t.Fatalf("reset all must delete global pref, got %+v err=%v", p1, err)
	}
	if p2, err := fix.store.GetUserPref(ctx, guildID, userID); err != nil || p2 != nil {
		t.Fatalf("reset all must delete guild pref, got %+v err=%v", p2, err)
	}
}

func TestVoiceEditModalSubmitValidationAndScopeClearing(t *testing.T) {
	t.Parallel()
	fix := newTestBotFixture(t, nil, nil, nil)
	ctx := context.Background()
	const (
		guildID = "612001"
		userID  = "612010"
	)

	// Seed Open JTalk as current provider so step 1 exercises same-provider voice selection parsing inside modal.
	if err := fix.store.UpsertUserPref(ctx, store.UserPref{
		GuildID: "", UserID: userID, Provider: speech.ProviderOpenJTalk, VoiceID: speech.DefaultOpenJTalkVoiceID, SpeedScale: 1.0,
	}); err != nil {
		t.Fatalf("seed initial OJT pref: %v", err)
	}

	// 1. Valid guild-scoped submit updates voice + speed on same provider and responds with Ephemeral V2 card.
	guildModal, guildResps := makeModalSubmitEvent(t, interactionOpts{
		client:   fix.client,
		guildID:  guildID,
		userID:   userID,
		customID: ttsui.CustomIDModalVoiceEdit,
		modalComps: []discord.LayoutComponent{
			discord.NewLabel("provider", discord.RadioGroupComponent{CustomID: "provider", Value: testkit.Ptr(speech.ProviderOpenJTalk)}),
			discord.NewLabel("voice", discord.StringSelectMenuComponent{CustomID: "voice", Values: []string{"takumi_normal"}}),
			discord.NewLabel("speed", discord.TextInputComponent{CustomID: "speed", Value: "1.3"}),
			discord.NewLabel("pitch", discord.TextInputComponent{CustomID: "pitch", Value: "0.2"}),
			discord.NewLabel("scope", discord.RadioGroupComponent{CustomID: "scope", Value: testkit.Ptr("guild")}),
		},
	})
	fix.bot.handleModalSubmit(guildModal)
	if len(*guildResps) != 1 || (*guildResps)[0].respType != discord.InteractionResponseTypeCreateMessage {
		t.Fatalf("guild voice modal expected CreateMessage, got %+v", *guildResps)
	}
	testkit.AssertMessageCreateV2(t, (*guildResps)[0].data.(discord.MessageCreate), true)
	gp, err := fix.store.GetUserPref(ctx, guildID, userID)
	if err != nil || gp == nil || gp.VoiceID != "takumi_normal" || gp.SpeedScale != 1.3 {
		t.Fatalf("expected saved guild pref takumi_normal speed=1.3, got %+v err=%v", gp, err)
	}

	// 2. Switching to global scope AND Chibi provider saves global pref and clears guild override.
	// Attach a non-nil Message to exercise the UpdateMessage branch of respondModalCardUpdate.
	globalModal, globalResps := makeModalSubmitEvent(t, interactionOpts{
		client:   fix.client,
		guildID:  guildID,
		userID:   userID,
		customID: ttsui.CustomIDModalVoiceEdit,
		modalComps: []discord.LayoutComponent{
			discord.NewLabel("provider", discord.RadioGroupComponent{CustomID: "provider", Value: testkit.Ptr(speech.ProviderChibi)}),
			discord.NewLabel("speed", discord.TextInputComponent{CustomID: "speed", Value: "1.1"}),
			discord.NewLabel("pitch", discord.TextInputComponent{CustomID: "pitch", Value: "0.0"}),
			discord.NewLabel("scope", discord.RadioGroupComponent{CustomID: "scope", Value: testkit.Ptr("global")}),
		},
	})
	globalModal.Message = &discord.Message{}
	fix.bot.handleModalSubmit(globalModal)
	if len(*globalResps) != 1 || (*globalResps)[0].respType != discord.InteractionResponseTypeUpdateMessage {
		t.Fatalf("global voice modal with message expected UpdateMessage, got %+v", *globalResps)
	}
	testkit.AssertComponentsV2(t, *(*globalResps)[0].data.(discord.MessageUpdate).Components)
	if cleared, err := fix.store.GetUserPref(ctx, guildID, userID); err != nil || cleared != nil {
		t.Fatalf("saving global scope must clear previous guild override, got %+v err=%v", cleared, err)
	}
	glp, err := fix.store.GetUserPref(ctx, "", userID)
	if err != nil || glp == nil || glp.Provider != speech.ProviderChibi || glp.SpeedScale != 1.1 {
		t.Fatalf("expected saved global Chibi pref speed=1.1, got %+v err=%v", glp, err)
	}

	// 3. Invalid modal submissions (provider, speed, pitch, same-provider bad voice) must reply ephemerally without mutating DB.
	badCases := []struct {
		name  string
		comps []discord.LayoutComponent
	}{
		{
			name: "invalid provider",
			comps: []discord.LayoutComponent{
				discord.NewLabel("provider", discord.RadioGroupComponent{CustomID: "provider", Value: testkit.Ptr("invalid")}),
				discord.NewLabel("speed", discord.TextInputComponent{CustomID: "speed", Value: "1.0"}),
				discord.NewLabel("pitch", discord.TextInputComponent{CustomID: "pitch", Value: "0.0"}),
			},
		},
		{
			name: "out-of-range speed",
			comps: []discord.LayoutComponent{
				discord.NewLabel("speed", discord.TextInputComponent{CustomID: "speed", Value: "9.5"}),
				discord.NewLabel("pitch", discord.TextInputComponent{CustomID: "pitch", Value: "0.0"}),
			},
		},
		{
			name: "out-of-range pitch",
			comps: []discord.LayoutComponent{
				discord.NewLabel("speed", discord.TextInputComponent{CustomID: "speed", Value: "1.0"}),
				discord.NewLabel("pitch", discord.TextInputComponent{CustomID: "pitch", Value: "50.0"}),
			},
		},
		{
			name: "invalid voice for current Chibi provider",
			comps: []discord.LayoutComponent{
				discord.NewLabel("provider", discord.RadioGroupComponent{CustomID: "provider", Value: testkit.Ptr(speech.ProviderChibi)}),
				discord.NewLabel("voice", discord.StringSelectMenuComponent{CustomID: "voice", Values: []string{"no_such_voice"}}),
				discord.NewLabel("speed", discord.TextInputComponent{CustomID: "speed", Value: "1.0"}),
				discord.NewLabel("pitch", discord.TextInputComponent{CustomID: "pitch", Value: "0.0"}),
			},
		},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			ev, resps := makeModalSubmitEvent(t, interactionOpts{
				client:     fix.client,
				guildID:    guildID,
				userID:     userID,
				customID:   ttsui.CustomIDModalVoiceEdit,
				modalComps: tc.comps,
			})
			fix.bot.handleModalSubmit(ev)
			if len(*resps) != 1 || (*resps)[0].respType != discord.InteractionResponseTypeCreateMessage {
				t.Fatalf("%s expected 1 CreateMessage error response, got %+v", tc.name, *resps)
			}
			mc, ok := (*resps)[0].data.(discord.MessageCreate)
			if !ok || !mc.Flags.Has(discord.MessageFlagEphemeral) || mc.Content == "" {
				t.Fatalf("%s expected non-empty ephemeral error, got %+v", tc.name, (*resps)[0].data)
			}
		})
	}
	afterBad, err := fix.store.GetUserPref(ctx, "", userID)
	if err != nil || afterBad == nil || afterBad.Provider != speech.ProviderChibi || afterBad.SpeedScale != 1.1 {
		t.Fatalf("invalid voice modal submits must not mutate persisted pref: got %+v err=%v", afterBad, err)
	}

	// Ensure validateVoiceSetParams rejects non-finite / alpha on non-OJT with specific localized errors.
	nan := math.NaN()
	if _, _, err := validateVoiceSetParams(i18n.LocaleJA, speech.ProviderOpenJTalk, &nan, nil); err == nil || err.Error() != i18n.Catalog(i18n.LocaleJA).VoiceErrPitchFinite {
		t.Fatalf("NaN pitch error = %v, want %q", err, i18n.Catalog(i18n.LocaleJA).VoiceErrPitchFinite)
	}
	badAlpha := 0.5
	if _, _, err := validateVoiceSetParams(i18n.LocaleEN, speech.ProviderVoicevox, nil, &badAlpha); err == nil || !strings.Contains(err.Error(), "VOICEVOX") {
		t.Fatalf("VOICEVOX alpha error = %v, want VOICEVOX-specific error", err)
	}
	if _, _, err := validateVoiceSetParams(i18n.LocaleEN, speech.ProviderChibi, nil, &badAlpha); err == nil || !strings.Contains(err.Error(), "Chibi-TTS") {
		t.Fatalf("Chibi alpha error = %v, want Chibi-TTS-specific error", err)
	}
}
