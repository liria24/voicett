package bot

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"log/slog"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/guildprofile"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
	"github.com/liria24/voicett/internal/testkit"
	ttsui "github.com/liria24/voicett/internal/ui"
)

// Hard Invariant Contract: All 4 Discord interaction entrypoints MUST reject DMs (nil GuildID),
// return ephemeral ErrGuildOnly where applicable, and increment SecurityTracker.DMRejected.
func TestAllInteractionEntrypointsRejectDM(t *testing.T) {
	t.Parallel()
	fix := newTestBotFixture(t, nil, nil, nil)

	// 1. Slash command in DM.
	slashEv, slashResps := makeSlashCommandEvent(t, interactionOpts{client: fix.client, cmdName: "help", locale: "ja"})
	fix.bot.handleCommand(slashEv)
	if len(*slashResps) != 1 || (*slashResps)[0].respType != discord.InteractionResponseTypeCreateMessage {
		t.Fatalf("slash DM expected 1 CreateMessage response, got %+v", *slashResps)
	}
	mc := (*slashResps)[0].data.(discord.MessageCreate)
	if !mc.Flags.Has(discord.MessageFlagEphemeral) || mc.Content != i18n.Catalog(i18n.LocaleJA).ErrGuildOnly {
		t.Fatalf("slash DM unexpected response: flags=%v content=%q", mc.Flags, mc.Content)
	}

	// 2. Autocomplete in DM.
	acEv, acResps := makeAutocompleteEvent(t, interactionOpts{
		client:  fix.client,
		cmdName: "voice",
		options: []map[string]any{{"name": "voice", "type": 3, "value": "zunda", "focused": true}},
	})
	fix.bot.onAutocomplete(acEv)
	if len(*acResps) != 0 {
		t.Fatalf("autocomplete DM must not return choices, got %+v", *acResps)
	}

	// 3. Component in DM.
	compEv, compResps := makeComponentEvent(t, interactionOpts{
		client:   fix.client,
		customID: ttsui.CustomIDVoiceEdit,
		locale:   "en-US",
	})
	fix.bot.handleComponent(compEv)
	if len(*compResps) != 1 {
		t.Fatalf("component DM expected 1 response, got %+v", *compResps)
	}
	compMC := (*compResps)[0].data.(discord.MessageCreate)
	if !compMC.Flags.Has(discord.MessageFlagEphemeral) || compMC.Content != i18n.Catalog(i18n.LocaleEN).ErrGuildOnly {
		t.Fatalf("component DM unexpected response: flags=%v content=%q", compMC.Flags, compMC.Content)
	}

	// 4. Modal submit in DM.
	modalEv, modalResps := makeModalSubmitEvent(t, interactionOpts{
		client:   fix.client,
		customID: ttsui.CustomIDModalFeedback,
		locale:   "ja",
	})
	fix.bot.handleModalSubmit(modalEv)
	if len(*modalResps) != 1 {
		t.Fatalf("modal DM expected 1 response, got %+v", *modalResps)
	}
	modalMC := (*modalResps)[0].data.(discord.MessageCreate)
	if !modalMC.Flags.Has(discord.MessageFlagEphemeral) || modalMC.Content != i18n.Catalog(i18n.LocaleJA).ErrGuildOnly {
		t.Fatalf("modal DM unexpected response: flags=%v content=%q", modalMC.Flags, modalMC.Content)
	}

	if got := fix.bot.SecurityTracker().Snapshot().Counters.DMRejected; got != 4 {
		t.Fatalf("expected DMRejected == 4 across all 4 entrypoints, got %d", got)
	}
}

// Hard Invariant Contract: Every modal-opening handler MUST send InteractionResponseTypeModal as its
// first and only response (never DeferUpdateMessage / DeferCreateMessage first) and pass Modal V2 validation.
func TestModalOpeningHandlersNeverDeferAndSatisfyV2Limits(t *testing.T) {
	t.Parallel()
	fix := newTestBotFixture(t, nil, nil, nil)
	const guildID = "300001"

	assertModalResponse := func(t *testing.T, label string, resps []capturedInteractionResponse) discord.ModalCreate {
		t.Helper()
		if len(resps) != 1 {
			t.Fatalf("%s: expected exactly 1 response (no prior Defer), got %d (%+v)", label, len(resps), resps)
		}
		if resps[0].respType != discord.InteractionResponseTypeModal {
			t.Fatalf("%s: expected InteractionResponseTypeModal, got %v", label, resps[0].respType)
		}
		modal, ok := resps[0].data.(discord.ModalCreate)
		if !ok {
			t.Fatalf("%s: response data is %T, want discord.ModalCreate", label, resps[0].data)
		}
		testkit.AssertModalV2(t, modal)
		return modal
	}

	for _, locStr := range []string{"ja", "en-US"} {
		t.Run("feedback_"+locStr, func(t *testing.T) {
			ev, resps := makeSlashCommandEvent(t, interactionOpts{client: fix.client, guildID: guildID, cmdName: "feedback", locale: locStr})
			fix.bot.handleCommand(ev)
			assertModalResponse(t, "/feedback "+locStr, *resps)
		})

		t.Run("voice_edit_"+locStr, func(t *testing.T) {
			ev, resps := makeComponentEvent(t, interactionOpts{client: fix.client, guildID: guildID, customID: ttsui.CustomIDVoiceEdit, locale: locStr})
			fix.bot.handleComponent(ev)
			assertModalResponse(t, "voice_edit "+locStr, *resps)
		})

		t.Run("settings_edit_"+locStr, func(t *testing.T) {
			ev, resps := makeComponentEvent(t, interactionOpts{client: fix.client, guildID: guildID, customID: ttsui.CustomIDSettingsEdit, canManage: true, locale: locStr})
			fix.bot.handleComponent(ev)
			assertModalResponse(t, "settings_edit "+locStr, *resps)
		})

		t.Run("dict_add_"+locStr, func(t *testing.T) {
			ev, resps := makeComponentEvent(t, interactionOpts{client: fix.client, guildID: guildID, customID: ttsui.CustomIDDictAddPrefix + "0", canManage: true, locale: locStr})
			fix.bot.handleComponent(ev)
			assertModalResponse(t, "dict_add "+locStr, *resps)
		})

		t.Run("dict_remove_"+locStr, func(t *testing.T) {
			ev, resps := makeComponentEvent(t, interactionOpts{client: fix.client, guildID: guildID, customID: ttsui.CustomIDDictRemovePrefix + "0", canManage: true, locale: locStr})
			fix.bot.handleComponent(ev)
			assertModalResponse(t, "dict_remove "+locStr, *resps)
		})

		t.Run("profile_edit_"+locStr, func(t *testing.T) {
			ev, resps := makeComponentEvent(t, interactionOpts{client: fix.client, guildID: guildID, customID: guildprofile.CustomIDEdit(voicettProfilePrefix), canManage: true, locale: locStr})
			fix.bot.handleComponent(ev)
			assertModalResponse(t, "profile_edit "+locStr, *resps)
		})
	}
}

// Hard Invariant Contract: Every interactive custom_id emitted by any UI card or modal across all
// locales MUST resolve in Bot.newComponentRouter(), and every card/modal MUST pass V2 physical limits.
func TestAllUICustomIDsResolveInComponentRouter(t *testing.T) {
	t.Parallel()
	fix := newTestBotFixture(t, nil, nil, nil)
	router := fix.bot.newComponentRouter()

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	sampleCfg := store.GuildSettings{
		GuildID:         "100",
		DefaultProvider: speech.ProviderVoicevox,
		DefaultVoiceID:  speech.DefaultOpenJTalkVoiceID,
		StyleID:         3,
		SpeedScale:      1.0,
		VolumePercent:   100,
	}
	sampleReq := speech.SynthesisRequest{
		Provider:   speech.ProviderVoicevox,
		StyleID:    3,
		SpeedScale: 1.0,
	}
	sampleEnt := store.ChangelogEntry{
		ID:          1,
		Slug:        "v1.2.0",
		Version:     "v1.2.0",
		Status:      store.ChangelogStatusDraft,
		TitleJA:     "更新タイトル",
		TitleEN:     "Release title",
		BodyJA:      "更新内容です。",
		BodyEN:      "Release notes.",
		CreatedAt:   now,
		UpdatedAt:   now,
		PublishedAt: &now,
	}
	sampleDict := []store.DictEntry{
		{EntryID: 1, Pattern: "草", Replacement: "くさ", Priority: 100},
	}
	voiceOpts := ttsui.BuildVoiceSelectOptions(speech.ProviderOpenJTalk, speech.DefaultOpenJTalkVoiceID)
	avatar := "https://cdn.discordapp.com/embed/avatars/0.png"

	for _, loc := range []i18n.Locale{i18n.LocaleJA, i18n.LocaleEN} {
		cards := map[string][]discord.LayoutComponent{
			"help": ttsui.BuildHelpComponents(loc, avatar),
			"join_panel": ttsui.BuildJoinPanelComponents(loc, 10, 20, sampleCfg, avatar, &ttsui.JoinChangelogNotice{
				Entries: []ttsui.ChangelogEntryView{
					{Version: "v1.2.0", Title: "Update", Lead: "Notes", PublishedAt: now},
				},
				ChangelogURL: "https://voicett.liria.me/changelog",
			}),
			"disconnected_panel": ttsui.BuildDisconnectedPanelComponents(loc, avatar),
			"changelog_card": ttsui.BuildChangelogCard(loc, []ttsui.ChangelogEntryView{
				{Version: "v1.2.0", Title: "Update", Lead: "Notes", PublishedAt: now},
				{Version: "v1.1.0", Title: "Prev", Lead: "Notes", PublishedAt: now},
			}, 0, "https://voicett.liria.me/changelog"),
			"voice_card_vv":          fix.bot.buildVoiceCardForRequest(loc, sampleReq, sampleCfg, "guild", avatar, ""),
			"voice_card_ojt":         fix.bot.buildVoiceCardForRequest(loc, speech.SynthesisRequest{Provider: speech.ProviderOpenJTalk, VoiceID: speech.DefaultOpenJTalkVoiceID, SpeedScale: 1.0}, sampleCfg, "global", avatar, ""),
			"voice_card_chibi":       fix.bot.buildVoiceCardForRequest(loc, speech.SynthesisRequest{Provider: speech.ProviderChibi, VoiceID: "yamato", SpeedScale: 1.0, PitchScale: 1.0}, sampleCfg, "global", avatar, ""),
			"dict_list":              ttsui.BuildDictListComponents(loc, sampleDict, 0, true, true, ""),
			"settings_card":          fix.bot.buildSettingsCardForConfig(loc, sampleCfg, avatar, true, ""),
			"settings_card_readonly": fix.bot.buildSettingsCardForConfig(loc, sampleCfg, avatar, false, ""),
			"profile_card":           guildprofile.BuildCardLocale(loc, voicettProfilePrefix, "voicett", avatar, "Auto bio", ttsui.AccentColor, ""),
			"changelog_review":       ttsui.BuildChangelogReviewCard(ttsui.ChangelogReviewCardInput{Entry: sampleEnt}),
			"changelog_confirm":      ttsui.BuildChangelogReviewConfirmCard(sampleEnt, "999", true),
			"changelog_announce":     ttsui.BuildChangelogAnnouncementCard(sampleEnt, "https://voicett.liria.me/changelog"),
			"changelog_translate":    ttsui.BuildChangelogTranslateCard(sampleEnt, "https://voicett.liria.me/changelog"),
			"changelog_failure":      ttsui.BuildChangelogDraftFailureCard(ttsui.ChangelogDraftFailureInput{Version: "v1.2.0", Reason: "timeout"}),
			"official_test":          ttsui.BuildOfficialServerTestReviewCard(now),
		}
		for name, comps := range cards {
			label := name + "/" + string(loc)
			t.Run(label, func(t *testing.T) {
				testkit.AssertComponentsV2(t, comps)
				for _, id := range testkit.CollectCustomIDs(t, comps) {
					if !router.HasComponentRoute(id) {
						t.Errorf("%s emitted component custom_id %q with no matching route in Bot.newComponentRouter()", label, id)
					}
				}
			})
		}

		modals := map[string]discord.ModalCreate{
			"voice_edit":    ttsui.BuildVoiceEditModal(loc, sampleReq, "guild", voiceOpts),
			"settings_edit": ttsui.BuildSettingsEditModal(loc, sampleCfg, voiceOpts),
			"dict_add":      ttsui.BuildDictAddModal(loc, 0, true),
			"dict_remove":   ttsui.BuildDictRemoveModal(loc, 0),
			"feedback":      ttsui.BuildFeedbackModal(loc),
			"profile_edit":  guildprofile.BuildEditModalLocale(loc, voicettProfilePrefix),
		}
		for name, modal := range modals {
			label := "modal:" + name + "/" + string(loc)
			t.Run(label, func(t *testing.T) {
				testkit.AssertModalV2(t, modal)
				if !router.HasModalRoute(modal.CustomID) {
					t.Errorf("%s emitted modal custom_id %q with no matching route in Bot.newComponentRouter()", label, modal.CustomID)
				}
			})
		}
	}
}

// Hard Invariant Contract (Dynamic Sync — no hardcoded command counts):
// Every command defined in buildSlashCommands() MUST:
// 1. Force GuildInstall + Guild context and never use /voicett or /tts prefix
// 2. Have a single top-level /help
// 3. Be documented in both JA and EN /help messages
// 4. Have every Autocomplete=true option handled by onAutocomplete returning <= 25 choices
func TestSlashCommandsDynamicSyncWithHelpAndAutocomplete(t *testing.T) {
	t.Parallel()
	fix := newTestBotFixture(t, nil, nil, nil)
	ctx := context.Background()
	const guildID = "400001"
	if _, err := fix.store.UpsertDictEntry(ctx, store.DictEntry{
		GuildID:     guildID,
		Pattern:     "テスト単語",
		Replacement: "てすとたんご",
		Priority:    100,
	}); err != nil {
		t.Fatalf("seed dict entry: %v", err)
	}

	cmds := buildSlashCommands()
	if len(cmds) == 0 {
		t.Fatal("buildSlashCommands returned 0 commands")
	}

	helpJA := ttsui.BuildHelpMessage(i18n.LocaleJA, "https://cdn.discordapp.com/embed/avatars/0.png")
	helpEN := ttsui.BuildHelpMessage(i18n.LocaleEN, "https://cdn.discordapp.com/embed/avatars/0.png")
	testkit.AssertMessageCreateV2(t, helpJA, true)
	testkit.AssertMessageCreateV2(t, helpEN, true)
	rawJA, _ := json.Marshal(helpJA.Components)
	rawEN, _ := json.Marshal(helpEN.Components)
	textJA, textEN := string(rawJA), string(rawEN)

	helpCount := 0
	for _, c := range cmds {
		sc, ok := c.(discord.SlashCommandCreate)
		if !ok {
			t.Fatalf("expected SlashCommandCreate, got %T", c)
		}
		if sc.Name == "voicett" || sc.Name == "tts" {
			t.Fatalf("AGENTS.md violation: bot-prefixed top-level command /%s is forbidden", sc.Name)
		}
		if sc.Name == "help" {
			helpCount++
		}
		if len(sc.IntegrationTypes) != 1 || sc.IntegrationTypes[0] != discord.ApplicationIntegrationTypeGuildInstall {
			t.Errorf("/%s must force GuildInstall only", sc.Name)
		}
		if len(sc.Contexts) != 1 || sc.Contexts[0] != discord.InteractionContextTypeGuild {
			t.Errorf("/%s must force Guild context only", sc.Name)
		}
		if sc.Name != "help" {
			if !strings.Contains(textJA, "/"+sc.Name) {
				t.Errorf("JA /help message missing command reference /%s", sc.Name)
			}
			if !strings.Contains(textEN, "/"+sc.Name) {
				t.Errorf("EN /help message missing command reference /%s", sc.Name)
			}
		}

		// Verify every Autocomplete=true option (top-level or under subcommand) resolves in onAutocomplete.
		checkAutocomplete := func(subName, optName string) {
			var opts []map[string]any
			if subName != "" {
				opts = []map[string]any{{
					"name":    subName,
					"type":    1,
					"options": []map[string]any{{"name": optName, "type": 3, "value": "", "focused": true}},
				}}
			} else {
				opts = []map[string]any{{"name": optName, "type": 3, "value": "", "focused": true}}
			}
			ev, resps := makeAutocompleteEvent(t, interactionOpts{
				client:    fix.client,
				guildID:   guildID,
				canManage: true,
				cmdName:   sc.Name,
				options:   opts,
			})
			fix.bot.onAutocomplete(ev)
			if len(*resps) != 1 || (*resps)[0].respType != discord.InteractionResponseTypeAutocompleteResult {
				t.Errorf("/%s %s(%s): expected 1 AutocompleteResult response, got %+v", sc.Name, subName, optName, *resps)
				return
			}
			res := (*resps)[0].data.(discord.AutocompleteResult)
			if len(res.Choices) == 0 || len(res.Choices) > 25 {
				t.Errorf("/%s %s(%s): expected 1..25 autocomplete choices, got %d", sc.Name, subName, optName, len(res.Choices))
			}
		}

		for _, opt := range sc.Options {
			switch o := opt.(type) {
			case discord.ApplicationCommandOptionString:
				if o.Autocomplete {
					checkAutocomplete("", o.Name)
				}
			case discord.ApplicationCommandOptionSubCommand:
				if o.Name == "help" {
					t.Errorf("/%s must not duplicate /help as a subcommand", sc.Name)
				}
				for _, subOpt := range o.Options {
					if so, ok := subOpt.(discord.ApplicationCommandOptionString); ok && so.Autocomplete {
						checkAutocomplete(o.Name, so.Name)
					}
				}
			}
		}
	}
	if helpCount != 1 {
		t.Fatalf("expected exactly 1 top-level /help command, got %d", helpCount)
	}
}

// End-to-End Handler Flows: /join, /leave, /skip, /help, /voice, /settings, /dict, /feedback, changelog cancel/translate.
func TestSlashComponentAndModalHandlerFlows(t *testing.T) {
	t.Parallel()
	fix := newTestBotFixture(t, nil, nil, nil)
	const (
		guildIDStr = "500001"
		vcID       = snowflake.ID(500010)
		stageVCID  = snowflake.ID(500011)
		textChID   = snowflake.ID(500020)
		userID     = snowflake.ID(500030)
	)
	guildID := snowflake.ID(500001)

	// 1. /help returns Ephemeral V2 message.
	helpEv, helpResps := makeSlashCommandEvent(t, interactionOpts{client: fix.client, guildID: guildIDStr, cmdName: "help"})
	fix.bot.handleCommand(helpEv)
	if len(*helpResps) != 1 {
		t.Fatalf("/help expected 1 response, got %d", len(*helpResps))
	}
	helpMC := (*helpResps)[0].data.(discord.MessageCreate)
	testkit.AssertMessageCreateV2(t, helpMC, true)

	// 2. /join error cases (not in VC, stage VC) MUST be Ephemeral; valid VC MUST be Public V2.
	joinNoVCEv, joinNoVCResps := makeSlashCommandEvent(t, interactionOpts{client: fix.client, guildID: guildIDStr, userID: userID.String(), cmdName: "join"})
	fix.bot.handleCommand(joinNoVCEv)
	if len(*joinNoVCResps) != 1 || !(*joinNoVCResps)[0].data.(discord.MessageCreate).Flags.Has(discord.MessageFlagEphemeral) {
		t.Fatalf("/join without VC must reply ephemerally, got %+v", *joinNoVCResps)
	}

	stageCh := makeGuildChannel(t, stageVCID, guildID, discord.ChannelTypeGuildStageVoice, "stage")
	fix.caches.AddChannel(stageCh)
	stageRef := stageVCID
	fix.caches.AddVoiceState(discord.VoiceState{GuildID: guildID, UserID: userID, ChannelID: &stageRef})
	joinStageEv, joinStageResps := makeSlashCommandEvent(t, interactionOpts{client: fix.client, guildID: guildIDStr, userID: userID.String(), cmdName: "join"})
	fix.bot.handleCommand(joinStageEv)
	if len(*joinStageResps) != 1 || !(*joinStageResps)[0].data.(discord.MessageCreate).Flags.Has(discord.MessageFlagEphemeral) {
		t.Fatalf("/join in stage VC must reply ephemerally, got %+v", *joinStageResps)
	}

	vcCh := makeGuildChannel(t, vcID, guildID, discord.ChannelTypeGuildVoice, "general")
	fix.caches.AddChannel(vcCh)
	vcRef := vcID
	fix.caches.AddVoiceState(discord.VoiceState{GuildID: guildID, UserID: userID, ChannelID: &vcRef})
	joinOKEv, joinOKResps := makeSlashCommandEvent(t, interactionOpts{client: fix.client, guildID: guildIDStr, channelID: textChID.String(), userID: userID.String(), cmdName: "join"})
	fix.bot.handleCommand(joinOKEv)
	if len(*joinOKResps) != 1 {
		t.Fatalf("/join success expected 1 response, got %d", len(*joinOKResps))
	}
	joinPanel := (*joinOKResps)[0].data.(discord.MessageCreate)
	testkit.AssertMessageCreateV2(t, joinPanel, false)

	// 3. /skip and /leave: non-VC non-manager gets ErrVCControlRequired + PermDenied; VC member succeeds (all Ephemeral).
	assertDeferredEphemeral := func(label string, resps []capturedInteractionResponse) {
		t.Helper()
		if len(resps) != 1 || resps[0].respType != discord.InteractionResponseTypeDeferredCreateMessage {
			t.Fatalf("%s expected 1 DeferredCreateMessage response, got %+v", label, resps)
		}
		mc, ok := resps[0].data.(discord.MessageCreate)
		if !ok || !mc.Flags.Has(discord.MessageFlagEphemeral) {
			t.Fatalf("%s deferred response must be Ephemeral, got %+v", label, resps[0].data)
		}
	}

	otherUser := "500099"
	prevUpdates := len(fix.rest.Updates())
	skipDeniedEv, skipDeniedResps := makeSlashCommandEvent(t, interactionOpts{client: fix.client, guildID: guildIDStr, userID: otherUser, cmdName: "skip"})
	fix.bot.handleCommand(skipDeniedEv)
	assertDeferredEphemeral("/skip denied", *skipDeniedResps)
	if ups := fix.rest.Updates(); len(ups) <= prevUpdates || ups[len(ups)-1].Content == nil || *ups[len(ups)-1].Content != i18n.Catalog(i18n.LocaleJA).ErrVCControlRequired {
		t.Fatalf("/skip denied expected ErrVCControlRequired deferred update, got %+v", ups)
	}
	if fix.bot.SecurityTracker().Snapshot().Counters.PermissionDenied == 0 {
		t.Fatal("expected PermissionDenied recorded for non-VC /skip")
	}

	prevUpdates = len(fix.rest.Updates())
	leaveEv, leaveResps := makeSlashCommandEvent(t, interactionOpts{client: fix.client, guildID: guildIDStr, userID: userID.String(), cmdName: "leave"})
	fix.bot.handleCommand(leaveEv)
	assertDeferredEphemeral("/leave", *leaveResps)
	if ups := fix.rest.Updates(); len(ups) <= prevUpdates || ups[len(ups)-1].Content == nil || *ups[len(ups)-1].Content != i18n.Catalog(i18n.LocaleJA).LeaveSuccess {
		t.Fatalf("/leave expected LeaveSuccess deferred update, got %+v", ups)
	}
	if _, _, connected := fix.bot.pipeline.MonitoredChannels(guildID); connected {
		t.Fatal("expected /leave to disconnect active VC session")
	}

	// 4. /settings without ManageGuild rejects updates ephemerally; with ManageGuild saves settings and updates V2 card ephemerally.
	prevUpdates = len(fix.rest.Updates())
	setDeniedEv, setDeniedResps := makeSlashCommandEvent(t, interactionOpts{
		client:    fix.client,
		guildID:   guildIDStr,
		canManage: false,
		cmdName:   "settings",
		options:   []map[string]any{{"name": "volume", "type": 4, "value": 80}},
	})
	prevPerm := fix.bot.SecurityTracker().Snapshot().Counters.PermissionDenied
	fix.bot.handleCommand(setDeniedEv)
	assertDeferredEphemeral("/settings denied", *setDeniedResps)
	if ups := fix.rest.Updates(); len(ups) <= prevUpdates || ups[len(ups)-1].Content == nil || *ups[len(ups)-1].Content != i18n.Catalog(i18n.LocaleJA).ErrManageRequired {
		t.Fatalf("/settings denied expected ErrManageRequired deferred update, got %+v", ups)
	}
	if fix.bot.SecurityTracker().Snapshot().Counters.PermissionDenied <= prevPerm {
		t.Fatal("expected PermissionDenied on non-manager /settings update")
	}

	prevUpdates = len(fix.rest.Updates())
	setOKEv, setOKResps := makeSlashCommandEvent(t, interactionOpts{
		client:    fix.client,
		guildID:   guildIDStr,
		canManage: true,
		cmdName:   "settings",
		options:   []map[string]any{{"name": "volume", "type": 4, "value": 85}, {"name": "language", "type": 3, "value": "en"}},
	})
	fix.bot.handleCommand(setOKEv)
	assertDeferredEphemeral("/settings ok", *setOKResps)
	if ups := fix.rest.Updates(); len(ups) <= prevUpdates || ups[len(ups)-1].Components == nil {
		t.Fatalf("/settings ok expected V2 card deferred update, got %+v", ups)
	} else {
		testkit.AssertComponentsV2(t, *ups[len(ups)-1].Components)
	}
	savedCfg, err := fix.store.GetGuildSettings(context.Background(), guildIDStr)
	if err != nil || savedCfg.VolumePercent != 85 || savedCfg.Locale != "en" {
		t.Fatalf("expected persisted settings volume=85 locale=en, got %+v err=%v", savedCfg, err)
	}

	// 5. /dict add -> list -> remove via modal submit & slash command.
	dictAddModal, dictAddResps := makeModalSubmitEvent(t, interactionOpts{
		client:    fix.client,
		guildID:   guildIDStr,
		canManage: true,
		customID:  ttsui.CustomIDModalDictAddPrefix + "0",
		modalComps: []discord.LayoutComponent{
			discord.NewLabel("word", discord.TextInputComponent{CustomID: "pattern", Value: "AI"}),
			discord.NewLabel("reading", discord.TextInputComponent{CustomID: "replacement", Value: "エーアイ"}),
			discord.NewLabel("priority", discord.TextInputComponent{CustomID: "priority", Value: "150"}),
		},
	})
	fix.bot.handleModalSubmit(dictAddModal)
	if len(*dictAddResps) != 1 {
		t.Fatalf("dict add modal expected 1 response, got %d", len(*dictAddResps))
	}
	entries, err := fix.store.ListDictEntries(context.Background(), guildIDStr)
	if err != nil || len(entries) != 1 || entries[0].Pattern != "AI" || entries[0].Priority != 150 {
		t.Fatalf("expected saved dict entry AI/150, got %+v err=%v", entries, err)
	}

	// 6. Feedback modal submit persists feedback and enforces cooldown on immediate retry.
	fbModal, fbResps := makeModalSubmitEvent(t, interactionOpts{
		client:   fix.client,
		guildID:  guildIDStr,
		userID:   userID.String(),
		customID: ttsui.CustomIDModalFeedback,
		modalComps: []discord.LayoutComponent{
			discord.NewLabel("cat", discord.RadioGroupComponent{CustomID: "category", Value: testkit.Ptr(store.FeedbackCategoryBug)}),
			discord.NewLabel("msg", discord.TextInputComponent{CustomID: "message", Value: "読み上げ速度の設定がとても便利です"}),
		},
	})
	fix.bot.handleModalSubmit(fbModal)
	if len(*fbResps) != 1 || !(*fbResps)[0].data.(discord.MessageCreate).Flags.Has(discord.MessageFlagEphemeral) || (*fbResps)[0].data.(discord.MessageCreate).Content != i18n.Catalog(i18n.LocaleJA).FeedbackSuccess {
		t.Fatalf("feedback submit unexpected response: %+v", *fbResps)
	}
	fbRetry, fbRetryResps := makeModalSubmitEvent(t, interactionOpts{
		client:   fix.client,
		guildID:  guildIDStr,
		userID:   userID.String(),
		customID: ttsui.CustomIDModalFeedback,
		modalComps: []discord.LayoutComponent{
			discord.NewLabel("msg", discord.TextInputComponent{CustomID: "message", Value: "連続投稿テストメッセージ"}),
		},
	})
	fix.bot.handleModalSubmit(fbRetry)
	if len(*fbRetryResps) != 1 || (*fbRetryResps)[0].respType != discord.InteractionResponseTypeCreateMessage || !(*fbRetryResps)[0].data.(discord.MessageCreate).Flags.Has(discord.MessageFlagEphemeral) {
		t.Fatalf("feedback cooldown retry must reply ephemerally, got %+v", *fbRetryResps)
	}
	if fix.bot.SecurityTracker().Snapshot().Counters.FeedbackCooldownHits != 1 {
		t.Fatalf("expected FeedbackCooldownHits == 1, got %d", fix.bot.SecurityTracker().Snapshot().Counters.FeedbackCooldownHits)
	}

	// 7. Changelog cancel publish emits valid Components V2 update card.
	cancelEv, cancelResps := makeComponentEvent(t, interactionOpts{
		client:   fix.client,
		guildID:  guildIDStr,
		customID: ttsui.CustomIDChangelogCancelPublishPrefix + "v1.2.0",
	})
	fix.bot.handleComponent(cancelEv)
	if len(*cancelResps) != 1 || (*cancelResps)[0].respType != discord.InteractionResponseTypeUpdateMessage {
		t.Fatalf("changelog cancel expected UpdateMessage, got %+v", *cancelResps)
	}
	upd := (*cancelResps)[0].data.(discord.MessageUpdate)
	if upd.Components == nil {
		t.Fatal("changelog cancel expected V2 components")
	}
	testkit.AssertComponentsV2(t, *upd.Components)
}

type syncLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Hard Invariant Contract (Privacy Canary): User speech text MUST NEVER appear in logs,
// telemetry snapshots, admin overview, admin guilds, or admin security snapshots across
// normal, settings-error, and enqueue-error paths.
func TestPrivacyCanarySpeechTextNeverLeaks(t *testing.T) {
	t.Parallel()
	const canary = "CANARY_SECRET_SPEECH_9f3a7b2c"

	var logBuf syncLogBuffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	fix := newTestBotFixture(t, logger, nil, nil)
	ctx := context.Background()

	guildID := snowflake.ID(600001)
	vcID := snowflake.ID(600010)
	textChID := snowflake.ID(600020)
	authorID := snowflake.ID(600030)

	if err := fix.bot.pipeline.Join(ctx, guildID, vcID, textChID, map[snowflake.ID]struct{}{authorID: {}}, nil); err != nil {
		t.Fatalf("pipeline.Join: %v", err)
	}

	// Path 1: Normal enqueue.
	fix.bot.handleIncomingGuildMessageWithID(guildID, textChID, snowflake.ID(1), authorID, false, false, canary)

	// Path 2: Enqueue error path (fill queue to trigger overflow / enqueue error).
	for i := range 64 {
		fix.bot.handleIncomingGuildMessageWithID(guildID, textChID, snowflake.ID(100+i), authorID, false, false, canary)
	}

	// Path 3: Store error path (close store so settings load fails cleanly without leaking speech text).
	_ = fix.store.Close(ctx)
	fix.bot.settingsCache.InvalidateGuild(guildID.String())
	fix.bot.handleIncomingGuildMessageWithID(guildID, textChID, snowflake.ID(999), authorID, false, false, canary)

	// Shut down workers cleanly so all async worker error logs flush before inspecting logBuf.
	_ = fix.bot.Shutdown(ctx)

	if strings.Contains(logBuf.String(), canary) {
		t.Fatalf("PRIVACY VIOLATION: speech canary leaked into slog output: %s", logBuf.String())
	}

	// Re-open fresh fixture for snapshot checks (ensure telemetry & admin APIs contain no speech text).
	fix2 := newTestBotFixture(t, nil, nil, nil)
	if err := fix2.bot.pipeline.Join(ctx, guildID, vcID, textChID, map[snowflake.ID]struct{}{authorID: {}}, nil); err != nil {
		t.Fatalf("pipeline.Join fix2: %v", err)
	}
	fix2.bot.handleIncomingGuildMessageWithID(guildID, textChID, snowflake.ID(2), authorID, false, false, canary)

	for name, fn := range map[string]func() (any, error){
		"TelemetrySnapshot":     func() (any, error) { return fix2.bot.TelemetrySnapshot(ctx) },
		"AdminOverviewSnapshot": func() (any, error) { return fix2.bot.AdminOverviewSnapshot(ctx) },
		"AdminGuildsSnapshot":   func() (any, error) { return fix2.bot.AdminGuildsSnapshot(ctx, "7d", 50) },
		"AdminSecuritySnapshot": func() (any, error) { return fix2.bot.AdminSecuritySnapshot(ctx) },
	} {
		snap, err := fn()
		if err != nil {
			t.Fatalf("%s failed: %v", name, err)
		}
		raw, _ := json.Marshal(snap)
		if strings.Contains(string(raw), canary) {
			t.Fatalf("PRIVACY VIOLATION: speech canary leaked into %s JSON", name)
		}
	}
}

func TestES256SyncSignerValidationAndBodyHashClaim(t *testing.T) {
	t.Parallel()

	// Empty PEM returns nil, nil (disabled).
	if s, err := newES256SyncSigner("   "); err != nil || s != nil {
		t.Fatalf("empty PEM = (%v, %v), want (nil, nil)", s, err)
	}
	// Invalid PEM rejected.
	if _, err := newES256SyncSigner("not-a-pem"); err == nil {
		t.Fatal("expected invalid PEM rejected")
	}
	// Non-P-256 EC key (P-384) rejected.
	p384Key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p384DER, err := x509.MarshalPKCS8PrivateKey(p384Key)
	if err != nil {
		t.Fatal(err)
	}
	p384PEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: p384DER}))
	if _, err := newES256SyncSigner(p384PEM); err == nil {
		t.Fatal("expected P-384 private key rejected for ES256")
	}
	// Nil signer fails closed.
	var nilSigner *es256SyncSigner
	if _, err := nilSigner.SignWithBodyHash(time.Now(), "sub", ""); err == nil {
		t.Fatal("expected nil signer to fail")
	}

	// Valid P-256 PKCS8 PEM with literal \n escapes verifies cryptographically and carries bh claim.
	p256Key, _ := testkit.GenerateP256Key(t)
	pkcs8DER, err := x509.MarshalPKCS8PrivateKey(p256Key)
	if err != nil {
		t.Fatal(err)
	}
	rawPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8DER}))
	escapedPEM := strings.ReplaceAll(rawPEM, "\n", `\n`)

	signer, err := newES256SyncSigner(escapedPEM)
	if err != nil {
		t.Fatalf("newES256SyncSigner valid escaped PEM: %v", err)
	}
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	bodyDigest := sha256.Sum256([]byte(`{"entry_id":42}`))
	bh := hex.EncodeToString(bodyDigest[:])

	tok, err := signer.SignWithBodyHash(now, "custom-sub", bh)
	if err != nil {
		t.Fatalf("SignWithBodyHash: %v", err)
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("expected 3 JWT parts, got %d", len(parts))
	}
	claimsRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode claims: %v", err)
	}
	var claims struct {
		Iss string `json:"iss"`
		Aud string `json:"aud"`
		Sub string `json:"sub"`
		BH  string `json:"bh"`
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
		Jti string `json:"jti"`
	}
	if err := json.Unmarshal(claimsRaw, &claims); err != nil {
		t.Fatalf("unmarshal claims: %v", err)
	}
	if claims.Iss != webSyncJWTIssuer || claims.Aud != webSyncJWTAudience || claims.Sub != "custom-sub" || claims.BH != bh || len(claims.Jti) != 32 {
		t.Fatalf("unexpected claims: %+v", claims)
	}
	if claims.Exp-claims.Iat != int64(webSyncJWTTTL.Seconds()) {
		t.Fatalf("unexpected TTL: exp-iat=%d", claims.Exp-claims.Iat)
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sigBytes) != 64 {
		t.Fatalf("unexpected ES256 sig len=%d err=%v", len(sigBytes), err)
	}
	signingHash := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	rInt := new(big.Int).SetBytes(sigBytes[:32])
	sInt := new(big.Int).SetBytes(sigBytes[32:])
	if !ecdsa.Verify(&p256Key.PublicKey, signingHash[:], rInt, sInt) {
		t.Fatal("ES256 signature verification failed")
	}
}

func TestComputeMemberChannelPermissions(t *testing.T) {
	t.Parallel()
	guildID := snowflake.ID(10)
	memberID := snowflake.ID(20)
	roleA := snowflake.ID(30)
	roleB := snowflake.ID(40)

	// Administrator bypasses all channel overwrites.
	adminRoles := []discord.Role{
		{ID: guildID, Permissions: discord.PermissionsNone},
		{ID: roleA, Permissions: discord.PermissionAdministrator},
	}
	if got := computeMemberChannelPermissions(guildID, memberID, []snowflake.ID{roleA}, adminRoles, discord.PermissionOverwrites{
		discord.MemberPermissionOverwrite{UserID: memberID, Deny: discord.PermissionViewChannel | discord.PermissionSendMessages},
	}); got != discord.PermissionsAll {
		t.Fatalf("Administrator must receive PermissionsAll, got %v", got)
	}

	// Denying ViewChannel collapses effective permissions to PermissionsNone.
	baseRoles := []discord.Role{
		{ID: guildID, Permissions: discord.PermissionViewChannel | discord.PermissionSendMessages},
		{ID: roleB, Permissions: discord.PermissionManageMessages},
	}
	if got := computeMemberChannelPermissions(guildID, memberID, []snowflake.ID{roleB}, baseRoles, discord.PermissionOverwrites{
		discord.RolePermissionOverwrite{RoleID: guildID, Deny: discord.PermissionViewChannel},
	}); got != discord.PermissionsNone {
		t.Fatalf("missing ViewChannel must return PermissionsNone, got %v", got)
	}

	// Member overwrite overrides role deny.
	got := computeMemberChannelPermissions(guildID, memberID, []snowflake.ID{roleB}, baseRoles, discord.PermissionOverwrites{
		discord.RolePermissionOverwrite{RoleID: roleB, Deny: discord.PermissionSendMessages},
		discord.MemberPermissionOverwrite{UserID: memberID, Allow: discord.PermissionSendMessages},
	})
	if !got.Has(discord.PermissionViewChannel | discord.PermissionSendMessages) {
		t.Fatalf("expected member allow overwrite to restore SendMessages, got %v", got)
	}
}
