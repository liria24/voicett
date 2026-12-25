package guildprofile

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/omit"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/i18n"
)

type fakeMemberUpdater struct {
	calls []discord.CurrentMemberUpdate
	fn    func(upd discord.CurrentMemberUpdate) error
}

func (f *fakeMemberUpdater) UpdateCurrentMember(_ snowflake.ID, upd discord.CurrentMemberUpdate, _ ...rest.RequestOpt) (*discord.Member, error) {
	f.calls = append(f.calls, upd)
	if f.fn != nil {
		if err := f.fn(upd); err != nil {
			return nil, err
		}
	}
	return &discord.Member{}, nil
}

func makeTinyPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestProfileCardAndModalConstraints(t *testing.T) {
	cmd := BuildCommand()
	if cmd.Name != "profile" {
		t.Fatalf("expected /profile, got %q", cmd.Name)
	}
	if !cmd.DefaultMemberPermissions.OK || cmd.DefaultMemberPermissions.Value == nil || *cmd.DefaultMemberPermissions.Value != discord.PermissionManageGuild {
		t.Fatalf("expected ManageGuild default permission, got %+v", cmd.DefaultMemberPermissions)
	}

	if cmd.DescriptionLocalizations[discord.LocaleEnglishUS] == "" || cmd.DescriptionLocalizations[discord.LocaleJapanese] == "" {
		t.Fatalf("expected /profile DescriptionLocalizations for ja and en-US, got %+v", cmd.DescriptionLocalizations)
	}

	for _, loc := range []i18n.Locale{i18n.LocaleJA, i18n.LocaleEN} {
		for _, avatar := range []string{"https://cdn.discordapp.com/embed/avatars/0.png", ""} {
			card := BuildCardLocale(loc, "tts", "TTS Bot", avatar, "読み上げ機能を案内するサンプル Bio", 0x22C55E, "")
			raw, err := json.Marshal(card)
			if err != nil {
				t.Fatalf("marshal card: %v", err)
			}
			s := string(raw)
			if avatar == "" && strings.Contains(s, `"type":9`) {
				t.Fatalf("expected no Section when avatar empty, got %s", s)
			}
			if avatar != "" && !strings.Contains(s, `"type":9`) {
				t.Fatalf("expected Section when avatar present, got %s", s)
			}
			for _, forbidden := range []string{"ManageGuild", "CHANGE_NICKNAME", "voicevox-go", "$0", "RE2", "%v"} {
				if strings.Contains(s, forbidden) {
					t.Fatalf("card JSON contains forbidden token %q", forbidden)
				}
			}
			// Count components and overflow items.
			var root any
			_ = json.Unmarshal(raw, &root)
			total, maxOverflow := 0, 0
			var walk func(any)
			walk = func(n any) {
				switch v := n.(type) {
				case []any:
					for _, e := range v {
						walk(e)
					}
				case map[string]any:
					if tv, ok := v["type"].(float64); ok {
						total++
						if int(tv) == int(discord.ComponentTypeOverflowMenu) {
							items := 0
							if groups, ok := v["groups"].([]any); ok {
								for _, g := range groups {
									if gm, ok := g.(map[string]any); ok {
										if gc, ok := gm["components"].([]any); ok {
											items += len(gc)
										}
									}
								}
							}
							if items > maxOverflow {
								maxOverflow = items
							}
						}
					}
					for _, child := range v {
						walk(child)
					}
				}
			}
			walk(root)
			if total > 40 || maxOverflow > 8 {
				t.Fatalf("locale=%s card exceeds limits: total=%d maxOverflow=%d", loc, total, maxOverflow)
			}
		}

		modal := BuildEditModalLocale(loc, "vrcitems")
		if utf8.RuneCountInString(modal.Title) > 45 {
			t.Fatalf("locale=%s modal title exceeds 45 runes: %q", loc, modal.Title)
		}
		if len(modal.Components) != 4 {
			t.Fatalf("locale=%s expected 4 modal labels, got %d", loc, len(modal.Components))
		}
		for _, c := range modal.Components {
			lbl, ok := c.(discord.LabelComponent)
			if !ok {
				t.Fatalf("locale=%s expected LabelComponent, got %T", loc, c)
			}
			if utf8.RuneCountInString(lbl.Label) > 45 || utf8.RuneCountInString(lbl.Description) > 100 {
				t.Fatalf("locale=%s label/desc too long: %q / %q", loc, lbl.Label, lbl.Description)
			}
		}
	}
}

func TestResetMarshalsNullAvatarAndBanner(t *testing.T) {
	empty := ""
	upd := discord.CurrentMemberUpdate{
		Nick:   &empty,
		Bio:    &empty,
		Avatar: omit.New[*discord.Icon](nil),
		Banner: omit.New[*discord.Icon](nil),
	}
	raw, err := json.Marshal(upd)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if !strings.Contains(s, `"avatar":null`) || !strings.Contains(s, `"banner":null`) {
		t.Fatalf("expected explicit null avatar & banner, got %s", s)
	}
}

func TestFetchAttachmentIconSecurityAndMagicBytes(t *testing.T) {
	ctx := context.Background()
	tinyPNG := makeTinyPNG(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.png":
			_, _ = w.Write(tinyPNG)
		case "/fake.png":
			_, _ = w.Write([]byte("<html>not an image</html>"))
		case "/big.png":
			w.Header().Set("Content-Length", "9000000")
			_, _ = w.Write(tinyPNG)
		case "/redirect-evil":
			http.Redirect(w, r, "https://evil.example/a.png", http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	allowed := map[string]bool{strings.ToLower(u.Hostname()): true}

	// SSRF rejected by default host allowlist and https requirement.
	if _, err := FetchAttachmentIcon(ctx, srv.Client(), discord.Attachment{URL: srv.URL + "/ok.png"}); err == nil {
		t.Fatal("expected non-Discord host rejected")
	}
	if _, err := FetchAttachmentIcon(ctx, srv.Client(), discord.Attachment{URL: "http://cdn.discordapp.com/a.png"}); err == nil {
		t.Fatal("expected http scheme rejected")
	}
	// Redirect to non-allowed host rejected.
	if _, err := fetchAttachmentIconWithHosts(ctx, i18n.LocaleJA, srv.Client(), discord.Attachment{URL: srv.URL + "/redirect-evil"}, allowed, false); err == nil {
		t.Fatal("expected redirect to evil host rejected")
	}
	// Spoofed HTML disguised as .png rejected.
	if _, err := fetchAttachmentIconWithHosts(ctx, i18n.LocaleJA, srv.Client(), discord.Attachment{URL: srv.URL + "/fake.png"}, allowed, false); err == nil {
		t.Fatal("expected spoofed HTML rejected")
	}
	// Oversized rejected.
	if _, err := fetchAttachmentIconWithHosts(ctx, i18n.LocaleJA, srv.Client(), discord.Attachment{URL: srv.URL + "/big.png"}, allowed, false); err == nil {
		t.Fatal("expected oversized attachment rejected")
	}
	// Valid PNG succeeds.
	icon, err := fetchAttachmentIconWithHosts(ctx, i18n.LocaleJA, srv.Client(), discord.Attachment{URL: srv.URL + "/ok.png"}, allowed, false)
	if err != nil || icon == nil || icon.Type != discord.IconTypePNG {
		t.Fatalf("expected valid PNG icon, got icon=%+v err=%v", icon, err)
	}
}

func TestApplyUpdateAndResetForbiddenFallback(t *testing.T) {
	ctx := context.Background()
	forbiddenErr := &rest.Error{
		Response: &http.Response{StatusCode: http.StatusForbidden},
		Code:     rest.JSONErrorCodeMissingAccess,
		Message:  "Missing Permissions",
	}

	nick := "読み上げくん"
	bio := "新しい紹介文"

	// 1. Nick + Bio with 403 -> retries Bio only and returns partial success notice without raw permission name.
	up := &fakeMemberUpdater{
		fn: func(upd discord.CurrentMemberUpdate) error {
			if upd.Nick != nil {
				return forbiddenErr
			}
			return nil
		},
	}
	msg, err := ApplyUpdate(ctx, up, 100, UpdateInput{Nick: &nick, Bio: &bio})
	if err != nil {
		t.Fatalf("expected graceful fallback, got err=%v", err)
	}
	if len(up.calls) != 2 || up.calls[1].Nick != nil || up.calls[1].Bio == nil {
		t.Fatalf("expected retry without nick, got %+v", up.calls)
	}
	if !strings.Contains(msg, "ニックネームの変更") || strings.Contains(msg, "CHANGE_NICKNAME") {
		t.Fatalf("unexpected fallback message: %q", msg)
	}

	// 2. Nick-only with 403 -> no retry, returns polite notice.
	upNickOnly := &fakeMemberUpdater{fn: func(discord.CurrentMemberUpdate) error { return forbiddenErr }}
	msg, err = ApplyUpdate(ctx, upNickOnly, 100, UpdateInput{Nick: &nick})
	if err != nil || len(upNickOnly.calls) != 1 || !strings.Contains(msg, "ニックネームの変更") {
		t.Fatalf("unexpected nick-only result: msg=%q calls=%d err=%v", msg, len(upNickOnly.calls), err)
	}

	// 3. Reset with 403 -> retries without nick and clears avatar/banner/bio.
	upReset := &fakeMemberUpdater{
		fn: func(upd discord.CurrentMemberUpdate) error {
			if upd.Nick != nil {
				return forbiddenErr
			}
			return nil
		},
	}
	msg, err = ApplyReset(ctx, upReset, 100)
	if err != nil || len(upReset.calls) != 2 || upReset.calls[1].Nick != nil || !upReset.calls[1].Avatar.OK {
		t.Fatalf("unexpected reset fallback: msg=%q calls=%+v err=%v", msg, upReset.calls, err)
	}
}

func TestApplyUpdateSequentialAvatarAndBanner(t *testing.T) {
	ctx := context.Background()
	tinyPNG := makeTinyPNG(t)
	avatar := discord.NewIconRaw(discord.IconTypePNG, tinyPNG)
	banner := discord.NewIconRaw(discord.IconTypePNG, tinyPNG)
	nick := "読み上げ"

	// Both Avatar and Banner must be sent in separate UpdateCurrentMember requests
	// so two large Base64 payloads are never JSON-marshaled simultaneously (BOT-P01).
	up := &fakeMemberUpdater{}
	msg, err := ApplyUpdate(ctx, up, 100, UpdateInput{
		Nick:   &nick,
		Avatar: avatar,
		Banner: banner,
	})
	if err != nil {
		t.Fatalf("expected sequential update to succeed, got err=%v", err)
	}
	if len(up.calls) != 2 {
		t.Fatalf("expected 2 sequential UpdateCurrentMember calls, got %d", len(up.calls))
	}
	if !up.calls[0].Avatar.OK || up.calls[0].Banner.OK {
		t.Fatalf("first call must carry avatar only, got avatar=%v banner=%v", up.calls[0].Avatar.OK, up.calls[0].Banner.OK)
	}
	if up.calls[1].Avatar.OK || !up.calls[1].Banner.OK {
		t.Fatalf("second call must carry banner only, got avatar=%v banner=%v", up.calls[1].Avatar.OK, up.calls[1].Banner.OK)
	}
	if !strings.Contains(msg, "ニックネーム・アバター・バナー") {
		t.Fatalf("unexpected notice: %q", msg)
	}
}

func TestParseUpdateFromModalCombinedSizeBound(t *testing.T) {
	ctx := context.Background()
	tinyPNG := makeTinyPNG(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(tinyPNG)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	allowed := map[string]bool{strings.ToLower(u.Hostname()): true}

	avatarID := snowflake.ID(1001)
	bannerID := snowflake.ID(1002)
	data := discord.ModalSubmitInteractionData{
		CustomID: CustomIDModal("voicett"),
		Components: []discord.LayoutComponent{
			discord.NewLabel("アバター", discord.FileUploadComponent{CustomID: "avatar", Values: []snowflake.ID{avatarID}}),
			discord.NewLabel("バナー", discord.FileUploadComponent{CustomID: "banner", Values: []snowflake.ID{bannerID}}),
		},
		Resolved: discord.ResolvedData{
			Attachments: map[snowflake.ID]discord.Attachment{
				avatarID: {ID: avatarID, URL: srv.URL + "/a.png", Size: 5 * 1024 * 1024},
				bannerID: {ID: bannerID, URL: srv.URL + "/b.png", Size: 5 * 1024 * 1024},
			},
		},
	}
	if _, err := parseUpdateFromModalWithHosts(ctx, i18n.LocaleJA, data, srv.Client(), allowed, false); err == nil {
		t.Fatal("expected combined >8MB attachment pair to be rejected by ParseUpdateFromModal")
	}

	// Sequential modal apply handles avatar then banner without holding both in memory at once.
	var fetchOrder []string
	seqSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetchOrder = append(fetchOrder, r.URL.Path)
		_, _ = w.Write(tinyPNG)
	}))
	defer seqSrv.Close()
	su, _ := url.Parse(seqSrv.URL)
	seqAllowed := map[string]bool{strings.ToLower(su.Hostname()): true}
	seqData := discord.ModalSubmitInteractionData{
		CustomID: CustomIDModal("voicett"),
		Components: []discord.LayoutComponent{
			discord.NewLabel("アバター", discord.FileUploadComponent{CustomID: "avatar", Values: []snowflake.ID{avatarID}}),
			discord.NewLabel("バナー", discord.FileUploadComponent{CustomID: "banner", Values: []snowflake.ID{bannerID}}),
		},
		Resolved: discord.ResolvedData{
			Attachments: map[snowflake.ID]discord.Attachment{
				avatarID: {ID: avatarID, URL: seqSrv.URL + "/avatar.png", Size: len(tinyPNG)},
				bannerID: {ID: bannerID, URL: seqSrv.URL + "/banner.png", Size: len(tinyPNG)},
			},
		},
	}
	var eventsOrder []string
	up := &fakeMemberUpdater{
		fn: func(upd discord.CurrentMemberUpdate) error {
			if upd.Avatar.OK {
				eventsOrder = append(eventsOrder, "patch-avatar")
			}
			if upd.Banner.OK {
				eventsOrder = append(eventsOrder, "patch-banner")
			}
			return nil
		},
	}
	msg, err := applyModalUpdateWithHosts(ctx, i18n.LocaleJA, up, seqSrv.Client(), 100, seqData, seqAllowed, false)
	if err != nil {
		t.Fatalf("expected sequential modal update to succeed, got err=%v", err)
	}
	if len(fetchOrder) != 2 || fetchOrder[0] != "/avatar.png" || fetchOrder[1] != "/banner.png" {
		t.Fatalf("unexpected fetch order: %v", fetchOrder)
	}
	if len(eventsOrder) != 2 || eventsOrder[0] != "patch-avatar" || eventsOrder[1] != "patch-banner" {
		t.Fatalf("unexpected patch order: %v", eventsOrder)
	}
	if !strings.Contains(msg, "アバター・バナー") {
		t.Fatalf("unexpected modal update notice: %q", msg)
	}
}

func TestHandleSlashCommandUsesConfiguredManageDeniedMsg(t *testing.T) {
	const customDenied = "⛔ カスタム権限エラーメッセージ"
	h := NewHandler(HandlerConfig{
		Prefix:          "voicett",
		BotDisplayName:  "voicett",
		ManageDeniedMsg: func(i18n.Locale) string { return customDenied },
	})
	var gotContent string
	e := &events.ApplicationCommandInteractionCreate{
		Respond: func(_ discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			if mc, ok := data.(discord.MessageCreate); ok {
				gotContent = mc.Content
			}
			return nil
		},
	}
	h.HandleSlashCommand(e, false)
	if gotContent != customDenied {
		t.Fatalf("HandleSlashCommand denied message = %q, want %q", gotContent, customDenied)
	}
}
