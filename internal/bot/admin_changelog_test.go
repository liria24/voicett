package bot

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/store"
	ttsui "github.com/liria24/voicett/internal/ui"
)

func boolPtr(v bool) *bool { return &v }

func TestJoinChangelogNoticeLifecycleAndRollback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	base := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	b := NewBot(Config{PublicBaseURL: "https://voicett.liria.me"}, st, nil, nil)
	b.nowFn = func() time.Time { return base }
	defer func() { _ = b.Shutdown(ctx) }()

	// 0. Zero published entries -> no notice, no DB write.
	plan0 := b.prepareJoinChangelogNotice(ctx, "g-new", i18n.LocaleJA)
	if plan0.notice != nil || plan0.needsWrite {
		t.Fatalf("expected empty plan when nothing published, got %+v", plan0)
	}

	// Publish initial entry (publish_seq = 1).
	if _, err := b.AdminCreateChangelog(ctx, AdminChangelogUpsertRequest{
		Version:    "v1.0.0",
		Categories: []string{store.ChangelogCategoryAnnouncement},
		Status:     store.ChangelogStatusPublished,
		TitleJA:    "正式公開",
		BodyJA:     "voicett を正式公開しました。\n\n## ハイライト\n- 読み上げ機能",
		TitleEN:    "General Availability",
		BodyEN:     "voicett is now publicly available.\n\n## Highlights\n- TTS reading",
	}); err != nil {
		t.Fatalf("AdminCreateChangelog: %v", err)
	}

	// 1. New server's FIRST /join: must NOT show past history, but commits latest publish_seq=1.
	planFirst := b.prepareJoinChangelogNotice(ctx, "g-new", i18n.LocaleJA)
	if planFirst.notice != nil {
		t.Fatalf("expected no notice on new server's first /join, got %+v", planFirst.notice)
	}
	if !planFirst.needsWrite || planFirst.commit == nil {
		t.Fatal("expected first /join to schedule initial cursor commit")
	}
	planFirst.commit()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		seq, exists, _ := st.GetGuildChangelogSeen(ctx, "g-new")
		if exists && seq == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if seq, exists, err := st.GetGuildChangelogSeen(ctx, "g-new"); err != nil || !exists || seq != 1 {
		t.Fatalf("expected persisted cursor=1 after first /join, got seq=%d exists=%v err=%v", seq, exists, err)
	}

	// 2. Publish 5 new entries: 4 notify_on_join=true and 1 notify_on_join=false.
	if _, err := b.AdminCreateChangelog(ctx, AdminChangelogUpsertRequest{
		Version:      "v1.0.1",
		Categories:   []string{store.ChangelogCategoryFix},
		Status:       store.ChangelogStatusPublished,
		NotifyOnJoin: boolPtr(false),
		TitleJA:      "サイレント修正",
		BodyJA:       "一覧のみ表示される軽微な修正です。",
	}); err != nil {
		t.Fatal(err)
	}
	versions := []string{"v1.1.0", "v1.2.0", "v1.3.0", "v1.4.0"}
	for i, ver := range versions {
		titleEN := ""
		bodyEN := ""
		if i != 3 {
			titleEN = "English Feature " + ver
			bodyEN = "English lead paragraph for " + ver + ".\n\n## Details\n- Item"
		}
		if _, err := b.AdminCreateChangelog(ctx, AdminChangelogUpsertRequest{
			Version:      ver,
			Categories:   []string{store.ChangelogCategoryFeature, store.ChangelogCategoryImprovement},
			Status:       store.ChangelogStatusPublished,
			NotifyOnJoin: boolPtr(true),
			TitleJA:      "アップデート " + ver,
			BodyJA:       "新機能を追加しました。\n\n- 詳細",
			TitleEN:      titleEN,
			BodyEN:       bodyEN,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 3. Second /join on existing guild: shows at most 3 notify_on_join items + overflow=1, excludes v1.0.1.
	planSecond := b.prepareJoinChangelogNotice(ctx, "g-new", i18n.LocaleEN)
	if planSecond.notice == nil {
		t.Fatal("expected unread changelog notice on second /join")
	}
	if len(planSecond.notice.Entries) != ttsui.JoinChangelogMaxItems {
		t.Fatalf("expected %d entries, got %d", ttsui.JoinChangelogMaxItems, len(planSecond.notice.Entries))
	}
	if planSecond.notice.OverflowCount != 1 {
		t.Fatalf("expected OverflowCount=1, got %d", planSecond.notice.OverflowCount)
	}
	if planSecond.notice.ChangelogURL != "https://voicett.liria.me/changelog" {
		t.Fatalf("unexpected ChangelogURL: %q", planSecond.notice.ChangelogURL)
	}
	// Newest entry (v1.4.0) omitted English -> falls back to JA with extracted lead paragraph.
	if planSecond.notice.Entries[0].Version != "v1.4.0" || !planSecond.notice.Entries[0].FallbackToJA || planSecond.notice.Entries[0].Lead != "新機能を追加しました。" {
		t.Fatalf("expected newest entry to fallback cleanly to JA, got %+v", planSecond.notice.Entries[0])
	}
	// Second newest (v1.3.0) has EN text -> uses EN lead paragraph.
	if planSecond.notice.Entries[1].Version != "v1.3.0" || planSecond.notice.Entries[1].FallbackToJA || planSecond.notice.Entries[1].Lead != "English lead paragraph for v1.3.0." {
		t.Fatalf("expected EN localization on v1.3.0, got %+v", planSecond.notice.Entries[1])
	}

	// Commit then simulate async VC open failure rollback -> notice must reappear on retry.
	planSecond.commit()
	planDuring := b.prepareJoinChangelogNotice(ctx, "g-new", i18n.LocaleJA)
	if planDuring.notice != nil {
		t.Fatalf("expected no duplicate notice immediately after commit, got %+v", planDuring.notice)
	}
	planSecond.rollback()
	planRetry := b.prepareJoinChangelogNotice(ctx, "g-new", i18n.LocaleJA)
	if planRetry.notice == nil || len(planRetry.notice.Entries) != 3 {
		t.Fatalf("expected notice restored after rollback, got %+v", planRetry.notice)
	}
	planRetry.commit()

	// 4. Subsequent /join after commit has no notice.
	planThird := b.prepareJoinChangelogNotice(ctx, "g-new", i18n.LocaleJA)
	if planThird.notice != nil || planThird.needsWrite {
		t.Fatalf("expected caught-up guild to have empty plan, got %+v", planThird)
	}

	// 5. Ephemeral changelog viewer includes ALL published entries (including notify_on_join=false).
	views, err := b.listLocalizedChangelogViews(ctx, i18n.LocaleJA)
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 6 {
		t.Fatalf("expected all 6 published entries in viewer, got %d", len(views))
	}
}

func TestAdminChangelogUpsertIdempotencyAndErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	b := NewBot(Config{}, st, nil, nil)
	defer func() { _ = b.Shutdown(ctx) }()

	strPtr := func(s string) *string { return &s }
	cats := []string{store.ChangelogCategoryImprovement, store.ChangelogCategoryFix}
	r1, err := b.AdminUpsertChangelogBySlug(ctx, "v1.1.0", AdminChangelogSlugUpsertRequest{
		Categories: &cats,
		TitleJA:    "音質調整",
		BodyJA:     "読み上げの音質を調整しました。",
		TitleEN:    strPtr("Voice Tuning"),
		BodyEN:     strPtr("Tuned reading clarity."),
		GitFromRef: strPtr("v1.0.0"),
		GitToSHA:   strPtr("1234567abcdef"),
	})
	if err != nil || !r1.Created || r1.Item.Status != store.ChangelogStatusDraft || r1.Item.Version != "v1.1.0" || r1.Item.Slug != "v1.1.0" {
		t.Fatalf("first upsert unexpected: res=%+v err=%v", r1, err)
	}
	r2, err := b.AdminUpsertChangelogBySlug(ctx, "v1.1.0", AdminChangelogSlugUpsertRequest{
		Status:  strPtr(store.ChangelogStatusPublished),
		TitleJA: "音質を改善しました",
		BodyJA:  "公開版の本文です。",
	})
	if err != nil || r2.Created || r2.Item.ID != r1.Item.ID || r2.Item.PublishSeq != 1 || !reflect.DeepEqual(r2.Item.Categories, cats) || r2.Item.TitleEN != "Voice Tuning" {
		t.Fatalf("second upsert unexpected: res=%+v err=%v", r2, err)
	}

	// Automated AI draft upsert must reject overwriting an already-published version.
	if _, err := b.AdminUpsertChangelogBySlug(ctx, "v1.1.0", AdminChangelogSlugUpsertRequest{
		TitleJA:           "上書き試行",
		BodyJA:            "本文",
		RejectIfPublished: true,
	}); !errors.Is(err, ErrChangelogConflict) {
		t.Fatalf("expected ErrChangelogConflict with RejectIfPublished, got %v", err)
	}

	// Verify publicChangelogURL rejects malformed/credentialed URLs safely.
	for _, bad := range []string{"", "javascript:alert(1)", "https://user:pass@example.com", "https://example.com?a=1", "https://example.com#frag", "https://example.com/a b"} {
		badBot := NewBot(Config{PublicBaseURL: bad}, nil, nil, nil)
		if got := badBot.publicChangelogURL(); got != "" {
			t.Fatalf("expected empty changelog URL for %q, got %q", bad, got)
		}
		_ = badBot.Shutdown(ctx)
	}

	// Verify Plan C /join panel keeps distinct custom_ids for overflow menu and collapsible notice button.
	notice := &ttsui.JoinChangelogNotice{
		Entries:       []ttsui.ChangelogEntryView{{Slug: "v1.1.0", Version: "v1.1.0", Categories: cats, Title: "音質改善", Lead: "改善しました"}},
		OverflowCount: 1,
		ChangelogURL:  "https://voicett.liria.me/changelog",
	}
	rawPanelWithNotice, err := json.Marshal(ttsui.BuildJoinPanelComponents(i18n.LocaleJA, 1, 2, store.GuildSettings{VolumePercent: 100, SpeedScale: 1.0}, "", notice))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawPanelWithNotice), ttsui.CustomIDJoinOpenChangelog) || !strings.Contains(string(rawPanelWithNotice), ttsui.CustomIDJoinNoticeChangelog) {
		t.Fatalf("expected distinct custom_ids %s and %s in join panel with notice", ttsui.CustomIDJoinOpenChangelog, ttsui.CustomIDJoinNoticeChangelog)
	}

	// Deleting a published item maps to ErrChangelogBadRequest.
	if _, err := b.AdminDeleteChangelog(ctx, r2.Item.ID); !errors.Is(err, ErrChangelogBadRequest) {
		t.Fatalf("expected ErrChangelogBadRequest deleting published entry, got %v", err)
	}

	// Duplicate version on create maps to ErrChangelogConflict.
	if _, err := b.AdminCreateChangelog(ctx, AdminChangelogUpsertRequest{
		Version: "v1.1.0",
		TitleJA: "重複",
		BodyJA:  "重複本文",
	}); !errors.Is(err, ErrChangelogConflict) {
		t.Fatalf("expected ErrChangelogConflict, got %v", err)
	}

	// Slash command localizations cover all commands including /settings language.
	cmds := buildSlashCommands()
	var sawSettingsLang bool
	for _, raw := range cmds {
		sc := raw.(discord.SlashCommandCreate)
		if sc.DescriptionLocalizations[discord.LocaleEnglishUS] == "" || sc.DescriptionLocalizations[discord.LocaleJapanese] == "" {
			t.Fatalf("command /%s missing ja/en-US description localizations", sc.Name)
		}
		if sc.Name == "settings" {
			for _, opt := range sc.Options {
				if so, ok := opt.(discord.ApplicationCommandOptionString); ok && so.Name == "language" {
					sawSettingsLang = true
				}
			}
		}
	}
	if !sawSettingsLang {
		t.Fatal("expected /settings to expose language option")
	}
}

func TestES256WebSyncSignerAndPostPublishCall(t *testing.T) {
	t.Parallel()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	pemStr := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))

	var receivedAuth string
	var receivedBody webPostPublishRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/internal/changelog/post-publish" {
			http.NotFound(w, r)
			return
		}
		receivedAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&receivedBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"github_release_url":"https://github.com/liria24/voicett/releases/tag/v1.0.0"}`))
	}))
	defer srv.Close()

	b := NewBot(Config{
		PublicBaseURL:            srv.URL,
		WebSyncSigningPrivateKey: pemStr,
	}, nil, nil, nil)
	defer func() { _ = b.Shutdown(context.Background()) }()

	res := b.notifyWebPostPublish(context.Background(), 42, "v1.0.0", "discord:123")
	if !res.OK || res.GitHubReleaseURL != "https://github.com/liria24/voicett/releases/tag/v1.0.0" {
		t.Fatalf("unexpected web post-publish result: %+v", res)
	}
	if receivedBody.EntryID != 42 || receivedBody.Version != "v1.0.0" || receivedBody.TriggeredBy != "discord:123" {
		t.Fatalf("unexpected request payload: %+v", receivedBody)
	}
	token := strings.TrimPrefix(receivedAuth, "Bearer ")
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("expected 3-part JWT, got %q", receivedAuth)
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sigBytes) != 64 {
		t.Fatalf("expected 64-byte raw ES256 signature, got len=%d err=%v", len(sigBytes), err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	rInt := new(big.Int).SetBytes(sigBytes[:32])
	sInt := new(big.Int).SetBytes(sigBytes[32:])
	if !ecdsa.Verify(&priv.PublicKey, digest[:], rInt, sInt) {
		t.Fatal("ES256 signature failed public key verification")
	}
}

func TestOfficialServerChannelPermissionsAndCRUD(t *testing.T) {
	t.Parallel()
	guildID := snowflake.ID(100000000000000001)
	botID := snowflake.ID(200000000000000002)
	ownerID := snowflake.ID(300000000000000003)
	roleMember := snowflake.ID(400000000000000004)

	roles := []discord.Role{
		{ID: guildID, Permissions: discord.PermissionViewChannel | discord.PermissionSendMessages},
		{ID: roleMember, Permissions: 0},
	}
	// @everyone denied SendMessages, member explicitly allowed SendMessages -> allowed!
	perms := computeMemberChannelPermissions(guildID, botID, []snowflake.ID{roleMember}, roles, discord.PermissionOverwrites{
		discord.RolePermissionOverwrite{RoleID: guildID, Deny: discord.PermissionSendMessages},
		discord.MemberPermissionOverwrite{UserID: botID, Allow: discord.PermissionSendMessages},
	})
	if !perms.Has(discord.PermissionViewChannel) || !perms.Has(discord.PermissionSendMessages) {
		t.Fatalf("expected member allow overwrite to grant SendMessages, got %v", perms)
	}
	// Missing ViewChannel clears all channel permissions.
	hidden := computeMemberChannelPermissions(guildID, botID, []snowflake.ID{roleMember}, roles, discord.PermissionOverwrites{
		discord.RolePermissionOverwrite{RoleID: guildID, Deny: discord.PermissionViewChannel},
	})
	if hidden.Has(discord.PermissionSendMessages) {
		t.Fatalf("expected missing ViewChannel to deny SendMessages, got %v", hidden)
	}

	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(ctx)

	b := NewBot(Config{}, st, nil, nil)
	defer func() { _ = b.Shutdown(ctx) }()
	b.guildMeta.Seed([]GuildMeta{{
		ID:          guildID,
		Name:        "voicett Official",
		MemberCount: 128,
		OwnerID:     ownerID,
	}})

	initial, err := b.AdminGetOfficialServer(ctx, ownerID.String(), "")
	if err != nil {
		t.Fatal(err)
	}
	if initial.Configured || len(initial.EligibleGuilds) != 1 || initial.EligibleGuilds[0].PermissionRole != "owner" {
		t.Fatalf("expected 1 owner-eligible guild, got %+v", initial)
	}

	_, err = b.AdminUpdateOfficialServer(ctx, ownerID.String(), AdminOfficialServerUpdateRequest{
		GuildID:           guildID.String(),
		ReviewChannelID:   "555555555555555555",
		AnnounceChannelID: "666666666666666666",
		AutoCrosspost:     boolPtr(true),
	})
	if !errors.Is(err, ErrOfficialServerUnavailable) {
		t.Fatalf("expected ErrOfficialServerUnavailable when Discord client is nil, got %v", err)
	}

	if _, err := st.UpsertOfficialServerSettings(ctx, store.OfficialServerSettingsInput{
		GuildID:           guildID.String(),
		ReviewChannelID:   "555555555555555555",
		AnnounceChannelID: "666666666666666666",
		AutoCrosspost:     boolPtr(true),
	}, time.Now().UTC()); err != nil {
		t.Fatalf("UpsertOfficialServerSettings: %v", err)
	}
	configured, err := b.AdminGetOfficialServer(ctx, ownerID.String(), "")
	if err != nil || !configured.Configured || configured.Settings.ReviewChannelID != "555555555555555555" {
		t.Fatalf("AdminGetOfficialServer configured unexpected: %+v err=%v", configured, err)
	}

	reset, err := b.AdminResetOfficialServer(ctx, ownerID.String())
	if err != nil || reset.Configured {
		t.Fatalf("AdminResetOfficialServer unexpected: %+v err=%v", reset, err)
	}
}
