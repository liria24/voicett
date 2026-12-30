package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/authz"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/speech"
	"github.com/liria24/voicett/internal/store"
	ttsui "github.com/liria24/voicett/internal/ui"
)

func TestTTSCommandsStructureAndLicenseAttribution(t *testing.T) {
	t.Parallel()
	cmds := buildSlashCommands()
	if len(cmds) == 0 {
		t.Fatal("buildSlashCommands returned empty slice")
	}

	requiredCore := map[string]bool{
		"join": false, "leave": false, "skip": false,
		"voice": false, "dict": false, "settings": false, "profile": false, "feedback": false, "help": false,
	}
	subCmds := make(map[string]map[string]bool)
	for _, cmd := range cmds {
		sc := cmd.(discord.SlashCommandCreate)
		if sc.Name == "voicett" || sc.Name == "tts" || sc.Name == "speed" || sc.Name == "volume" || sc.Name == "telemetry" {
			t.Fatalf("forbidden/removed top-level command /%s must not exist", sc.Name)
		}
		if _, ok := requiredCore[sc.Name]; ok {
			requiredCore[sc.Name] = true
		}
		if len(sc.IntegrationTypes) != 1 || sc.IntegrationTypes[0] != discord.ApplicationIntegrationTypeGuildInstall {
			t.Fatalf("%s must force GuildInstall only", sc.Name)
		}
		if len(sc.Contexts) != 1 || sc.Contexts[0] != discord.InteractionContextTypeGuild {
			t.Fatalf("%s must force Guild context only", sc.Name)
		}
		if sc.Name == "settings" {
			if !sc.DefaultMemberPermissions.OK || sc.DefaultMemberPermissions.Value == nil || *sc.DefaultMemberPermissions.Value != discord.PermissionManageGuild {
				t.Fatalf("/settings must set DefaultMemberPermissions=PermissionManageGuild, got %+v", sc.DefaultMemberPermissions)
			}
		}
		if sc.Name == "voice" {
			for _, opt := range sc.Options {
				if _, isSub := opt.(discord.ApplicationCommandOptionSubCommand); isSub {
					t.Fatal("/voice must be flattened without subcommands")
				}
			}
		}
		if sc.Name == "skip" {
			var foundAll bool
			for _, opt := range sc.Options {
				if bOpt, ok := opt.(discord.ApplicationCommandOptionBool); ok && bOpt.Name == "all" {
					foundAll = true
				}
			}
			if !foundAll {
				t.Fatal("/skip must expose optional bool option 'all'")
			}
		}
		for _, opt := range sc.Options {
			if sub, ok := opt.(discord.ApplicationCommandOptionSubCommand); ok {
				if subCmds[sc.Name] == nil {
					subCmds[sc.Name] = make(map[string]bool)
				}
				subCmds[sc.Name][sub.Name] = true
			}
		}
	}
	for name, seen := range requiredCore {
		if !seen {
			t.Fatalf("missing required command %q", name)
		}
	}
	for _, s := range []string{"add", "remove", "list"} {
		if !subCmds["dict"][s] {
			t.Fatalf("/dict missing subcommand %q", s)
		}
	}

	msg := ttsui.BuildHelpMessage(i18n.LocaleJA, "https://cdn.discordapp.com/embed/avatars/0.png")
	if !msg.Flags.Has(discord.MessageFlagIsComponentsV2) || !msg.Flags.Has(discord.MessageFlagEphemeral) {
		t.Fatalf("help message must set V2 + Ephemeral flags, got %v", msg.Flags)
	}
	if msg.Content != "" || len(msg.Embeds) != 0 {
		t.Fatalf("V2 help message must not set content or embeds (content=%q embeds=%d)", msg.Content, len(msg.Embeds))
	}
	raw, err := json.Marshal(msg.Components)
	if err != nil {
		t.Fatalf("marshal help components: %v", err)
	}
	text := string(raw)
	for _, must := range []string{
		"CC BY 3.0", "Modified BSD", "MMDAgent Project Team",
		"Nagoya Institute of Technology", "Nara Institute of Science and Technology",
		"Chibi-TTS", "Apache-2.0", "Simulacra Inc.",
		"/skip [all]", "/voice [voice] [speed]", "/feedback",
	} {
		if !strings.Contains(text, must) {
			t.Fatalf("help components missing %q", must)
		}
	}
}

func TestCanControlActiveVCAndUserFacingError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close(ctx) }()

	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote}}, st, nil, nil)
	b.pipeline.SetVoiceManager(fakeVoiceMgr{}, snowflake.ID(999))
	defer func() { _ = b.Shutdown(ctx) }()

	guildID := snowflake.ID(500)
	vcID := snowflake.ID(501)
	tcID := snowflake.ID(502)
	inVCUser := snowflake.ID(10)
	outsideUser := snowflake.ID(20)

	ready := make(chan error, 1)
	if err := b.pipeline.Join(ctx, guildID, vcID, tcID, map[snowflake.ID]struct{}{inVCUser: {}}, func(err error) { ready <- err }); err != nil {
		t.Fatalf("Join: %v", err)
	}
	<-ready

	if !b.canControlActiveVC(guildID, inVCUser, nil) {
		t.Fatal("expected member inside active VC to be allowed")
	}
	if b.canControlActiveVC(guildID, outsideUser, nil) {
		t.Fatal("expected non-manager outside active VC to be denied")
	}
	mgr := &discord.ResolvedMember{Permissions: discord.PermissionManageGuild}
	if !b.canControlActiveVC(guildID, outsideUser, mgr) {
		t.Fatal("expected ManageGuild member outside active VC to be allowed")
	}
	for _, loc := range []i18n.Locale{i18n.LocaleJA, i18n.LocaleEN} {
		msg := i18n.Catalog(loc).ErrVCControlRequired
		for _, forbidden := range []string{"ManageGuild", "voicevox-go", "$0", "RE2", "%v"} {
			if strings.Contains(msg, forbidden) {
				t.Fatalf("ErrVCControlRequired(%s) contains forbidden token %q: %q", loc, forbidden, msg)
			}
		}
	}
}

func TestDictMemberPermissionsAndAutocomplete(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close(ctx)

	b := NewBot(Config{}, st, nil, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	plain, err := b.saveDictEntry(ctx, i18n.LocaleJA, "g-dict", "u1", "VRChat", "ブイアールチャット", false, 100)
	if err != nil {
		t.Fatalf("save plain dict entry: %v", err)
	}
	regexEnt, err := b.saveDictEntry(ctx, i18n.LocaleJA, "g-dict", "admin", `w{3,}`, "わらわら", true, 200)
	if err != nil {
		t.Fatalf("save regex dict entry: %v", err)
	}
	entries, err := st.ListDictEntries(ctx, "g-dict")
	if err != nil {
		t.Fatal(err)
	}

	// Regular member can remove plain word by name or ID.
	if got, errMsg := b.resolveDictRemovalTarget(i18n.LocaleJA, entries, "VRChat", false); errMsg != "" || got == nil || got.EntryID != plain.EntryID {
		t.Fatalf("member remove plain by word failed: got=%+v errMsg=%q", got, errMsg)
	}
	if got, errMsg := b.resolveDictRemovalTarget(i18n.LocaleJA, entries, fmt.Sprintf("#%d", plain.EntryID), false); errMsg != "" || got == nil || got.EntryID != plain.EntryID {
		t.Fatalf("member remove plain by #id failed: got=%+v errMsg=%q", got, errMsg)
	}
	// Regular member CANNOT remove regex rule.
	wantRegexPerm := i18n.Catalog(i18n.LocaleJA).ErrDictRegexPerm
	if got, errMsg := b.resolveDictRemovalTarget(i18n.LocaleJA, entries, regexEnt.Pattern, false); got != nil || errMsg != wantRegexPerm {
		t.Fatalf("expected member regex delete rejected, got=%+v errMsg=%q", got, errMsg)
	}
	if got, errMsg := b.resolveDictRemovalTarget(i18n.LocaleJA, entries, strconv.FormatInt(regexEnt.EntryID, 10), false); got != nil || errMsg != wantRegexPerm {
		t.Fatalf("expected member regex delete by ID rejected, got=%+v errMsg=%q", got, errMsg)
	}
	// Admin CAN remove regex rule.
	if got, errMsg := b.resolveDictRemovalTarget(i18n.LocaleJA, entries, regexEnt.Pattern, true); errMsg != "" || got == nil || got.EntryID != regexEnt.EntryID {
		t.Fatalf("expected admin regex delete allowed, got=%+v errMsg=%q", got, errMsg)
	}
}

func TestMessageIgnorePrefixAndVCMembersOnly(t *testing.T) {
	t.Parallel()
	for _, ignored := range []string{"", "   ", "/join", ";muted note", "；全角ミュート"} {
		if !shouldIgnoreTTSMessage(ignored) {
			t.Fatalf("expected %q to be ignored", ignored)
		}
	}
	for _, spoken := range []string{"こんにちは", "1+1=2"} {
		if shouldIgnoreTTSMessage(spoken) {
			t.Fatalf("expected %q to be spoken", spoken)
		}
	}

	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close(ctx)

	guildID := snowflake.ID(800)
	vcID := snowflake.ID(801)
	tcID := snowflake.ID(802)
	inVCUser := snowflake.ID(10)
	outsideUser := snowflake.ID(20)

	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote}}, st, nil, nil)
	b.Pipeline().SetVoiceManager(fakeVoiceMgr{}, snowflake.ID(999))
	defer func() { _ = b.Shutdown(ctx) }()

	if err := st.UpsertGuildSettings(ctx, store.GuildSettings{
		GuildID: guildID.String(), DefaultProvider: speech.ProviderOpenJTalk, DefaultVoiceID: speech.DefaultOpenJTalkVoiceID,
		SpeedScale: 1.0, VolumePercent: 100, MaxChars: 90, AutoReadTextInVoice: true, ReadVCMembersOnly: true, AllowMemberDict: true,
	}); err != nil {
		t.Fatal(err)
	}

	ready := make(chan error, 1)
	if err := b.Pipeline().Join(ctx, guildID, vcID, tcID, map[snowflake.ID]struct{}{inVCUser: {}}, func(err error) { ready <- err }); err != nil {
		t.Fatal(err)
	}
	<-ready

	if b.handleIncomingGuildMessageWithID(guildID, tcID, 0, inVCUser, false, false, ";secret") {
		t.Fatal("expected semicolon-prefixed message ignored")
	}
	if b.handleIncomingGuildMessageWithID(guildID, tcID, 0, inVCUser, false, false, "；全角") {
		t.Fatal("expected fullwidth semicolon-prefixed message ignored")
	}
	if b.handleIncomingGuildMessageWithID(guildID, tcID, 0, outsideUser, false, false, "hello") {
		t.Fatal("expected non-VC member message skipped when ReadVCMembersOnly is true")
	}
	if !b.handleIncomingGuildMessageWithID(guildID, tcID, 0, inVCUser, false, false, "hello") {
		t.Fatal("expected VC member message accepted")
	}
}

func TestTelemetryOwnerAuthzAndSleepSafeSampling(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close(ctx)

	az := authz.NewAuthorizer([]snowflake.ID{100})
	az.SyncApplication(&discord.Application{
		Owner: &discord.User{ID: 101},
	})

	b := NewBot(Config{
		OwnerGuildID: 1129636085207683092,
		Voicevox: VoicevoxConfig{
			Mode:      speech.VoicevoxModeEmbedded,
			Bin:       "/nonexistent/voicevox-go",
			StopGrace: 50 * time.Millisecond,
		},
	}, st, az, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	if !b.isOwner(100) || !b.isOwner(101) {
		t.Fatal("expected static and synced application owners to pass isOwner")
	}
	if b.isOwner(999) {
		t.Fatal("expected non-owner rejected by isOwner")
	}

	snap, err := b.SampleAndTelemetrySnapshot(ctx)
	if err != nil {
		t.Fatalf("SampleAndTelemetrySnapshot failed: %v", err)
	}
	if snap.Runtime.VoicevoxRunning || snap.Runtime.OJTRunning {
		t.Fatalf("telemetry sampling must never wake sleeping workers: %+v", snap.Runtime)
	}
	if snap.Runtime.Residency.Tier != speech.TierSleep.String() {
		t.Fatalf("expected sleep tier, got %q", snap.Runtime.Residency.Tier)
	}
}

func TestDictRemoveAutocompleteFailClosedAndCacheServed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b := NewBot(Config{}, st, nil, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	if _, err := b.saveDictEntry(ctx, i18n.LocaleJA, "g-ac", "admin", "AlphaWord", "アルファ", false, 100); err != nil {
		t.Fatal(err)
	}
	// Warm dictCache via GetEntries (BOT-P03), then verify autocomplete works for members when allowed.
	choices := b.dictRemoveAutocompleteChoices(ctx, i18n.LocaleJA, "g-ac", "alpha", false)
	if len(choices) != 1 {
		t.Fatalf("expected 1 cached autocomplete choice, got %d", len(choices))
	}

	// BOT-04: Simulate DB error on settings lookup (close store & invalidate settingsCache) ->
	// non-manager MUST fail closed (nil choices), NOT fail-open!
	b.invalidateGuildSettings("g-ac")
	_ = st.Close(ctx)
	closedChoices := b.dictRemoveAutocompleteChoices(ctx, i18n.LocaleJA, "g-ac", "alpha", false)
	if len(closedChoices) != 0 {
		t.Fatalf("expected fail-closed empty autocomplete on cfgErr for non-manager, got %+v", closedChoices)
	}
}

type retryingRest struct {
	rest.Rest
	appAttempts atomic.Int32
	cmdAttempts atomic.Int32
}

func (r *retryingRest) GetCurrentApplication(_ ...rest.RequestOpt) (*discord.Application, error) {
	if r.appAttempts.Add(1) == 1 {
		return nil, errors.New("transient 503")
	}
	return &discord.Application{ID: snowflake.ID(777)}, nil
}

func (r *retryingRest) GetApplicationEmojis(_ snowflake.ID, _ ...rest.RequestOpt) ([]discord.Emoji, error) {
	return nil, nil
}

func (r *retryingRest) CreateApplicationEmoji(_ snowflake.ID, ec discord.EmojiCreate, _ ...rest.RequestOpt) (*discord.Emoji, error) {
	return &discord.Emoji{ID: 1, Name: ec.Name}, nil
}

func (r *retryingRest) SetGlobalCommands(_ snowflake.ID, _ []discord.ApplicationCommandCreate, _ ...rest.RequestOpt) ([]discord.ApplicationCommand, error) {
	if r.cmdAttempts.Add(1) == 1 {
		return nil, errors.New("transient command sync error")
	}
	return nil, nil
}

func (r *retryingRest) Close(_ context.Context) {}

func TestStartupLaneBSyncAppAndCommandsRetriesTransientFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	az := authz.NewAuthorizer(nil)
	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote, URL: "http://127.0.0.1:1"}}, nil, az, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	r := &retryingRest{}
	client := &bot.Client{Rest: r}
	b.mu.Lock()
	b.client = client
	b.mu.Unlock()

	b.syncAppAndCommandsWithRetry(ctx, client, []time.Duration{5 * time.Millisecond, 5 * time.Millisecond, 5 * time.Millisecond})

	if !b.appSynced.Load() || b.appID.Load() != 777 {
		t.Fatalf("expected appSynced=true appID=777 after retry, got synced=%v id=%d", b.appSynced.Load(), b.appID.Load())
	}
	if r.appAttempts.Load() < 3 || r.cmdAttempts.Load() < 2 {
		t.Fatalf("expected retries across transient app & command sync failures, got app=%d cmd=%d",
			r.appAttempts.Load(), r.cmdAttempts.Load())
	}
}

func TestBotTouchActivityOnInteractionAndUnmonitoredMessageDrop(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	now := t0
	b := NewBot(Config{}, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer func() { _ = b.Shutdown(context.Background()) }()
	b.nowFn = func() time.Time { return now }
	b.touchActivity()

	// Unmonitored GuildMessageCreate is early-dropped and must NOT extend dev idle timeout.
	now = t0.Add(10 * time.Minute)
	b.dispatcher.OnEvent(&events.GuildMessageCreate{
		GenericGuildMessage: &events.GenericGuildMessage{
			GenericEvent: events.NewGenericEvent(nil, 1, 0),
			GuildID:      snowflake.ID(999),
			ChannelID:    snowflake.ID(888),
		},
	})
	if got := b.LastActivityAt(); !got.Equal(t0) {
		t.Fatalf("unmonitored message unexpectedly updated LastActivityAt: got=%v want=%v", got, t0)
	}

	// Autocomplete / slash interaction touches activity.
	now = t0.Add(15 * time.Minute)
	b.dispatcher.OnEvent(&events.AutocompleteInteractionCreate{
		GenericEvent: events.NewGenericEvent(nil, 2, 0),
	})
	if got := b.LastActivityAt(); !got.Equal(now) {
		t.Fatalf("interaction did not update LastActivityAt: got=%v want=%v", got, now)
	}
}
