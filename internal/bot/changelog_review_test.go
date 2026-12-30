package bot

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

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

type capturedInteractionResponse struct {
	respType discord.InteractionResponseType
	data     discord.InteractionResponseData
}

func makeReviewComponentEvent(
	t *testing.T,
	guildID string,
	channelID string,
	userID string,
	locale string,
	customID string,
	responses *[]capturedInteractionResponse,
) *events.ComponentInteractionCreate {
	t.Helper()
	payload := map[string]any{
		"id":             "900001",
		"application_id": "999999",
		"type":           3,
		"token":          "tok-review",
		"version":        1,
		"locale":         locale,
		"channel": map[string]any{
			"id":   channelID,
			"type": 0,
		},
		"message": map[string]any{
			"id":         "800001",
			"channel_id": channelID,
			"content":    "",
			"timestamp":  "2026-12-30T00:00:00.000Z",
			"author":     map[string]any{"id": "999999", "username": "voicett", "discriminator": "0000"},
		},
		"data": map[string]any{
			"component_type": 2,
			"custom_id":      customID,
		},
	}
	if guildID != "" {
		payload["guild_id"] = guildID
		payload["member"] = map[string]any{
			"user": map[string]any{
				"id":            userID,
				"username":      "reviewer",
				"discriminator": "0000",
			},
		}
	} else {
		payload["user"] = map[string]any{
			"id":            userID,
			"username":      "reviewer",
			"discriminator": "0000",
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal interaction payload: %v", err)
	}
	var ci discord.ComponentInteraction
	if err := json.Unmarshal(raw, &ci); err != nil {
		t.Fatalf("unmarshal ComponentInteraction: %v", err)
	}
	return &events.ComponentInteractionCreate{
		GenericEvent:         &events.GenericEvent{},
		ComponentInteraction: ci,
		Ctx:                  context.Background(),
		Respond: func(respType discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			if responses != nil {
				*responses = append(*responses, capturedInteractionResponse{respType: respType, data: data})
			}
			return nil
		},
	}
}

// Verify all 4 layers of authorizeOfficialReviewInteraction (AGENTS.md exception rule):
// (1) RequireGuild (DM reject), (2) OWNER_USER_IDS check, (3) configured official server,
// (4) exact registered official GuildID + ReviewChannelID match.
func TestAuthorizeOfficialReviewInteractionFourLayers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close(ctx) }()

	ownerID := snowflake.ID(111111111111111111)
	otherUserID := snowflake.ID(222222222222222222)
	officialGuild := "333333333333333333"
	otherGuild := "444444444444444444"
	reviewChan := "555555555555555555"
	otherChan := "666666666666666666"

	az := authz.NewAuthorizer([]snowflake.ID{ownerID})
	b := NewBot(Config{Voicevox: VoicevoxConfig{Mode: speech.VoicevoxModeRemote}}, st, az, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	// Layer 3: Unconfigured official server rejects even owner in a guild.
	evUnconf := makeReviewComponentEvent(t, officialGuild, reviewChan, ownerID.String(), "ja", ttsui.CustomIDChangelogReviewPublishPrefix+"v1.2.0", nil)
	if _, ok := b.authorizeOfficialReviewInteraction(ctx, evUnconf); ok {
		t.Fatal("expected unconfigured official server to reject review interaction")
	}

	// Configure official server + review channel.
	if _, err := st.UpsertOfficialServerSettings(ctx, store.OfficialServerSettingsInput{
		GuildID:           officialGuild,
		ReviewChannelID:   reviewChan,
		AnnounceChannelID: "777777777777777777",
		AutoCrosspost:     boolPtr(true),
	}, time.Now().UTC()); err != nil {
		t.Fatalf("UpsertOfficialServerSettings: %v", err)
	}

	cases := []struct {
		name      string
		guildID   string
		channelID string
		userID    string
		wantOK    bool
	}{
		{"layer1_dm_rejected", "", reviewChan, ownerID.String(), false},
		{"layer2_non_owner_rejected", officialGuild, reviewChan, otherUserID.String(), false},
		{"layer4_wrong_guild_rejected", otherGuild, reviewChan, ownerID.String(), false},
		{"layer4_wrong_channel_rejected", officialGuild, otherChan, ownerID.String(), false},
		{"all_4_layers_valid", officialGuild, reviewChan, ownerID.String(), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := makeReviewComponentEvent(t, tc.guildID, tc.channelID, tc.userID, "ja", ttsui.CustomIDChangelogReviewPublishPrefix+"v1.2.0", nil)
			gotSt, ok := b.authorizeOfficialReviewInteraction(ctx, ev)
			if ok != tc.wantOK {
				t.Fatalf("authorizeOfficialReviewInteraction(%s) = %v, want %v", tc.name, ok, tc.wantOK)
			}
			if tc.wantOK && (gotSt.GuildID != officialGuild || gotSt.ReviewChannelID != reviewChan) {
				t.Fatalf("unexpected authorized settings: %+v", gotSt)
			}
		})
	}
}

// Verify 2-step Discord review publish flow, double-publish idempotency, GO-01 admin snapCache
// invalidation on Discord publish/feedback submit, and EN/JA summary formatting without language mixing.
func TestChangelogReviewTwoStepPublishIdempotencyCacheInvalidationAndI18n(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close(ctx) }()

	ownerID := snowflake.ID(111111111111111111)
	officialGuild := "333333333333333333"
	reviewChan := "555555555555555555"

	az := authz.NewAuthorizer([]snowflake.ID{ownerID})
	b := NewBot(Config{
		Voicevox:      VoicevoxConfig{Mode: speech.VoicevoxModeRemote},
		PublicBaseURL: "https://voicett.liria.me",
	}, st, az, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	var (
		invMu       sync.Mutex
		invalidated []string
	)
	b.SetAdminCacheInvalidator(func(prefix string) {
		invMu.Lock()
		invalidated = append(invalidated, prefix)
		invMu.Unlock()
	})

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	if _, err := st.UpsertOfficialServerSettings(ctx, store.OfficialServerSettingsInput{
		GuildID:           officialGuild,
		ReviewChannelID:   reviewChan,
		AnnounceChannelID: "777777777777777777",
		AutoCrosspost:     boolPtr(true),
	}, now); err != nil {
		t.Fatalf("UpsertOfficialServerSettings: %v", err)
	}
	created, err := st.CreateChangelog(ctx, store.ChangelogUpsertInput{
		Slug:       "v2.0.0",
		Version:    "v2.0.0",
		Categories: []string{store.ChangelogCategoryFeature},
		Status:     store.ChangelogStatusDraft,
		TitleJA:    "大きなアップデート",
		BodyJA:     "新機能を追加しました。",
		TitleEN:    "Major Update",
		BodyEN:     "Added new features.",
	}, now)
	if err != nil {
		t.Fatalf("CreateChangelog: %v", err)
	}

	// Step 1: Review publish button returns an Ephemeral V2 confirmation card (does NOT publish yet).
	var step1Resps []capturedInteractionResponse
	ev1 := makeReviewComponentEvent(t, officialGuild, reviewChan, ownerID.String(), "ja", ttsui.CustomIDChangelogReviewPublishPrefix+"v2.0.0", &step1Resps)
	b.handleChangelogReviewPublish(ev1)
	if len(step1Resps) != 1 || step1Resps[0].respType != discord.InteractionResponseTypeCreateMessage {
		t.Fatalf("expected 1 CreateMessage confirmation response, got %+v", step1Resps)
	}
	msg1, ok := step1Resps[0].data.(discord.MessageCreate)
	if !ok || !msg1.Flags.Has(discord.MessageFlagEphemeral) || !msg1.Flags.Has(discord.MessageFlagIsComponentsV2) {
		t.Fatalf("expected Ephemeral V2 confirmation card, got %#v", step1Resps[0].data)
	}
	rawConfirm, _ := json.Marshal(msg1.Components)
	if !strings.Contains(string(rawConfirm), ttsui.CustomIDChangelogConfirmPublishPrefix+"v2.0.0") {
		t.Fatalf("confirmation card missing confirm button custom_id: %s", string(rawConfirm))
	}
	stillDraft, err := st.GetChangelogByID(ctx, created.ID)
	if err != nil || stillDraft.Status != store.ChangelogStatusDraft {
		t.Fatalf("step 1 must keep changelog in draft status, got %+v err=%v", stillDraft, err)
	}

	// Step 2: Confirm publish transitions draft -> published AND invalidates admin "changelog:" snapCache (GO-01).
	var step2Resps []capturedInteractionResponse
	ev2 := makeReviewComponentEvent(t, officialGuild, reviewChan, ownerID.String(), "en-US", ttsui.CustomIDChangelogConfirmPublishPrefix+"v2.0.0", &step2Resps)
	b.handleChangelogConfirmPublish(ev2)
	if len(step2Resps) != 1 || step2Resps[0].respType != discord.InteractionResponseTypeDeferredUpdateMessage {
		t.Fatalf("expected DeferredUpdateMessage in confirm publish, got %+v", step2Resps)
	}
	published, err := st.GetChangelogByID(ctx, created.ID)
	if err != nil || published.Status != store.ChangelogStatusPublished {
		t.Fatalf("expected changelog published after confirm, got %+v err=%v", published, err)
	}
	invMu.Lock()
	gotInv := append([]string(nil), invalidated...)
	invMu.Unlock()
	if len(gotInv) != 1 || gotInv[0] != "changelog:" {
		t.Fatalf("GO-01 regression: expected Discord publish to invalidate admin changelog: cache, got %v", gotInv)
	}

	// Step 3: Double-confirming the same version is idempotent and does NOT re-invalidate or re-publish.
	var step3Resps []capturedInteractionResponse
	ev3 := makeReviewComponentEvent(t, officialGuild, reviewChan, ownerID.String(), "en-US", ttsui.CustomIDChangelogConfirmPublishPrefix+"v2.0.0", &step3Resps)
	b.handleChangelogConfirmPublish(ev3)
	invMu.Lock()
	gotInvAfter := append([]string(nil), invalidated...)
	invMu.Unlock()
	if len(gotInvAfter) != 1 {
		t.Fatalf("expected double-confirm to be a no-op without second invalidation, got %v", gotInvAfter)
	}

	// Step 4: Verify formatChangelogPublishSummary renders clean EN and JA text without language mixing.
	published.AnnounceMessageID = "999111"
	webRes := webPostPublishResult{OK: true, GitHubReleaseURL: "https://github.com/liria24/voicett/releases/tag/v2.0.0"}
	enSummary := b.formatChangelogPublishSummary(i18n.LocaleEN, *published, true, "", webRes)
	if !strings.Contains(enSummary, "Major Update") || !strings.Contains(enSummary, "Published") || strings.Contains(enSummary, "公開しました") || strings.Contains(enSummary, "大きなアップデート") {
		t.Fatalf("EN publish summary mixed languages or missed fields: %q", enSummary)
	}
	jaSummary := b.formatChangelogPublishSummary(i18n.LocaleJA, *published, false, "", webRes)
	if !strings.Contains(jaSummary, "大きなアップデート") || !strings.Contains(jaSummary, "公開しました") {
		t.Fatalf("JA publish summary missing localized text: %q", jaSummary)
	}

	// Step 5: Feedback submission also invalidates admin "feedback:" snapCache.
	if _, _, err := b.submitFeedback(ctx, i18n.LocaleJA, snowflake.ID(100), snowflake.ID(200), "tester", "bug", "test feedback"); err != nil {
		t.Fatalf("submitFeedback: %v", err)
	}
	invMu.Lock()
	gotInvFeedback := append([]string(nil), invalidated...)
	invMu.Unlock()
	if len(gotInvFeedback) != 2 || gotInvFeedback[1] != "feedback:" {
		t.Fatalf("expected submitFeedback to invalidate admin feedback: cache, got %v", gotInvFeedback)
	}
}
