package guildprofile

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/testkit"
)

type mockProfileRest struct {
	rest.Rest
	mu            sync.Mutex
	memberUpdates []discord.CurrentMemberUpdate
	memberErr     error
	respUpdates   []discord.MessageUpdate
}

func (r *mockProfileRest) UpdateCurrentMember(_ snowflake.ID, upd discord.CurrentMemberUpdate, _ ...rest.RequestOpt) (*discord.Member, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.memberUpdates = append(r.memberUpdates, upd)
	if r.memberErr != nil {
		return nil, r.memberErr
	}
	return &discord.Member{}, nil
}

func (r *mockProfileRest) UpdateInteractionResponse(_ snowflake.ID, _ string, upd discord.MessageUpdate, _ ...rest.RequestOpt) (*discord.Message, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.respUpdates = append(r.respUpdates, upd)
	return &discord.Message{}, nil
}

func unmarshalInteraction[T any](t *testing.T, interactionType int, data map[string]any) T {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"id":             "900001",
		"application_id": "999999",
		"type":           interactionType,
		"token":          "tok-profile",
		"version":        1,
		"locale":         "ja",
		"guild_id":       "100",
		"channel":        map[string]any{"id": "200", "type": 0},
		"member":         map[string]any{"permissions": "32", "user": map[string]any{"id": "300", "username": "mgr", "discriminator": "0000"}},
		"data":           data,
	})
	if err != nil {
		t.Fatalf("marshal interaction: %v", err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal interaction: %v", err)
	}
	return out
}

func TestHandlerSlashComponentAutoBioResetAndModalSubmit(t *testing.T) {
	t.Parallel()

	mockRest := &mockProfileRest{}
	caches := cache.New(cache.WithCaches(cache.FlagGuilds))
	avatarHash := "a_test"
	caches.SetSelfUser(discord.OAuth2User{ID: snowflake.ID(999999), Username: "voicett", Avatar: &avatarHash})
	client := &bot.Client{ApplicationID: snowflake.ID(999999), Caches: caches, Rest: mockRest}

	h := NewHandler(HandlerConfig{
		Prefix:         "voicett",
		BotDisplayName: "voicett",
		AccentColor:    0x5865F2,
		AutoBio:        func(loc i18n.Locale) string { return "Auto bio (" + string(loc) + ")" },
	})

	// 1. modalParseError implements Error() and Unwrap().
	inner := errors.New("bad input")
	pe := &modalParseError{err: inner}
	if pe.Error() != "bad input" || !errors.Is(pe, inner) {
		t.Fatalf("unexpected modalParseError: %q unwrap=%v", pe.Error(), errors.Unwrap(pe))
	}

	// 2. HandleSlashCommand: denied replies ephemerally with localized denial text; allowed renders V2 card ephemerally.
	type slashResp struct {
		rt  discord.InteractionResponseType
		msg discord.MessageCreate
	}
	var slashResps []slashResp
	aci := unmarshalInteraction[discord.ApplicationCommandInteraction](t, 2, map[string]any{"id": "1", "name": "profile", "type": 1})
	slashEv := &events.ApplicationCommandInteractionCreate{
		GenericEvent:                  events.NewGenericEvent(client, 0, 0),
		ApplicationCommandInteraction: aci,
		Respond: func(rt discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			msg, ok := data.(discord.MessageCreate)
			if !ok {
				t.Fatalf("expected discord.MessageCreate, got %T", data)
			}
			slashResps = append(slashResps, slashResp{rt: rt, msg: msg})
			return nil
		},
	}
	h.HandleSlashCommand(slashEv, false)
	h.HandleSlashCommand(slashEv, true)
	jaCat := i18n.Catalog(i18n.LocaleJA)
	if len(slashResps) != 2 ||
		slashResps[0].rt != discord.InteractionResponseTypeCreateMessage ||
		!slashResps[0].msg.Flags.Has(discord.MessageFlagEphemeral) ||
		!strings.Contains(slashResps[0].msg.Content, jaCat.ProfileManageDenied) {
		t.Fatalf("unexpected denied HandleSlashCommand response: %+v", slashResps)
	}
	if slashResps[1].rt != discord.InteractionResponseTypeCreateMessage {
		t.Fatalf("allowed HandleSlashCommand expected CreateMessage, got %v", slashResps[1].rt)
	}
	testkit.AssertMessageCreateV2(t, slashResps[1].msg, true)

	// 3. HandleComponent: unknown customID returns false; !canManage returns ephemeral denial;
	// auto-bio and reset defer update, call UpdateCurrentMember with exact fields, and edit V2 card.
	{
		ciUnknown := unmarshalInteraction[discord.ComponentInteraction](t, 3, map[string]any{"component_type": 2, "custom_id": "other:unrelated"})
		evUnknown := &events.ComponentInteractionCreate{
			GenericEvent:         events.NewGenericEvent(client, 0, 0),
			ComponentInteraction: ciUnknown,
			Respond: func(discord.InteractionResponseType, discord.InteractionResponseData, ...rest.RequestOpt) error {
				t.Fatal("unknown customID must not respond")
				return nil
			},
		}
		if h.HandleComponent(evUnknown, snowflake.ID(100), "other:unrelated", true) {
			t.Fatal("HandleComponent must return false for unknown customID")
		}

		var deniedRT discord.InteractionResponseType
		var deniedMsg discord.MessageCreate
		ciDenied := unmarshalInteraction[discord.ComponentInteraction](t, 3, map[string]any{"component_type": 2, "custom_id": CustomIDAutoBio("voicett")})
		evDenied := &events.ComponentInteractionCreate{
			GenericEvent:         events.NewGenericEvent(client, 0, 0),
			ComponentInteraction: ciDenied,
			Respond: func(rt discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
				deniedRT = rt
				deniedMsg = data.(discord.MessageCreate)
				return nil
			},
		}
		if !h.HandleComponent(evDenied, snowflake.ID(100), CustomIDAutoBio("voicett"), false) {
			t.Fatal("HandleComponent(!canManage) must return true")
		}
		if deniedRT != discord.InteractionResponseTypeCreateMessage || !deniedMsg.Flags.Has(discord.MessageFlagEphemeral) || !strings.Contains(deniedMsg.Content, jaCat.ProfileManageDenied) {
			t.Fatalf("HandleComponent(!canManage) expected ephemeral denial text, got rt=%v msg=%+v", deniedRT, deniedMsg)
		}
	}
	for _, cid := range []string{CustomIDAutoBio("voicett"), CustomIDReset("voicett")} {
		var gotRT discord.InteractionResponseType
		ci := unmarshalInteraction[discord.ComponentInteraction](t, 3, map[string]any{"component_type": 2, "custom_id": cid})
		compEv := &events.ComponentInteractionCreate{
			GenericEvent:         events.NewGenericEvent(client, 0, 0),
			ComponentInteraction: ci,
			Respond: func(rt discord.InteractionResponseType, _ discord.InteractionResponseData, _ ...rest.RequestOpt) error {
				gotRT = rt
				return nil
			},
		}
		if !h.HandleComponent(compEv, snowflake.ID(100), cid, true) || gotRT != discord.InteractionResponseTypeDeferredUpdateMessage {
			t.Fatalf("HandleComponent(%s) expected handled & DeferredUpdateMessage, got rt=%v", cid, gotRT)
		}
	}
	mockRest.mu.Lock()
	memberUpds := append([]discord.CurrentMemberUpdate(nil), mockRest.memberUpdates...)
	respUpds := append([]discord.MessageUpdate(nil), mockRest.respUpdates...)
	mockRest.mu.Unlock()
	if len(memberUpds) != 2 || len(respUpds) != 2 {
		t.Fatalf("expected 2 memberUpdates and 2 respUpdates, got %d / %d", len(memberUpds), len(respUpds))
	}
	if memberUpds[0].Bio == nil || *memberUpds[0].Bio != "Auto bio (ja)" || memberUpds[0].Nick != nil {
		t.Fatalf("auto-bio memberUpdate = %+v, want Bio='Auto bio (ja)' and Nick=nil", memberUpds[0])
	}
	if memberUpds[1].Nick == nil || *memberUpds[1].Nick != "" ||
		memberUpds[1].Bio == nil || *memberUpds[1].Bio != "" ||
		!memberUpds[1].Avatar.OK || memberUpds[1].Avatar.Value != nil ||
		!memberUpds[1].Banner.OK || memberUpds[1].Banner.Value != nil {
		t.Fatalf("reset memberUpdate = %+v, want cleared nick/bio/avatar/banner", memberUpds[1])
	}
	for _, upd := range respUpds {
		if upd.Components == nil {
			t.Fatal("expected V2 components on profile card update")
		}
		testkit.AssertComponentsV2(t, *upd.Components)
	}

	// 4. HandleModalSubmit: valid nick/bio updates member and edits V2 card; invalid >32 rune nick returns parse error text.
	runModal := func(nick, bio string, injectErr error) (discord.InteractionResponseType, discord.MessageUpdate) {
		mockRest.mu.Lock()
		mockRest.memberErr = injectErr
		prev := len(mockRest.respUpdates)
		mockRest.mu.Unlock()

		mi := unmarshalInteraction[discord.ModalSubmitInteraction](t, 5, map[string]any{
			"custom_id":  CustomIDModal("voicett"),
			"components": []any{},
		})
		mi.Data.Components = []discord.LayoutComponent{
			discord.NewLabel("nick", discord.TextInputComponent{CustomID: "nick", Value: nick}),
			discord.NewLabel("bio", discord.TextInputComponent{CustomID: "bio", Value: bio}),
		}
		var gotRT discord.InteractionResponseType
		ev := &events.ModalSubmitInteractionCreate{
			GenericEvent:           events.NewGenericEvent(client, 0, 0),
			ModalSubmitInteraction: mi,
			Respond: func(rt discord.InteractionResponseType, _ discord.InteractionResponseData, _ ...rest.RequestOpt) error {
				gotRT = rt
				return nil
			},
		}
		if !h.HandleModalSubmit(ev, snowflake.ID(100), true) {
			t.Fatal("HandleModalSubmit expected true")
		}
		mockRest.mu.Lock()
		defer mockRest.mu.Unlock()
		if len(mockRest.respUpdates) <= prev {
			t.Fatal("expected UpdateInteractionResponse call")
		}
		return gotRT, mockRest.respUpdates[len(mockRest.respUpdates)-1]
	}

	rtOK, updOK := runModal("読み上げBot", "テスト自己紹介", nil)
	if rtOK != discord.InteractionResponseTypeDeferredCreateMessage || updOK.Components == nil {
		t.Fatalf("valid modal submit expected deferred + V2 card, got rt=%v upd=%+v", rtOK, updOK)
	}
	testkit.AssertComponentsV2(t, *updOK.Components)

	// Invalid >32-rune nick hits modalParseError path and replies with warning content.
	rtParseErr, updParseErr := runModal(strings.Repeat("あ", MaxNickRunes+1), "", nil)
	if rtParseErr != discord.InteractionResponseTypeDeferredCreateMessage || updParseErr.Content == nil || !strings.HasPrefix(*updParseErr.Content, "⚠️ ") {
		t.Fatalf("invalid nick expected deferred + ⚠️ parse error content, got rt=%v upd=%+v", rtParseErr, updParseErr)
	}

	// REST error during modal submit falls back to V2 card with warning notice.
	rtRestErr, updRestErr := runModal("正常ニック", "", errors.New("discord 500"))
	if rtRestErr != discord.InteractionResponseTypeDeferredCreateMessage || updRestErr.Components == nil {
		t.Fatalf("REST error expected deferred + V2 card with warning notice, got rt=%v upd=%+v", rtRestErr, updRestErr)
	}
	testkit.AssertComponentsV2(t, *updRestErr.Components)
	restCardJSON, err := json.Marshal(*updRestErr.Components)
	if err != nil {
		t.Fatalf("marshal REST error V2 card: %v", err)
	}
	if !strings.Contains(string(restCardJSON), "⚠️ "+jaCat.ProfileErrUpdateFailed) {
		t.Fatalf("REST error V2 card must contain localized warning notice %q, got %s", jaCat.ProfileErrUpdateFailed, string(restCardJSON))
	}

	// Direct applyModalUpdateLocale sanity check: verifies return notice and recorded nickname update.
	mockRest.mu.Lock()
	mockRest.memberErr = nil
	prevUpdates := len(mockRest.memberUpdates)
	mockRest.mu.Unlock()
	notice, err := applyModalUpdateLocale(context.Background(), i18n.LocaleEN, mockRest, nil, snowflake.ID(100), discord.ModalSubmitInteractionData{
		Components: []discord.LayoutComponent{
			discord.NewLabel("nick", discord.TextInputComponent{CustomID: "nick", Value: "CustomBot"}),
		},
	})
	if err != nil || strings.TrimSpace(notice) == "" {
		t.Fatalf("applyModalUpdateLocale: notice=%q err=%v", notice, err)
	}
	mockRest.mu.Lock()
	if len(mockRest.memberUpdates) != prevUpdates+1 || mockRest.memberUpdates[prevUpdates].Nick == nil || *mockRest.memberUpdates[prevUpdates].Nick != "CustomBot" {
		mockRest.mu.Unlock()
		t.Fatalf("applyModalUpdateLocale expected recorded Nick=CustomBot, got %+v", mockRest.memberUpdates[prevUpdates:])
	}
	mockRest.mu.Unlock()
}
