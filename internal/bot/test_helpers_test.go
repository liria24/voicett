package bot

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"testing"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/authz"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
)

type capturedInteractionResponse struct {
	respType discord.InteractionResponseType
	data     discord.InteractionResponseData
}

type capturingInteractionRest struct {
	rest.Rest
	mu      sync.Mutex
	updates []discord.MessageUpdate
}

func (r *capturingInteractionRest) UpdateInteractionResponse(_ snowflake.ID, _ string, upd discord.MessageUpdate, _ ...rest.RequestOpt) (*discord.Message, error) {
	r.mu.Lock()
	r.updates = append(r.updates, upd)
	r.mu.Unlock()
	return &discord.Message{}, nil
}

func (r *capturingInteractionRest) Updates() []discord.MessageUpdate {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]discord.MessageUpdate, len(r.updates))
	copy(out, r.updates)
	return out
}

type testBotFixture struct {
	bot    *Bot
	store  *store.Store
	client *bot.Client
	rest   *capturingInteractionRest
	caches cache.Caches
}

func newTestBotFixture(t *testing.T, logger *slog.Logger, owners []snowflake.ID, mutateCfg func(*Config)) *testBotFixture {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })

	cfg := Config{
		Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote},
	}
	if mutateCfg != nil {
		mutateCfg(&cfg)
	}
	var az *authz.Authorizer
	if len(owners) > 0 {
		az = authz.NewAuthorizer(owners)
	}
	b := NewBot(cfg, st, az, logger)
	b.pipeline.SetVoiceManager(fakeVoiceMgr{}, snowflake.ID(999999))
	t.Cleanup(func() { _ = b.Shutdown(context.Background()) })

	caches := cache.New(cache.WithCaches(cache.FlagChannels, cache.FlagVoiceStates))
	avatarHash := "a_test_bot_avatar"
	caches.SetSelfUser(discord.OAuth2User{ID: snowflake.ID(999999), Username: "voicett", Avatar: &avatarHash})
	r := &capturingInteractionRest{}
	client := &bot.Client{
		ApplicationID: snowflake.ID(999999),
		Caches:        caches,
		Rest:          r,
	}
	return &testBotFixture{
		bot:    b,
		store:  st,
		client: client,
		rest:   r,
		caches: caches,
	}
}

func makeGuildChannel(t *testing.T, id, guildID snowflake.ID, chType discord.ChannelType, name string) discord.GuildChannel {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"id":       id.String(),
		"guild_id": guildID.String(),
		"type":     int(chType),
		"name":     name,
	})
	if err != nil {
		t.Fatalf("marshal guild channel: %v", err)
	}
	var ch discord.UnmarshalChannel
	if err := json.Unmarshal(raw, &ch); err != nil {
		t.Fatalf("unmarshal guild channel: %v", err)
	}
	return ch.Channel.(discord.GuildChannel)
}

type interactionOpts struct {
	client     *bot.Client
	guildID    string
	channelID  string
	userID     string
	locale     string
	guildLoc   string
	canManage  bool
	cmdName    string
	options    []map[string]any
	compType   int
	customID   string
	values     []string
	modalComps []discord.LayoutComponent
}

func makeSlashCommandEvent(t *testing.T, opts interactionOpts) (*events.ApplicationCommandInteractionCreate, *[]capturedInteractionResponse) {
	t.Helper()
	if opts.channelID == "" {
		opts.channelID = "700001"
	}
	if opts.userID == "" {
		opts.userID = "200001"
	}
	if opts.locale == "" {
		opts.locale = "ja"
	}
	data := map[string]any{
		"id":   "100001",
		"name": opts.cmdName,
		"type": 1,
	}
	if len(opts.options) > 0 {
		data["options"] = opts.options
	}
	payload := baseInteractionPayload(2, opts, data)
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal slash interaction: %v", err)
	}
	var aci discord.ApplicationCommandInteraction
	if err := json.Unmarshal(raw, &aci); err != nil {
		t.Fatalf("unmarshal ApplicationCommandInteraction: %v", err)
	}
	var responses []capturedInteractionResponse
	ev := &events.ApplicationCommandInteractionCreate{
		GenericEvent:                  events.NewGenericEvent(opts.client, 0, 0),
		ApplicationCommandInteraction: aci,
		Ctx:                           context.Background(),
		Respond: func(respType discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			responses = append(responses, capturedInteractionResponse{respType: respType, data: data})
			return nil
		},
	}
	return ev, &responses
}

func makeAutocompleteEvent(t *testing.T, opts interactionOpts) (*events.AutocompleteInteractionCreate, *[]capturedInteractionResponse) {
	t.Helper()
	if opts.channelID == "" {
		opts.channelID = "700001"
	}
	if opts.userID == "" {
		opts.userID = "200001"
	}
	if opts.locale == "" {
		opts.locale = "ja"
	}
	data := map[string]any{
		"id":      "100001",
		"name":    opts.cmdName,
		"type":    1,
		"options": opts.options,
	}
	payload := baseInteractionPayload(4, opts, data)
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal autocomplete interaction: %v", err)
	}
	var ai discord.AutocompleteInteraction
	if err := json.Unmarshal(raw, &ai); err != nil {
		t.Fatalf("unmarshal AutocompleteInteraction: %v", err)
	}
	var responses []capturedInteractionResponse
	ev := &events.AutocompleteInteractionCreate{
		GenericEvent:            events.NewGenericEvent(opts.client, 0, 0),
		AutocompleteInteraction: ai,
		Ctx:                     context.Background(),
		Respond: func(respType discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			responses = append(responses, capturedInteractionResponse{respType: respType, data: data})
			return nil
		},
	}
	return ev, &responses
}

func makeComponentEvent(t *testing.T, opts interactionOpts) (*events.ComponentInteractionCreate, *[]capturedInteractionResponse) {
	t.Helper()
	if opts.channelID == "" {
		opts.channelID = "700001"
	}
	if opts.userID == "" {
		opts.userID = "200001"
	}
	if opts.locale == "" {
		opts.locale = "ja"
	}
	if opts.compType == 0 {
		opts.compType = int(discord.ComponentTypeButton)
	}
	data := map[string]any{
		"component_type": opts.compType,
		"custom_id":      opts.customID,
	}
	if len(opts.values) > 0 {
		data["values"] = opts.values
	}
	payload := baseInteractionPayload(3, opts, data)
	payload["message"] = map[string]any{
		"id":         "800001",
		"channel_id": opts.channelID,
		"content":    "",
		"timestamp":  "2026-12-30T00:00:00.000Z",
		"author":     map[string]any{"id": "999999", "username": "voicett", "discriminator": "0000"},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal component interaction: %v", err)
	}
	var ci discord.ComponentInteraction
	if err := json.Unmarshal(raw, &ci); err != nil {
		t.Fatalf("unmarshal ComponentInteraction: %v", err)
	}
	var responses []capturedInteractionResponse
	ev := &events.ComponentInteractionCreate{
		GenericEvent:         events.NewGenericEvent(opts.client, 0, 0),
		ComponentInteraction: ci,
		Ctx:                  context.Background(),
		Respond: func(respType discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			responses = append(responses, capturedInteractionResponse{respType: respType, data: data})
			return nil
		},
	}
	return ev, &responses
}

func makeModalSubmitEvent(t *testing.T, opts interactionOpts) (*events.ModalSubmitInteractionCreate, *[]capturedInteractionResponse) {
	t.Helper()
	if opts.channelID == "" {
		opts.channelID = "700001"
	}
	if opts.userID == "" {
		opts.userID = "200001"
	}
	if opts.locale == "" {
		opts.locale = "ja"
	}
	payload := baseInteractionPayload(5, opts, map[string]any{
		"custom_id":  opts.customID,
		"components": []any{},
	})
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal modal interaction: %v", err)
	}
	var mi discord.ModalSubmitInteraction
	if err := json.Unmarshal(raw, &mi); err != nil {
		t.Fatalf("unmarshal ModalSubmitInteraction: %v", err)
	}
	mi.Data.Components = opts.modalComps
	var responses []capturedInteractionResponse
	ev := &events.ModalSubmitInteractionCreate{
		GenericEvent:           events.NewGenericEvent(opts.client, 0, 0),
		ModalSubmitInteraction: mi,
		Ctx:                    context.Background(),
		Respond: func(respType discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			responses = append(responses, capturedInteractionResponse{respType: respType, data: data})
			return nil
		},
	}
	return ev, &responses
}

func baseInteractionPayload(interactionType int, opts interactionOpts, data map[string]any) map[string]any {
	payload := map[string]any{
		"id":             "900001",
		"application_id": "999999",
		"type":           interactionType,
		"token":          "tok-test",
		"version":        1,
		"locale":         opts.locale,
		"channel": map[string]any{
			"id":   opts.channelID,
			"type": 0,
		},
		"data": data,
	}
	if opts.guildLoc != "" {
		payload["guild_locale"] = opts.guildLoc
	}
	if opts.guildID != "" {
		perms := "0"
		if opts.canManage {
			perms = "32" // PermissionManageGuild
		}
		payload["guild_id"] = opts.guildID
		payload["member"] = map[string]any{
			"permissions": perms,
			"user": map[string]any{
				"id":            opts.userID,
				"username":      "tester",
				"discriminator": "0000",
			},
		}
	} else {
		payload["user"] = map[string]any{
			"id":            opts.userID,
			"username":      "tester",
			"discriminator": "0000",
		}
	}
	return payload
}

type fakeVoiceConn struct {
	voice.Conn
}

func (f *fakeVoiceConn) Open(_ context.Context, _ snowflake.ID, _, _ bool) error { return nil }

func (f *fakeVoiceConn) Close(_ context.Context) {}

func (f *fakeVoiceConn) SetOpusFrameProvider(_ voice.OpusFrameProvider) {}

func (f *fakeVoiceConn) Gateway() voice.Gateway { return nil }

func (f *fakeVoiceConn) UDP() voice.UDPConn { return nil }

type fakeVoiceMgr struct{}

func (fakeVoiceMgr) CreateConn(_ snowflake.ID) voice.Conn { return &fakeVoiceConn{} }

func (fakeVoiceMgr) GetConn(_ snowflake.ID) voice.Conn { return &fakeVoiceConn{} }

func (fakeVoiceMgr) RemoveConn(_ snowflake.ID) {}

func (fakeVoiceMgr) Close(_ context.Context) {}

type fakeInspector struct {
	stage map[snowflake.ID]bool
}

func (f fakeInspector) IsStageChannel(id snowflake.ID) bool { return f.stage[id] }

func (f fakeInspector) NonBotMemberCount(_, _ snowflake.ID) (int, bool) {
	return 1, true
}
