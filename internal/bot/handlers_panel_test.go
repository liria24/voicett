package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/store"
	"github.com/liria24/voicett/internal/testkit"
	ttsui "github.com/liria24/voicett/internal/ui"
)

func TestJoinPanelControlAndViewerButtons(t *testing.T) {
	t.Parallel()
	fix := newTestBotFixture(t, nil, nil, nil)
	ctx := context.Background()
	const (
		guildIDStr = "630001"
		vcID       = snowflake.ID(630010)
		textChID   = snowflake.ID(630020)
		memberID   = snowflake.ID(630030)
		outsiderID = "630099"
	)
	guildID := snowflake.ID(630001)
	mJA := i18n.Catalog(i18n.LocaleJA)

	assertEphemeralText := func(label string, resps []capturedInteractionResponse, want string) {
		t.Helper()
		if len(resps) != 1 || resps[0].respType != discord.InteractionResponseTypeCreateMessage {
			t.Fatalf("%s expected 1 CreateMessage, got %+v", label, resps)
		}
		mc, ok := resps[0].data.(discord.MessageCreate)
		if !ok || !mc.Flags.Has(discord.MessageFlagEphemeral) || mc.Content != want {
			t.Fatalf("%s expected ephemeral %q, got %+v", label, want, resps[0].data)
		}
	}

	// Seed 3 published changelog entries for changelog viewer + pagination buttons.
	now := time.Now().UTC().Truncate(time.Second)
	for i, ver := range []string{"v1.3.0", "v1.2.0", "v1.1.0"} {
		_, err := fix.store.CreateChangelog(ctx, store.ChangelogUpsertInput{
			Slug:    ver,
			Version: ver,
			Status:  store.ChangelogStatusPublished,
			TitleJA: "アップデート " + ver,
			TitleEN: "Update " + ver,
			BodyJA:  "変更内容 " + ver,
			BodyEN:  "Release notes " + ver,
		}, now.Add(-time.Duration(i)*time.Hour))
		if err != nil {
			t.Fatalf("seed changelog %s: %v", ver, err)
		}
	}

	// Join VC so active session exists; verify public V2 join panel.
	vcCh := makeGuildChannel(t, vcID, guildID, discord.ChannelTypeGuildVoice, "general")
	fix.caches.AddChannel(vcCh)
	vcRef := vcID
	fix.caches.AddVoiceState(discord.VoiceState{GuildID: guildID, UserID: memberID, ChannelID: &vcRef})
	joinEv, joinResps := makeSlashCommandEvent(t, interactionOpts{
		client:    fix.client,
		guildID:   guildIDStr,
		channelID: textChID.String(),
		userID:    memberID.String(),
		cmdName:   "join",
	})
	fix.bot.handleCommand(joinEv)
	if len(*joinResps) != 1 || (*joinResps)[0].respType != discord.InteractionResponseTypeCreateMessage {
		t.Fatalf("/join expected 1 CreateMessage, got %+v", *joinResps)
	}
	testkit.AssertMessageCreateV2(t, (*joinResps)[0].data.(discord.MessageCreate), false)

	// 1. Skip & SkipAll: non-VC outsider denied ephemerally with PermissionDenied; VC member succeeds ephemerally.
	for _, tc := range []struct {
		cid     string
		wantMsg string
	}{
		{ttsui.CustomIDJoinSkip, mJA.SkipCurrentSuccess},
		{ttsui.CustomIDJoinSkipAll, mJA.SkipAllSuccess},
	} {
		prevPerm := fix.bot.SecurityTracker().Snapshot().Counters.PermissionDenied
		ev, resps := makeComponentEvent(t, interactionOpts{client: fix.client, guildID: guildIDStr, userID: outsiderID, customID: tc.cid})
		fix.bot.handleComponent(ev)
		assertEphemeralText(tc.cid+" outsider", *resps, mJA.ErrVCControlRequired)
		if fix.bot.SecurityTracker().Snapshot().Counters.PermissionDenied <= prevPerm {
			t.Fatalf("%s outsider expected PermissionDenied incremented", tc.cid)
		}

		okEv, okResps := makeComponentEvent(t, interactionOpts{client: fix.client, guildID: guildIDStr, userID: memberID.String(), customID: tc.cid})
		fix.bot.handleComponent(okEv)
		assertEphemeralText(tc.cid+" member", *okResps, tc.wantMsg)
	}

	// 2. Viewer buttons (Voice / Dict / Settings / Changelog / Help) all reply with Ephemeral valid V2 cards.
	for _, cid := range []string{
		ttsui.CustomIDJoinOpenVoice,
		ttsui.CustomIDJoinOpenDict,
		ttsui.CustomIDJoinOpenSettings,
		ttsui.CustomIDJoinOpenChangelog,
		ttsui.CustomIDJoinOpenHelp,
	} {
		ev, resps := makeComponentEvent(t, interactionOpts{client: fix.client, guildID: guildIDStr, userID: memberID.String(), customID: cid})
		fix.bot.handleComponent(ev)
		if len(*resps) != 1 || (*resps)[0].respType != discord.InteractionResponseTypeCreateMessage {
			t.Fatalf("%s expected 1 CreateMessage, got %+v", cid, *resps)
		}
		testkit.AssertMessageCreateV2(t, (*resps)[0].data.(discord.MessageCreate), true)
	}

	// 3. Changelog pagination button (valid page and non-numeric fallback) updates card cleanly.
	for _, cid := range []string{ttsui.CustomIDChangelogPagePrefix + "1", ttsui.CustomIDChangelogPagePrefix + "invalid"} {
		ev, resps := makeComponentEvent(t, interactionOpts{client: fix.client, guildID: guildIDStr, userID: memberID.String(), customID: cid})
		fix.bot.handleComponent(ev)
		if len(*resps) != 1 || (*resps)[0].respType != discord.InteractionResponseTypeUpdateMessage {
			t.Fatalf("%s expected UpdateMessage, got %+v", cid, *resps)
		}
		testkit.AssertComponentsV2(t, *(*resps)[0].data.(discord.MessageUpdate).Components)
	}

	// 4. Panel Leave button: outsider denied; VC member defers update, leaves VC, and posts disconnected V2 panel.
	prevPerm := fix.bot.SecurityTracker().Snapshot().Counters.PermissionDenied
	leaveDeniedEv, leaveDeniedResps := makeComponentEvent(t, interactionOpts{client: fix.client, guildID: guildIDStr, userID: outsiderID, customID: ttsui.CustomIDJoinLeave})
	fix.bot.handleComponent(leaveDeniedEv)
	assertEphemeralText("panel leave outsider", *leaveDeniedResps, mJA.ErrVCControlRequired)
	if fix.bot.SecurityTracker().Snapshot().Counters.PermissionDenied <= prevPerm {
		t.Fatal("expected PermissionDenied on outsider panel leave")
	}

	prevUpdates := len(fix.rest.Updates())
	leaveOKEv, leaveOKResps := makeComponentEvent(t, interactionOpts{client: fix.client, guildID: guildIDStr, userID: memberID.String(), customID: ttsui.CustomIDJoinLeave})
	fix.bot.handleComponent(leaveOKEv)
	if len(*leaveOKResps) != 1 || (*leaveOKResps)[0].respType != discord.InteractionResponseTypeDeferredUpdateMessage {
		t.Fatalf("panel leave expected DeferredUpdateMessage, got %+v", *leaveOKResps)
	}
	if _, _, connected := fix.bot.pipeline.MonitoredChannels(guildID); connected {
		t.Fatal("panel leave must disconnect active VC session")
	}
	if ups := fix.rest.Updates(); len(ups) <= prevUpdates || ups[len(ups)-1].Components == nil {
		t.Fatalf("panel leave expected disconnected V2 panel update, got %+v", ups)
	} else {
		testkit.AssertComponentsV2(t, *ups[len(ups)-1].Components)
	}

	// 5. After disconnect: Skip and non-manager Leave report ErrNotConnected ephemerally.
	for _, cid := range []string{ttsui.CustomIDJoinSkip, ttsui.CustomIDJoinLeave} {
		ev, resps := makeComponentEvent(t, interactionOpts{client: fix.client, guildID: guildIDStr, userID: memberID.String(), customID: cid})
		fix.bot.handleComponent(ev)
		assertEphemeralText(cid+" disconnected", *resps, mJA.ErrNotConnected)
	}
}

func TestDictSlashCommandsAndComponentFlows(t *testing.T) {
	t.Parallel()
	fix := newTestBotFixture(t, nil, nil, nil)
	ctx := context.Background()
	const (
		guildID = "631001"
		userID  = "631010"
	)
	mJA := i18n.Catalog(i18n.LocaleJA)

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
	assertEphemeralText := func(label string, resps []capturedInteractionResponse, want string) {
		t.Helper()
		if len(resps) != 1 || resps[0].respType != discord.InteractionResponseTypeCreateMessage {
			t.Fatalf("%s expected 1 CreateMessage, got %+v", label, resps)
		}
		mc, ok := resps[0].data.(discord.MessageCreate)
		if !ok || !mc.Flags.Has(discord.MessageFlagEphemeral) || mc.Content != want {
			t.Fatalf("%s expected ephemeral %q, got %+v", label, want, resps[0].data)
		}
	}

	// 1. /dict add persists two entries; /dict list returns deferred ephemeral V2 card; unknown subcommand rejected.
	for _, pair := range [][2]string{{"GitHub", "ぎっとはぶ"}, {"Rust", "らすと"}} {
		prevUpdates := len(fix.rest.Updates())
		addEv, addResps := makeSlashCommandEvent(t, interactionOpts{
			client:    fix.client,
			guildID:   guildID,
			userID:    userID,
			canManage: true,
			cmdName:   "dict",
			options: []map[string]any{{
				"name": "add",
				"type": 1,
				"options": []map[string]any{
					{"name": "word", "type": 3, "value": pair[0]},
					{"name": "reading", "type": 3, "value": pair[1]},
				},
			}},
		})
		fix.bot.handleCommand(addEv)
		assertDeferredEphemeral("/dict add "+pair[0], *addResps)
		if ups := fix.rest.Updates(); len(ups) <= prevUpdates || ups[len(ups)-1].Content == nil || !strings.Contains(*ups[len(ups)-1].Content, pair[0]) {
			t.Fatalf("/dict add %s expected confirmation update, got %+v", pair[0], ups)
		}
	}
	seeded, err := fix.store.ListDictEntries(ctx, guildID)
	if err != nil || len(seeded) != 2 {
		t.Fatalf("expected 2 persisted dict entries after /dict add, got %+v err=%v", seeded, err)
	}

	prevUpdates := len(fix.rest.Updates())
	listEv, listResps := makeSlashCommandEvent(t, interactionOpts{
		client:    fix.client,
		guildID:   guildID,
		userID:    userID,
		canManage: true,
		cmdName:   "dict",
		options:   []map[string]any{{"name": "list", "type": 1}},
	})
	fix.bot.handleCommand(listEv)
	assertDeferredEphemeral("/dict list", *listResps)
	if ups := fix.rest.Updates(); len(ups) <= prevUpdates || ups[len(ups)-1].Components == nil {
		t.Fatalf("/dict list expected V2 card update, got %+v", ups)
	} else {
		testkit.AssertComponentsV2(t, *ups[len(ups)-1].Components)
	}

	prevUpdates = len(fix.rest.Updates())
	unknownSubEv, unknownSubResps := makeSlashCommandEvent(t, interactionOpts{
		client:    fix.client,
		guildID:   guildID,
		userID:    userID,
		canManage: true,
		cmdName:   "dict",
		options:   []map[string]any{{"name": "bogus", "type": 1}},
	})
	fix.bot.handleCommand(unknownSubEv)
	assertDeferredEphemeral("/dict bogus", *unknownSubResps)
	if ups := fix.rest.Updates(); len(ups) <= prevUpdates || ups[len(ups)-1].Content == nil || *ups[len(ups)-1].Content != mJA.ErrUnsupportedSubcmd {
		t.Fatalf("/dict bogus expected ErrUnsupportedSubcmd, got %+v", ups)
	}

	// 2. Dict page and refresh buttons update card cleanly (refresh includes DictNoticeRefreshed).
	for _, tc := range []struct {
		cid        string
		wantNotice string
	}{
		{ttsui.CustomIDDictPagePrefix + "0", ""},
		{ttsui.CustomIDDictRefreshPrefix + "0", mJA.DictNoticeRefreshed},
		{ttsui.CustomIDDictPagePrefix + "bad", ""},
	} {
		ev, resps := makeComponentEvent(t, interactionOpts{client: fix.client, guildID: guildID, userID: userID, canManage: true, customID: tc.cid})
		fix.bot.handleComponent(ev)
		if len(*resps) != 1 || (*resps)[0].respType != discord.InteractionResponseTypeUpdateMessage {
			t.Fatalf("%s expected UpdateMessage, got %+v", tc.cid, *resps)
		}
		upd := (*resps)[0].data.(discord.MessageUpdate)
		testkit.AssertComponentsV2(t, *upd.Components)
		if tc.wantNotice != "" {
			raw, _ := json.Marshal(*upd.Components)
			if !strings.Contains(string(raw), tc.wantNotice) {
				t.Fatalf("%s expected notice %q in updated card", tc.cid, tc.wantNotice)
			}
		}
	}

	// 3. Manager adds a regex entry via dict add modal; invalid priority is rejected ephemerally.
	badPrioEv, badPrioResps := makeModalSubmitEvent(t, interactionOpts{
		client:    fix.client,
		guildID:   guildID,
		userID:    userID,
		canManage: true,
		customID:  ttsui.CustomIDModalDictAddPrefix + "0",
		modalComps: []discord.LayoutComponent{
			discord.NewLabel("pattern", discord.TextInputComponent{CustomID: "pattern", Value: "test"}),
			discord.NewLabel("replacement", discord.TextInputComponent{CustomID: "replacement", Value: "てすと"}),
			discord.NewLabel("priority", discord.TextInputComponent{CustomID: "priority", Value: "9999"}),
		},
	})
	fix.bot.handleModalSubmit(badPrioEv)
	assertEphemeralText("out-of-range priority", *badPrioResps, mJA.DictErrPriorityRange)

	regexAddEv, regexAddResps := makeModalSubmitEvent(t, interactionOpts{
		client:    fix.client,
		guildID:   guildID,
		userID:    userID,
		canManage: true,
		customID:  ttsui.CustomIDModalDictAddPrefix + "0",
		modalComps: []discord.LayoutComponent{
			discord.NewLabel("pattern", discord.TextInputComponent{CustomID: "pattern", Value: `w{3,}`}),
			discord.NewLabel("replacement", discord.TextInputComponent{CustomID: "replacement", Value: "わらわら"}),
			discord.NewLabel("is_regex", discord.CheckboxComponent{CustomID: "is_regex", Value: true}),
			discord.NewLabel("priority", discord.TextInputComponent{CustomID: "priority", Value: "200"}),
		},
	})
	fix.bot.handleModalSubmit(regexAddEv)
	if len(*regexAddResps) != 1 || (*regexAddResps)[0].respType != discord.InteractionResponseTypeCreateMessage {
		t.Fatalf("regex add modal expected 1 CreateMessage, got %+v", *regexAddResps)
	}
	testkit.AssertMessageCreateV2(t, (*regexAddResps)[0].data.(discord.MessageCreate), true)

	// 4. Non-manager CANNOT remove regex entry even when AllowMemberDict=true; manager CAN remove via modal and slash (by pattern and by #id).
	prevPerm := fix.bot.SecurityTracker().Snapshot().Counters.PermissionDenied
	nonMgrRmRegexEv, nonMgrRmRegexResps := makeModalSubmitEvent(t, interactionOpts{
		client:    fix.client,
		guildID:   guildID,
		userID:    userID,
		canManage: false,
		customID:  ttsui.CustomIDModalDictRemovePrefix + "0",
		modalComps: []discord.LayoutComponent{
			discord.NewLabel("target", discord.TextInputComponent{CustomID: "target", Value: `w{3,}`}),
		},
	})
	fix.bot.handleModalSubmit(nonMgrRmRegexEv)
	assertEphemeralText("non-manager removing regex", *nonMgrRmRegexResps, mJA.ErrDictRegexPerm)
	if fix.bot.SecurityTracker().Snapshot().Counters.PermissionDenied <= prevPerm {
		t.Fatal("expected PermissionDenied on non-manager regex removal")
	}

	mgrRmRegexEv, mgrRmRegexResps := makeModalSubmitEvent(t, interactionOpts{
		client:    fix.client,
		guildID:   guildID,
		userID:    userID,
		canManage: true,
		customID:  ttsui.CustomIDModalDictRemovePrefix + "0",
		modalComps: []discord.LayoutComponent{
			discord.NewLabel("target", discord.TextInputComponent{CustomID: "target", Value: `w{3,}`}),
		},
	})
	fix.bot.handleModalSubmit(mgrRmRegexEv)
	if len(*mgrRmRegexResps) != 1 || (*mgrRmRegexResps)[0].respType != discord.InteractionResponseTypeCreateMessage {
		t.Fatalf("manager regex remove expected 1 CreateMessage, got %+v", *mgrRmRegexResps)
	}
	testkit.AssertMessageCreateV2(t, (*mgrRmRegexResps)[0].data.(discord.MessageCreate), true)

	// /dict remove by pattern ("GitHub") and by #id (Rust entry).
	var rustID int64
	for _, ent := range seeded {
		if ent.Pattern == "Rust" {
			rustID = ent.EntryID
		}
	}
	for _, target := range []string{"GitHub", fmt.Sprintf("#%d", rustID)} {
		prevUpdates = len(fix.rest.Updates())
		rmSlashEv, rmSlashResps := makeSlashCommandEvent(t, interactionOpts{
			client:    fix.client,
			guildID:   guildID,
			userID:    userID,
			canManage: true,
			cmdName:   "dict",
			options: []map[string]any{{
				"name":    "remove",
				"type":    1,
				"options": []map[string]any{{"name": "word", "type": 3, "value": target}},
			}},
		})
		fix.bot.handleCommand(rmSlashEv)
		assertDeferredEphemeral("/dict remove "+target, *rmSlashResps)
		if ups := fix.rest.Updates(); len(ups) <= prevUpdates || ups[len(ups)-1].Content == nil || *ups[len(ups)-1].Content == "" {
			t.Fatalf("/dict remove %s expected confirmation update, got %+v", target, ups)
		}
	}
	remaining, err := fix.store.ListDictEntries(ctx, guildID)
	if err != nil || len(remaining) != 0 {
		t.Fatalf("expected all dict entries removed, remaining=%+v err=%v", remaining, err)
	}

	// 5. When AllowMemberDict=false, non-manager /dict add, /dict remove, and add/remove open buttons MUST be denied ephemerally and record PermissionDenied.
	cfg := fix.bot.defaultGuildSettings(guildID)
	cfg.AllowMemberDict = false
	if err := fix.store.UpsertGuildSettings(ctx, cfg); err != nil {
		t.Fatalf("UpsertGuildSettings: %v", err)
	}
	fix.bot.invalidateGuildSettings(guildID)

	for _, cid := range []string{ttsui.CustomIDDictAddPrefix + "0", ttsui.CustomIDDictRemovePrefix + "0"} {
		before := fix.bot.SecurityTracker().Snapshot().Counters.PermissionDenied
		ev, resps := makeComponentEvent(t, interactionOpts{client: fix.client, guildID: guildID, userID: userID, canManage: false, customID: cid})
		fix.bot.handleComponent(ev)
		assertEphemeralText(cid+" AllowMemberDict=false", *resps, mJA.ErrDictPerm)
		if after := fix.bot.SecurityTracker().Snapshot().Counters.PermissionDenied; after <= before {
			t.Fatalf("%s expected PermissionDenied incremented (%d -> %d)", cid, before, after)
		}
	}
	for _, sub := range []string{"add", "remove"} {
		before := fix.bot.SecurityTracker().Snapshot().Counters.PermissionDenied
		prev := len(fix.rest.Updates())
		ev, resps := makeSlashCommandEvent(t, interactionOpts{
			client:    fix.client,
			guildID:   guildID,
			userID:    userID,
			canManage: false,
			cmdName:   "dict",
			options:   []map[string]any{{"name": sub, "type": 1}},
		})
		fix.bot.handleCommand(ev)
		assertDeferredEphemeral("/dict "+sub+" AllowMemberDict=false", *resps)
		if ups := fix.rest.Updates(); len(ups) <= prev || ups[len(ups)-1].Content == nil || *ups[len(ups)-1].Content != mJA.ErrDictPerm {
			t.Fatalf("/dict %s with AllowMemberDict=false expected ErrDictPerm", sub)
		}
		if after := fix.bot.SecurityTracker().Snapshot().Counters.PermissionDenied; after <= before {
			t.Fatalf("/dict %s expected PermissionDenied incremented (%d -> %d)", sub, before, after)
		}
	}
}

func TestChangelogTranslateButton(t *testing.T) {
	t.Parallel()
	fix := newTestBotFixture(t, nil, nil, nil)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	if _, err := fix.store.CreateChangelog(ctx, store.ChangelogUpsertInput{
		Slug:    "v1.4.0",
		Version: "v1.4.0",
		Status:  store.ChangelogStatusPublished,
		TitleJA: "音声品質改善",
		TitleEN: "Audio quality improvements",
		BodyJA:  "音質を改善しました。",
		BodyEN:  "Improved audio quality.",
	}, now); err != nil {
		t.Fatalf("seed changelog: %v", err)
	}

	// 1. Existing published version renders Ephemeral valid V2 translate card.
	okEv, okResps := makeComponentEvent(t, interactionOpts{
		client:   fix.client,
		guildID:  "632001",
		userID:   "632010",
		locale:   "en-US",
		customID: ttsui.CustomIDChangelogTranslatePrefix + "v1.4.0",
	})
	fix.bot.handleComponent(okEv)
	if len(*okResps) != 1 || (*okResps)[0].respType != discord.InteractionResponseTypeCreateMessage {
		t.Fatalf("changelog translate expected 1 CreateMessage, got %+v", *okResps)
	}
	testkit.AssertMessageCreateV2(t, (*okResps)[0].data.(discord.MessageCreate), true)

	// 2. Missing version and invalid version format return Ephemeral not-found notice.
	for _, rawVer := range []string{"v9.9.9", "not-a-semver!"} {
		ev, resps := makeComponentEvent(t, interactionOpts{
			client:   fix.client,
			guildID:  "632001",
			userID:   "632010",
			locale:   "en-US",
			customID: ttsui.CustomIDChangelogTranslatePrefix + rawVer,
		})
		fix.bot.handleComponent(ev)
		if len(*resps) != 1 || (*resps)[0].respType != discord.InteractionResponseTypeCreateMessage {
			t.Fatalf("changelog translate(%q) expected 1 CreateMessage, got %+v", rawVer, *resps)
		}
		mc, ok := (*resps)[0].data.(discord.MessageCreate)
		if !ok || !mc.Flags.Has(discord.MessageFlagEphemeral) || mc.Content != i18n.Catalog(i18n.LocaleEN).ChangelogTranslateNotFound {
			t.Fatalf("changelog translate(%q) expected ephemeral ChangelogTranslateNotFound, got %+v", rawVer, (*resps)[0].data)
		}
	}
}
