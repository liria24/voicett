package discordx

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type stubInteractionRest struct {
	rest.Rest
	updates []discord.MessageUpdate
	err     error
}

func (r *stubInteractionRest) UpdateInteractionResponse(_ snowflake.ID, _ string, messageUpdate discord.MessageUpdate, _ ...rest.RequestOpt) (*discord.Message, error) {
	r.updates = append(r.updates, messageUpdate)
	if r.err != nil {
		return nil, r.err
	}
	return &discord.Message{}, nil
}

func TestHasManageGuildAndSelfAvatarURL(t *testing.T) {
	t.Parallel()
	if HasManageGuild(nil) {
		t.Fatal("nil member must not have ManageGuild")
	}
	if HasManageGuild(&discord.ResolvedMember{Permissions: discord.PermissionSendMessages}) {
		t.Fatal("ordinary member must not have ManageGuild")
	}
	if !HasManageGuild(&discord.ResolvedMember{Permissions: discord.PermissionManageGuild}) {
		t.Fatal("ManageGuild member must be allowed")
	}
	if !HasManageGuild(&discord.ResolvedMember{Permissions: discord.PermissionAdministrator}) {
		t.Fatal("Administrator member must be allowed")
	}

	if got := SelfAvatarURL(nil); got != "" {
		t.Fatalf("nil client SelfAvatarURL = %q, want empty", got)
	}
	emptyCaches := cache.New()
	if got := SelfAvatarURL(&bot.Client{Caches: emptyCaches}); got != "" {
		t.Fatalf("empty caches SelfAvatarURL = %q, want empty", got)
	}
	selfCaches := cache.New()
	avatarHash := "a_test_avatar_hash"
	selfCaches.SetSelfUser(discord.OAuth2User{ID: snowflake.ID(12345), Username: "voicett", Avatar: &avatarHash})
	if got := SelfAvatarURL(&bot.Client{Caches: selfCaches}); !strings.HasPrefix(got, "https://") {
		t.Fatalf("expected non-empty avatar URL from SelfUser cache, got %q", got)
	}
}

func TestEphemeralRepliesAndDeferredEdits(t *testing.T) {
	t.Parallel()

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	var gotSlash []discord.MessageCreate
	slashEv := &events.ApplicationCommandInteractionCreate{
		GenericEvent: events.NewGenericEvent(&bot.Client{Rest: &stubInteractionRest{}}, 0, 0),
		Ctx:          context.Background(),
		Respond: func(_ discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			gotSlash = append(gotSlash, data.(discord.MessageCreate))
			return nil
		},
	}
	ReplyEphemeral(slashEv, logger, "slash notice")
	if len(gotSlash) != 1 || gotSlash[0].Content != "slash notice" || !gotSlash[0].Flags.Has(discord.MessageFlagEphemeral) {
		t.Fatalf("unexpected slash reply: %+v", gotSlash)
	}

	var gotComp []discord.MessageCreate
	compEv := &events.ComponentInteractionCreate{
		GenericEvent: events.NewGenericEvent(&bot.Client{}, 0, 0),
		Ctx:          context.Background(),
		Respond: func(_ discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			gotComp = append(gotComp, data.(discord.MessageCreate))
			return nil
		},
	}
	ReplyComponentEphemeral(compEv, logger, "comp notice")
	if len(gotComp) != 1 || gotComp[0].Content != "comp notice" || !gotComp[0].Flags.Has(discord.MessageFlagEphemeral) {
		t.Fatalf("unexpected component reply: %+v", gotComp)
	}

	var gotModal []discord.MessageCreate
	modalEv := &events.ModalSubmitInteractionCreate{
		GenericEvent: events.NewGenericEvent(&bot.Client{}, 0, 0),
		Ctx:          context.Background(),
		Respond: func(_ discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			gotModal = append(gotModal, data.(discord.MessageCreate))
			return errors.New("boom")
		},
	}
	ReplyModalEphemeral(modalEv, logger, "modal notice")
	if len(gotModal) != 1 || !strings.Contains(logBuf.String(), "failed to send modal ephemeral reply") {
		t.Fatalf("expected modal reply + error log, got replies=%d log=%q", len(gotModal), logBuf.String())
	}

	restStub := &stubInteractionRest{}
	slashEv2 := &events.ApplicationCommandInteractionCreate{
		GenericEvent: events.NewGenericEvent(&bot.Client{Rest: restStub}, 0, 0),
		Ctx:          context.Background(),
	}
	EditDeferred(slashEv2, logger, slog.LevelWarn, "edited text")
	EditDeferredV2(slashEv2, logger, []discord.LayoutComponent{discord.NewTextDisplay("v2 text")})
	if len(restStub.updates) != 2 {
		t.Fatalf("expected 2 deferred updates, got %d", len(restStub.updates))
	}
	if restStub.updates[0].Content == nil || *restStub.updates[0].Content != "edited text" {
		t.Fatalf("unexpected plain deferred update: %+v", restStub.updates[0])
	}
	if restStub.updates[1].Flags == nil || !restStub.updates[1].Flags.Has(discord.MessageFlagIsComponentsV2) {
		t.Fatalf("expected V2 flag on EditDeferredV2, got %+v", restStub.updates[1].Flags)
	}

	// Error logging on deferred edit failure.
	logBuf.Reset()
	restStub.err = errors.New("rest down")
	EditDeferred(slashEv2, logger, slog.LevelWarn, "fail plain")
	EditDeferredV2(slashEv2, logger, []discord.LayoutComponent{discord.NewTextDisplay("fail v2")})
	if !strings.Contains(logBuf.String(), "failed to edit deferred response") ||
		!strings.Contains(logBuf.String(), "failed to edit deferred v2 response") {
		t.Fatalf("expected error logs on failed deferred edits, got %q", logBuf.String())
	}
}

func TestComponentRouterHasRouteAndDispatch(t *testing.T) {
	t.Parallel()
	r := NewComponentRouter()
	r.HandleComponent("exact_btn", func(*events.ComponentInteractionCreate) {})
	r.HandleComponentPrefix("page:", func(*events.ComponentInteractionCreate) {})
	r.HandleModal("exact_modal", func(*events.ModalSubmitInteractionCreate) {})
	r.HandleModalPrefix("dict:", func(*events.ModalSubmitInteractionCreate) {})

	for _, id := range []string{"exact_btn", "page:0", "page:42"} {
		if !r.HasComponentRoute(id) {
			t.Fatalf("expected HasComponentRoute(%q) == true", id)
		}
	}
	if r.HasComponentRoute("unknown") {
		t.Fatal("expected unknown component route to return false")
	}
	for _, id := range []string{"exact_modal", "dict:add"} {
		if !r.HasModalRoute(id) {
			t.Fatalf("expected HasModalRoute(%q) == true", id)
		}
	}
	if r.HasModalRoute("unknown_modal") {
		t.Fatal("expected unknown modal route to return false")
	}
}
