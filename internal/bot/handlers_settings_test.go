package bot

import (
	"context"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/liria24/voicett/internal/guildprofile"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/testkit"
	ttsui "github.com/liria24/voicett/internal/ui"
)

func TestSettingsComponentHandlersAuthAndPersistence(t *testing.T) {
	t.Parallel()
	fix := newTestBotFixture(t, nil, nil, nil)
	ctx := context.Background()
	const (
		guildID = "620001"
		userID  = "620010"
	)

	if err := fix.bot.catalog.UpdateFromSpeakers(ctx, []speech.Style{
		{ID: 3, SpeakerName: "ずんだもん", StyleName: "ノーマル"},
		{ID: 2, SpeakerName: "四国めたん", StyleName: "ノーマル"},
	}); err != nil {
		t.Fatalf("UpdateFromSpeakers: %v", err)
	}

	assertEphemeralError := func(label string, resps []capturedInteractionResponse, wantContent string) {
		t.Helper()
		if len(resps) != 1 || resps[0].respType != discord.InteractionResponseTypeCreateMessage {
			t.Fatalf("%s expected 1 CreateMessage response, got %+v", label, resps)
		}
		mc, ok := resps[0].data.(discord.MessageCreate)
		if !ok || !mc.Flags.Has(discord.MessageFlagEphemeral) {
			t.Fatalf("%s expected Ephemeral message, got %+v", label, resps[0].data)
		}
		if wantContent != "" && mc.Content != wantContent {
			t.Fatalf("%s content = %q, want %q", label, mc.Content, wantContent)
		}
		if wantContent == "" && mc.Content == "" {
			t.Fatalf("%s expected non-empty error content", label)
		}
	}

	// 1. Every settings component action MUST deny non-managers ephemerally and record PermissionDenied.
	deniedActions := []struct {
		name     string
		compType int
		customID string
		values   []string
	}{
		{"edit_open", int(discord.ComponentTypeButton), ttsui.CustomIDSettingsEdit, nil},
		{"open_profile", int(discord.ComponentTypeButton), ttsui.CustomIDSettingsOpenProfile, nil},
		{"toggle_provider", int(discord.ComponentTypeButton), ttsui.CustomIDSettingsToggleProvider, nil},
		{"select_provider", int(discord.ComponentTypeStringSelectMenu), ttsui.CustomIDSettingsSelectProvider, []string{speech.ProviderChibi}},
		{"select_voice", int(discord.ComponentTypeStringSelectMenu), ttsui.CustomIDSettingsSelectVoice, []string{"yamato"}},
		{"select_speaker", int(discord.ComponentTypeStringSelectMenu), ttsui.CustomIDSettingsSelectSpeaker, []string{"3"}},
	}
	for _, tc := range deniedActions {
		t.Run("denied/"+tc.name, func(t *testing.T) {
			before := fix.bot.SecurityTracker().Snapshot().Counters.PermissionDenied
			ev, resps := makeComponentEvent(t, interactionOpts{
				client:    fix.client,
				guildID:   guildID,
				userID:    userID,
				canManage: false,
				compType:  tc.compType,
				customID:  tc.customID,
				values:    tc.values,
			})
			fix.bot.handleComponent(ev)
			assertEphemeralError(tc.name, *resps, i18n.Catalog(i18n.LocaleJA).ErrManageRequired)
			if after := fix.bot.SecurityTracker().Snapshot().Counters.PermissionDenied; after <= before {
				t.Fatalf("%s expected PermissionDenied incremented (%d -> %d)", tc.name, before, after)
			}
		})
	}

	assertV2Update := func(label string, resps []capturedInteractionResponse) {
		t.Helper()
		if len(resps) != 1 || resps[0].respType != discord.InteractionResponseTypeUpdateMessage {
			t.Fatalf("%s expected 1 UpdateMessage, got %+v", label, resps)
		}
		upd, ok := resps[0].data.(discord.MessageUpdate)
		if !ok || upd.Components == nil {
			t.Fatalf("%s expected V2 components", label)
		}
		testkit.AssertComponentsV2(t, *upd.Components)
	}

	// 2. Manager: open profile returns Ephemeral V2 profile card.
	profEv, profResps := makeComponentEvent(t, interactionOpts{
		client:    fix.client,
		guildID:   guildID,
		userID:    userID,
		canManage: true,
		customID:  ttsui.CustomIDSettingsOpenProfile,
	})
	fix.bot.handleComponent(profEv)
	if len(*profResps) != 1 || (*profResps)[0].respType != discord.InteractionResponseTypeCreateMessage {
		t.Fatalf("open profile expected CreateMessage, got %+v", *profResps)
	}
	testkit.AssertMessageCreateV2(t, (*profResps)[0].data.(discord.MessageCreate), true)

	// 3. Manager: toggle provider persists next provider in DB.
	origCfg, err := fix.store.GetGuildSettings(ctx, guildID)
	if err != nil {
		t.Fatalf("GetGuildSettings initial: %v", err)
	}
	wantToggled := ttsui.NextProvider(origCfg.DefaultProvider)
	togEv, togResps := makeComponentEvent(t, interactionOpts{
		client:    fix.client,
		guildID:   guildID,
		userID:    userID,
		canManage: true,
		customID:  ttsui.CustomIDSettingsToggleProvider,
	})
	fix.bot.handleComponent(togEv)
	assertV2Update("settings toggle provider", *togResps)
	cfgAfterToggle, err := fix.store.GetGuildSettings(ctx, guildID)
	if err != nil || cfgAfterToggle.DefaultProvider != wantToggled {
		t.Fatalf("toggle provider persisted %q, want %q (err=%v)", cfgAfterToggle.DefaultProvider, wantToggled, err)
	}

	// Invalid provider select rejected ephemerally without mutating DB.
	badProvEv, badProvResps := makeComponentEvent(t, interactionOpts{
		client:    fix.client,
		guildID:   guildID,
		userID:    userID,
		canManage: true,
		compType:  int(discord.ComponentTypeStringSelectMenu),
		customID:  ttsui.CustomIDSettingsSelectProvider,
		values:    []string{"not_an_engine"},
	})
	fix.bot.handleComponent(badProvEv)
	assertEphemeralError("invalid provider select", *badProvResps, i18n.Catalog(i18n.LocaleJA).ErrInvalidProvider)

	// Select Chibi provider persists immediately.
	selChibiEv, selChibiResps := makeComponentEvent(t, interactionOpts{
		client:    fix.client,
		guildID:   guildID,
		userID:    userID,
		canManage: true,
		compType:  int(discord.ComponentTypeStringSelectMenu),
		customID:  ttsui.CustomIDSettingsSelectProvider,
		values:    []string{speech.ProviderChibi},
	})
	fix.bot.handleComponent(selChibiEv)
	assertV2Update("settings select provider chibi", *selChibiResps)
	cfgAfterChibi, err := fix.store.GetGuildSettings(ctx, guildID)
	if err != nil || cfgAfterChibi.DefaultProvider != speech.ProviderChibi {
		t.Fatalf("select provider chibi persisted %q (err=%v)", cfgAfterChibi.DefaultProvider, err)
	}

	// Select Chibi voice persists; invalid voice rejected ephemerally.
	selVoiceEv, selVoiceResps := makeComponentEvent(t, interactionOpts{
		client:    fix.client,
		guildID:   guildID,
		userID:    userID,
		canManage: true,
		compType:  int(discord.ComponentTypeStringSelectMenu),
		customID:  ttsui.CustomIDSettingsSelectVoice,
		values:    []string{"yamato"},
	})
	fix.bot.handleComponent(selVoiceEv)
	assertV2Update("settings select chibi voice", *selVoiceResps)
	cfg, err := fix.store.GetGuildSettings(ctx, guildID)
	if err != nil || cfg.DefaultProvider != speech.ProviderChibi || cfg.DefaultVoiceID != "yamato" {
		t.Fatalf("expected chibi/yamato persisted, got %+v err=%v", cfg, err)
	}

	badVoiceEv, badVoiceResps := makeComponentEvent(t, interactionOpts{
		client:    fix.client,
		guildID:   guildID,
		userID:    userID,
		canManage: true,
		compType:  int(discord.ComponentTypeStringSelectMenu),
		customID:  ttsui.CustomIDSettingsSelectVoice,
		values:    []string{"nonexistent_voice"},
	})
	fix.bot.handleComponent(badVoiceEv)
	assertEphemeralError("invalid voice select", *badVoiceResps, "")

	// Select speaker switches to VOICEVOX and persists style ID.
	selSpeakerEv, selSpeakerResps := makeComponentEvent(t, interactionOpts{
		client:    fix.client,
		guildID:   guildID,
		userID:    userID,
		canManage: true,
		compType:  int(discord.ComponentTypeStringSelectMenu),
		customID:  ttsui.CustomIDSettingsSelectSpeaker,
		values:    []string{"2"},
	})
	fix.bot.handleComponent(selSpeakerEv)
	assertV2Update("settings select speaker", *selSpeakerResps)
	cfg, err = fix.store.GetGuildSettings(ctx, guildID)
	if err != nil || cfg.DefaultProvider != speech.ProviderVoicevox || cfg.StyleID != 2 {
		t.Fatalf("expected voicevox style 2 persisted, got %+v err=%v", cfg, err)
	}
}

func TestSettingsEditModalSubmitValidationAndFlags(t *testing.T) {
	t.Parallel()
	fix := newTestBotFixture(t, nil, nil, nil)
	ctx := context.Background()
	const (
		guildID = "621001"
		userID  = "621010"
	)

	// 1. Non-manager submit MUST fail ephemerally with PermissionDenied.
	prevPerm := fix.bot.SecurityTracker().Snapshot().Counters.PermissionDenied
	deniedEv, deniedResps := makeModalSubmitEvent(t, interactionOpts{
		client:    fix.client,
		guildID:   guildID,
		userID:    userID,
		canManage: false,
		customID:  ttsui.CustomIDModalSettingsEdit,
		modalComps: []discord.LayoutComponent{
			discord.NewLabel("speed", discord.TextInputComponent{CustomID: "speed", Value: "1.0"}),
			discord.NewLabel("volume", discord.TextInputComponent{CustomID: "volume", Value: "100"}),
		},
	})
	fix.bot.handleModalSubmit(deniedEv)
	if len(*deniedResps) != 1 || (*deniedResps)[0].respType != discord.InteractionResponseTypeCreateMessage {
		t.Fatalf("non-manager settings modal expected 1 CreateMessage, got %+v", *deniedResps)
	}
	if mc, ok := (*deniedResps)[0].data.(discord.MessageCreate); !ok || !mc.Flags.Has(discord.MessageFlagEphemeral) || mc.Content != i18n.Catalog(i18n.LocaleJA).ErrManageRequired {
		t.Fatalf("non-manager settings modal unexpected reply: %+v", (*deniedResps)[0].data)
	}
	if fix.bot.SecurityTracker().Snapshot().Counters.PermissionDenied <= prevPerm {
		t.Fatal("expected PermissionDenied on non-manager settings modal submit")
	}

	// 2. Valid manager submit updates provider, speed, volume, and all 4 boolean options.
	okEv, okResps := makeModalSubmitEvent(t, interactionOpts{
		client:    fix.client,
		guildID:   guildID,
		userID:    userID,
		canManage: true,
		customID:  ttsui.CustomIDModalSettingsEdit,
		modalComps: []discord.LayoutComponent{
			discord.NewLabel("provider", discord.RadioGroupComponent{CustomID: "provider", Value: testkit.Ptr(speech.ProviderOpenJTalk)}),
			discord.NewLabel("voice", discord.StringSelectMenuComponent{CustomID: "voice", Values: []string{speech.DefaultOpenJTalkVoiceID}}),
			discord.NewLabel("speed", discord.TextInputComponent{CustomID: "speed", Value: "1.2"}),
			discord.NewLabel("volume", discord.TextInputComponent{CustomID: "volume", Value: "90"}),
			discord.NewLabel("options", discord.CheckboxGroupComponent{
				CustomID: "options",
				Values:   []string{"auto_assign", "vc_members_only"},
			}),
		},
	})
	okEv.Message = &discord.Message{}
	fix.bot.handleModalSubmit(okEv)
	if len(*okResps) != 1 || (*okResps)[0].respType != discord.InteractionResponseTypeUpdateMessage {
		t.Fatalf("valid settings modal expected UpdateMessage, got %+v", *okResps)
	}
	testkit.AssertComponentsV2(t, *(*okResps)[0].data.(discord.MessageUpdate).Components)

	saved, err := fix.store.GetGuildSettings(ctx, guildID)
	if err != nil {
		t.Fatalf("GetGuildSettings: %v", err)
	}
	if saved.SpeedScale != 1.2 || saved.VolumePercent != 90 || !saved.AutoAssignVoice || saved.AutoReadTextInVoice || !saved.ReadVCMembersOnly || saved.AllowMemberDict {
		t.Fatalf("unexpected saved guild settings from modal: %+v", saved)
	}

	// 3. Invalid inputs (provider, voice, speed, volume) reject ephemerally without changing stored settings.
	badInputs := []struct {
		name  string
		comps []discord.LayoutComponent
	}{
		{
			name: "invalid provider",
			comps: []discord.LayoutComponent{
				discord.NewLabel("provider", discord.RadioGroupComponent{CustomID: "provider", Value: testkit.Ptr("unknown")}),
				discord.NewLabel("speed", discord.TextInputComponent{CustomID: "speed", Value: "1.0"}),
				discord.NewLabel("volume", discord.TextInputComponent{CustomID: "volume", Value: "100"}),
			},
		},
		{
			name: "invalid voice",
			comps: []discord.LayoutComponent{
				discord.NewLabel("provider", discord.RadioGroupComponent{CustomID: "provider", Value: testkit.Ptr(speech.ProviderOpenJTalk)}),
				discord.NewLabel("voice", discord.StringSelectMenuComponent{CustomID: "voice", Values: []string{"bad_voice_id"}}),
				discord.NewLabel("speed", discord.TextInputComponent{CustomID: "speed", Value: "1.0"}),
				discord.NewLabel("volume", discord.TextInputComponent{CustomID: "volume", Value: "100"}),
			},
		},
		{
			name: "invalid speed",
			comps: []discord.LayoutComponent{
				discord.NewLabel("speed", discord.TextInputComponent{CustomID: "speed", Value: "99"}),
				discord.NewLabel("volume", discord.TextInputComponent{CustomID: "volume", Value: "100"}),
			},
		},
		{
			name: "invalid volume",
			comps: []discord.LayoutComponent{
				discord.NewLabel("speed", discord.TextInputComponent{CustomID: "speed", Value: "1.0"}),
				discord.NewLabel("volume", discord.TextInputComponent{CustomID: "volume", Value: "9999"}),
			},
		},
	}
	for _, tc := range badInputs {
		t.Run(tc.name, func(t *testing.T) {
			ev, resps := makeModalSubmitEvent(t, interactionOpts{
				client:     fix.client,
				guildID:    guildID,
				userID:     userID,
				canManage:  true,
				customID:   ttsui.CustomIDModalSettingsEdit,
				modalComps: tc.comps,
			})
			fix.bot.handleModalSubmit(ev)
			if len(*resps) != 1 || (*resps)[0].respType != discord.InteractionResponseTypeCreateMessage {
				t.Fatalf("%s expected 1 CreateMessage error, got %+v", tc.name, *resps)
			}
			mc, ok := (*resps)[0].data.(discord.MessageCreate)
			if !ok || !mc.Flags.Has(discord.MessageFlagEphemeral) || mc.Content == "" {
				t.Fatalf("%s expected non-empty ephemeral error, got %+v", tc.name, (*resps)[0].data)
			}
		})
	}
	afterBad, err := fix.store.GetGuildSettings(ctx, guildID)
	if err != nil || afterBad.SpeedScale != saved.SpeedScale || afterBad.VolumePercent != saved.VolumePercent || afterBad.DefaultProvider != saved.DefaultProvider {
		t.Fatalf("invalid settings modal submits must not mutate DB: before=%+v after=%+v err=%v", saved, afterBad, err)
	}
}

func TestSettingsSlashCommandOptionsAndProfileCommand(t *testing.T) {
	t.Parallel()
	fix := newTestBotFixture(t, nil, nil, nil)
	ctx := context.Background()
	const (
		guildID = "622001"
		userID  = "622010"
	)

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

	// 1. /settings without options renders V2 card ephemerally for both read-only and manager callers.
	for _, canManage := range []bool{false, true} {
		prevUpdates := len(fix.rest.Updates())
		viewEv, viewResps := makeSlashCommandEvent(t, interactionOpts{
			client:    fix.client,
			guildID:   guildID,
			userID:    userID,
			canManage: canManage,
			cmdName:   "settings",
		})
		fix.bot.handleCommand(viewEv)
		assertDeferredEphemeral("/settings view", *viewResps)
		if ups := fix.rest.Updates(); len(ups) <= prevUpdates || ups[len(ups)-1].Components == nil {
			t.Fatalf("/settings view (canManage=%v) expected V2 card update, got %+v", canManage, ups)
		} else {
			testkit.AssertComponentsV2(t, *ups[len(ups)-1].Components)
		}
	}

	// 2. /settings with full option set persists every field and responds with V2 card.
	prevUpdates := len(fix.rest.Updates())
	allOptsEv, allOptsResps := makeSlashCommandEvent(t, interactionOpts{
		client:    fix.client,
		guildID:   guildID,
		userID:    userID,
		canManage: true,
		cmdName:   "settings",
		options: []map[string]any{
			{"name": "provider", "type": 3, "value": speech.ProviderChibi},
			{"name": "voice", "type": 3, "value": "yamato"},
			{"name": "speed", "type": 10, "value": 1.15},
			{"name": "volume", "type": 4, "value": 75},
			{"name": "auto_assign", "type": 5, "value": true},
			{"name": "auto_read_text_in_voice", "type": 5, "value": false},
			{"name": "vc_members_only", "type": 5, "value": true},
			{"name": "allow_member_dict", "type": 5, "value": false},
			{"name": "language", "type": 3, "value": "ja"},
		},
	})
	fix.bot.handleCommand(allOptsEv)
	assertDeferredEphemeral("/settings full update", *allOptsResps)
	if ups := fix.rest.Updates(); len(ups) <= prevUpdates || ups[len(ups)-1].Components == nil {
		t.Fatalf("/settings full update expected V2 card update, got %+v", ups)
	} else {
		testkit.AssertComponentsV2(t, *ups[len(ups)-1].Components)
	}
	cfg, err := fix.store.GetGuildSettings(ctx, guildID)
	if err != nil {
		t.Fatalf("GetGuildSettings: %v", err)
	}
	if cfg.DefaultProvider != speech.ProviderChibi || cfg.DefaultVoiceID != "yamato" || cfg.SpeedScale != 1.15 ||
		cfg.VolumePercent != 75 || !cfg.AutoAssignVoice || cfg.AutoReadTextInVoice || !cfg.ReadVCMembersOnly ||
		cfg.AllowMemberDict || cfg.Locale != "ja" {
		t.Fatalf("unexpected persisted /settings config: %+v", cfg)
	}

	// 3. /settings rejects invalid provider, speed, volume, and language ephemerally without mutating DB.
	m := i18n.Catalog(i18n.LocaleJA)
	for _, tc := range []struct {
		opt     map[string]any
		wantErr string
	}{
		{map[string]any{"name": "provider", "type": 3, "value": "bad"}, m.SettingsErrProvider},
		{map[string]any{"name": "speed", "type": 10, "value": 50.0}, ""},
		{map[string]any{"name": "volume", "type": 4, "value": 999}, ""},
		{map[string]any{"name": "language", "type": 3, "value": "zz"}, m.ErrInvalidLanguage},
	} {
		prev := len(fix.rest.Updates())
		ev, resps := makeSlashCommandEvent(t, interactionOpts{
			client:    fix.client,
			guildID:   guildID,
			userID:    userID,
			canManage: true,
			cmdName:   "settings",
			options:   []map[string]any{tc.opt},
		})
		fix.bot.handleCommand(ev)
		assertDeferredEphemeral("/settings invalid option", *resps)
		ups := fix.rest.Updates()
		if len(ups) <= prev || ups[len(ups)-1].Content == nil || *ups[len(ups)-1].Content == "" {
			t.Fatalf("/settings bad option %v expected error text update", tc.opt)
		}
		if tc.wantErr != "" && *ups[len(ups)-1].Content != tc.wantErr {
			t.Fatalf("/settings bad option %v content = %q, want %q", tc.opt, *ups[len(ups)-1].Content, tc.wantErr)
		}
	}
	if cfgAfter, err := fix.store.GetGuildSettings(ctx, guildID); err != nil ||
		cfgAfter.DefaultProvider != speech.ProviderChibi || cfgAfter.SpeedScale != 1.15 ||
		cfgAfter.VolumePercent != 75 || cfgAfter.Locale != "ja" {
		t.Fatalf("invalid /settings options must not mutate DB: %+v err=%v", cfgAfter, err)
	}

	// 4. /profile slash command: non-manager denied + recorded; manager gets Ephemeral V2 card.
	prevPerm := fix.bot.SecurityTracker().Snapshot().Counters.PermissionDenied
	profDeniedEv, profDeniedResps := makeSlashCommandEvent(t, interactionOpts{
		client:    fix.client,
		guildID:   guildID,
		userID:    userID,
		canManage: false,
		cmdName:   "profile",
	})
	fix.bot.handleCommand(profDeniedEv)
	if len(*profDeniedResps) != 1 || (*profDeniedResps)[0].respType != discord.InteractionResponseTypeCreateMessage {
		t.Fatalf("/profile non-manager expected CreateMessage, got %+v", *profDeniedResps)
	}
	if mc, ok := (*profDeniedResps)[0].data.(discord.MessageCreate); !ok || !mc.Flags.Has(discord.MessageFlagEphemeral) || mc.Content != m.ErrManageRequired {
		t.Fatalf("/profile non-manager unexpected denial: %+v", (*profDeniedResps)[0].data)
	}
	if fix.bot.SecurityTracker().Snapshot().Counters.PermissionDenied <= prevPerm {
		t.Fatal("expected PermissionDenied on non-manager /profile")
	}

	profOKEv, profOKResps := makeSlashCommandEvent(t, interactionOpts{
		client:    fix.client,
		guildID:   guildID,
		userID:    userID,
		canManage: true,
		cmdName:   "profile",
	})
	fix.bot.handleCommand(profOKEv)
	if len(*profOKResps) != 1 || (*profOKResps)[0].respType != discord.InteractionResponseTypeCreateMessage {
		t.Fatalf("/profile manager expected 1 CreateMessage, got %+v", *profOKResps)
	}
	testkit.AssertMessageCreateV2(t, (*profOKResps)[0].data.(discord.MessageCreate), true)

	// 5. Profile modal submit by non-manager records PermissionDenied and replies ephemerally.
	prevPerm = fix.bot.SecurityTracker().Snapshot().Counters.PermissionDenied
	profModalEv, profModalResps := makeModalSubmitEvent(t, interactionOpts{
		client:    fix.client,
		guildID:   guildID,
		userID:    userID,
		canManage: false,
		customID:  guildprofile.CustomIDModal(voicettProfilePrefix),
		modalComps: []discord.LayoutComponent{
			discord.NewLabel("nick", discord.TextInputComponent{CustomID: "nick", Value: "custom"}),
		},
	})
	fix.bot.handleModalSubmit(profModalEv)
	if len(*profModalResps) != 1 || (*profModalResps)[0].respType != discord.InteractionResponseTypeCreateMessage {
		t.Fatalf("profile modal non-manager expected CreateMessage, got %+v", *profModalResps)
	}
	if mc, ok := (*profModalResps)[0].data.(discord.MessageCreate); !ok || !mc.Flags.Has(discord.MessageFlagEphemeral) || mc.Content != m.ErrManageRequired {
		t.Fatalf("profile modal non-manager unexpected denial: %+v", (*profModalResps)[0].data)
	}
	if fix.bot.SecurityTracker().Snapshot().Counters.PermissionDenied <= prevPerm {
		t.Fatal("expected PermissionDenied on non-manager profile modal submit")
	}
}
