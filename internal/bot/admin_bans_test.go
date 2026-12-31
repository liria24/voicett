package bot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/oidc"
	"github.com/liria24/voicett/internal/store"
)

func TestAdminBansAndBlindFeedbackFlow(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close(ctx)

	now := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	b := NewBot(Config{PublicBaseURL: "https://voicett.liria.me"}, st, nil, nil)
	b.nowFn = func() time.Time { return now }
	b.initPrivacyAndRetention(ctx)
	defer func() { _ = b.Shutdown(ctx) }()

	guildID := snowflake.ID(111122223333444455)
	userID := snowflake.ID(999988887777666655)
	b.guildMeta.UpsertCacheGuild(discord.CacheGuild{
		Guild:       discord.Guild{ID: guildID, Name: "Secret Guild Name"},
		MemberCount: 12,
	})

	// 1. Submit feedback and verify zero plaintext identifiers in DB or Admin API JSON.
	saved, reply, err := b.submitFeedback(ctx, i18n.LocaleJA, guildID, userID, "SecretAlice", store.FeedbackCategoryBug, "audio stutters on long lines")
	if err != nil {
		t.Fatalf("submitFeedback: %v", err)
	}
	if reply != i18n.Catalog(i18n.LocaleJA).FeedbackSuccess {
		t.Fatalf("unexpected feedback reply: %q", reply)
	}

	fbList, err := b.AdminListFeedback(ctx, "open", 50)
	if err != nil {
		t.Fatalf("AdminListFeedback: %v", err)
	}
	rawJSON, _ := json.Marshal(fbList)
	rawStr := string(rawJSON)
	for _, forbidden := range []string{"Secret Guild Name", "SecretAlice", guildID.String(), userID.String(), "guild_name", "user_name"} {
		if strings.Contains(rawStr, forbidden) {
			t.Fatalf("AdminListFeedback JSON leaked %q: %s", forbidden, rawStr)
		}
	}
	if len(fbList.Items) != 1 || !strings.HasPrefix(fbList.Items[0].GuildKey, "dg_") || !strings.HasPrefix(fbList.Items[0].UserKey, "du_") {
		t.Fatalf("expected pseudonymized keys in feedback item, got %+v", fbList.Items)
	}

	// 2. Blind-ban the user from /feedback using only the pseudonymous user_key.
	banRes, err := b.AdminCreateBan(ctx, AdminBanCreateRequest{
		TargetType: store.SubjectTypeDiscordUser,
		SubjectKey: fbList.Items[0].UserKey,
		Scope:      store.BanScopeFeedback,
		Reason:     "feedback spam",
		CreatedBy:  "owner1",
	})
	if err != nil {
		t.Fatalf("AdminCreateBan (user feedback): %v", err)
	}
	if banRes.Item.SubjectKey != fbList.Items[0].UserKey {
		t.Fatalf("expected subject_key %q, got %q", fbList.Items[0].UserKey, banRes.Item.SubjectKey)
	}

	// Banned user cannot submit feedback, but is NOT blocked for tts scope.
	if _, msg, err := b.submitFeedback(ctx, i18n.LocaleEN, guildID, userID, "", store.FeedbackCategoryOther, "trying again"); err != nil {
		t.Fatalf("submitFeedback while banned: %v", err)
	} else if msg != i18n.Catalog(i18n.LocaleEN).ErrAccessRestricted {
		t.Fatalf("expected access restricted reply, got %q", msg)
	}
	if banned, _ := b.isDiscordUserBanned(userID, store.BanScopeTTS); banned {
		t.Fatalf("feedback-only ban must not block tts scope")
	}

	// Feedback list reflects user_banned=true.
	fbList2, err := b.AdminListFeedback(ctx, "open", 50)
	if err != nil || len(fbList2.Items) != 1 || !fbList2.Items[0].UserBanned {
		t.Fatalf("expected user_banned=true after ban, got %+v err=%v", fbList2.Items, err)
	}

	// 3. Manual delete feedback removes it immediately.
	delFb, err := b.AdminDeleteFeedback(ctx, saved.ID)
	if err != nil || !delFb.Deleted || delFb.Counts.Total != 0 {
		t.Fatalf("AdminDeleteFeedback: res=%+v err=%v", delFb, err)
	}

	// 4. Ban Live TTS account & Twitch source/viewer via raw_id -> hashed immediately, never echoed raw.
	actor := oidc.LiveActorClaims{Subject: "live_user_42"}
	wsDTO, err := b.LiveCreateWorkspace(ctx, actor, LiveWorkspaceCreateRequest{})
	if err != nil {
		t.Fatalf("LiveCreateWorkspace: %v", err)
	}
	if _, err := b.AdminCreateBan(ctx, AdminBanCreateRequest{
		TargetType: store.SubjectTypeStreamSource,
		Platform:   "twitch",
		RawID:      "888777",
		Scope:      store.BanScopeAll,
		Reason:     "abusive channel",
	}); err != nil {
		t.Fatalf("AdminCreateBan stream_source: %v", err)
	}
	if _, err := b.LiveUpsertBinding(ctx, actor, wsDTO.WorkspaceID, LiveBindingUpsertRequest{
		Platform:   "twitch",
		ExternalID: "888777",
		Role:       "source",
	}); !errors.Is(err, ErrLiveBanned) {
		t.Fatalf("expected ErrLiveBanned when binding banned Twitch source, got %v", err)
	}

	viewerBan, err := b.AdminCreateBan(ctx, AdminBanCreateRequest{
		TargetType: store.SubjectTypeStreamViewer,
		Platform:   "youtube",
		RawID:      "UCbadviewer123",
		Scope:      store.BanScopeTTS,
	})
	if err != nil {
		t.Fatalf("AdminCreateBan stream_viewer: %v", err)
	}
	if strings.Contains(viewerBan.Item.SubjectKey, "UCbadviewer123") || !strings.HasPrefix(viewerBan.Item.SubjectKey, "sv_") {
		t.Fatalf("expected hashed sv_ key, got %q", viewerBan.Item.SubjectKey)
	}
	if banned, _ := b.isStreamViewerBanned("youtube", "UCbadviewer123"); !banned {
		t.Fatalf("expected stream viewer to match ban")
	}

	// Ban Live TTS account and confirm Live API is immediately blocked, while self-deletion remains permitted.
	acctBan, err := b.AdminCreateBan(ctx, AdminBanCreateRequest{
		TargetType: store.SubjectTypeStreamAccount,
		RawID:      "live_user_42",
		Scope:      store.BanScopeAll,
	})
	if err != nil {
		t.Fatalf("AdminCreateBan stream_account: %v", err)
	}
	if _, err := b.LiveListWorkspaces(ctx, actor); !errors.Is(err, ErrLiveBanned) {
		t.Fatalf("expected ErrLiveBanned on LiveListWorkspaces, got %v", err)
	}
	// Suspended owner may still self-delete their workspace per Terms/Privacy §9.
	if _, err := b.LiveDeleteWorkspace(ctx, actor, wsDTO.WorkspaceID); err != nil {
		t.Fatalf("expected LiveDeleteWorkspace to remain allowed while suspended, got %v", err)
	}

	// Unban Live TTS account -> access restored immediately.
	if _, err := b.AdminDeleteBan(ctx, acctBan.Item.ID); err != nil {
		t.Fatalf("AdminDeleteBan: %v", err)
	}
	if _, err := b.LiveListWorkspaces(ctx, actor); err != nil {
		t.Fatalf("expected LiveListWorkspaces to succeed after unban, got %v", err)
	}
}

func TestAdminCreateBanValidationAndUnboundedSnapshot(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close(ctx)

	now := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	b := NewBot(Config{}, st, nil, nil)
	b.nowFn = func() time.Time { return now }
	b.initPrivacyAndRetention(ctx)
	defer func() { _ = b.Shutdown(ctx) }()

	// Reject duration_seconds <= 0.
	zero := int64(0)
	if _, err := b.AdminCreateBan(ctx, AdminBanCreateRequest{
		TargetType:      store.SubjectTypeDiscordUser,
		RawID:           "1234567890",
		Scope:           store.BanScopeAll,
		DurationSeconds: &zero,
	}); !errors.Is(err, ErrBanBadRequest) {
		t.Fatalf("expected ErrBanBadRequest for duration_seconds=0, got %v", err)
	}
	neg := int64(-60)
	if _, err := b.AdminCreateBan(ctx, AdminBanCreateRequest{
		TargetType:      store.SubjectTypeDiscordUser,
		RawID:           "1234567890",
		Scope:           store.BanScopeAll,
		DurationSeconds: &neg,
	}); !errors.Is(err, ErrBanBadRequest) {
		t.Fatalf("expected ErrBanBadRequest for negative duration_seconds, got %v", err)
	}

	// Reject setting both expires_at and duration_seconds.
	pos := int64(3600)
	if _, err := b.AdminCreateBan(ctx, AdminBanCreateRequest{
		TargetType:      store.SubjectTypeDiscordUser,
		RawID:           "1234567890",
		Scope:           store.BanScopeAll,
		DurationSeconds: &pos,
		ExpiresAt:       now.Add(2 * time.Hour).Format(time.RFC3339),
	}); !errors.Is(err, ErrBanBadRequest) {
		t.Fatalf("expected ErrBanBadRequest when both expires_at and duration_seconds are set, got %v", err)
	}

	// Verify active ban enforcement snapshot is unbounded (>500 active bans).
	h := b.ensurePrivacyHasher(ctx)
	if h == nil {
		t.Fatalf("expected privacy hasher")
	}
	for i := range 505 {
		key := h.Hash(store.SubjectTypeDiscordUser, string(rune('a'+i%26))+time.Duration(i).String())
		if _, err := st.UpsertModerationBan(ctx, store.ModerationBan{
			TargetType:  store.SubjectTypeDiscordUser,
			SubjectHash: key,
			Scope:       store.BanScopeFeedback,
			CreatedAt:   now,
		}); err != nil {
			t.Fatalf("UpsertModerationBan[%d]: %v", i, err)
		}
	}
	b.loadModerationBans(ctx)
	snap := b.bansSnap.Load()
	if snap == nil || len(snap.bySubject) != 505 {
		got := 0
		if snap != nil {
			got = len(snap.bySubject)
		}
		t.Fatalf("expected unbounded snapshot with 505 active bans, got %d", got)
	}
}

func TestEnsurePrivacyHasherDoesNotCacheEphemeralOnStoreError(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	// Close store immediately to simulate a transient DB error.
	_ = st.Close(ctx)

	b := NewBot(Config{}, st, nil, nil)
	if h := b.ensurePrivacyHasher(ctx); h != nil {
		t.Fatalf("expected nil hasher on store failure (must not cache ephemeral key), got %v", h)
	}
	if b.privacyHasher.Load() != nil {
		t.Fatalf("privacyHasher must remain nil after store error so subsequent calls retry")
	}
}
