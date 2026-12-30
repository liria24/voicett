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

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/testkit"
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
	t.Parallel()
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
			testkit.AssertComponentsV2(t, card, testkit.V2CheckOptions{
				RequireNoSection: avatar == "",
			})
			raw, err := json.Marshal(card)
			if err != nil {
				t.Fatalf("marshal card: %v", err)
			}
			if avatar != "" && !strings.Contains(string(raw), `"type":9`) {
				t.Fatalf("expected Section when avatar present, got %s", string(raw))
			}
		}

		modal := BuildEditModalLocale(loc, "voicett")
		testkit.AssertModalV2(t, modal)
		if len(modal.Components) != 4 {
			t.Fatalf("locale=%s expected 4 modal labels, got %d", loc, len(modal.Components))
		}
	}
}

func TestFetchAttachmentIconSecurityAndMagicBytes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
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
	if _, err := fetchAttachmentIconWithHosts(ctx, i18n.LocaleJA, srv.Client(), discord.Attachment{URL: srv.URL + "/ok.png"}, defaultAllowedImageHosts, true); err == nil {
		t.Fatal("expected non-Discord host rejected")
	}
	if _, err := fetchAttachmentIconWithHosts(ctx, i18n.LocaleJA, srv.Client(), discord.Attachment{URL: "http://cdn.discordapp.com/a.png"}, defaultAllowedImageHosts, true); err == nil {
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
	t.Parallel()
	ctx := t.Context()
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
	msg, err := ApplyUpdateLocale(ctx, i18n.LocaleJA, up, 100, UpdateInput{Nick: &nick, Bio: &bio})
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
	msg, err = ApplyUpdateLocale(ctx, i18n.LocaleJA, upNickOnly, 100, UpdateInput{Nick: &nick})
	if err != nil || len(upNickOnly.calls) != 1 || !strings.Contains(msg, "ニックネームの変更") {
		t.Fatalf("unexpected nick-only result: msg=%q calls=%d err=%v", msg, len(upNickOnly.calls), err)
	}

	// 3. Reset with 403 -> retries without nick and explicitly clears avatar/banner/bio to nil/empty.
	upReset := &fakeMemberUpdater{
		fn: func(upd discord.CurrentMemberUpdate) error {
			if upd.Nick != nil {
				return forbiddenErr
			}
			return nil
		},
	}
	msg, err = ApplyResetLocale(ctx, i18n.LocaleJA, upReset, 100)
	if err != nil || len(upReset.calls) != 2 {
		t.Fatalf("unexpected reset fallback: msg=%q calls=%+v err=%v", msg, upReset.calls, err)
	}
	retry := upReset.calls[1]
	if retry.Nick != nil || !retry.Avatar.OK || retry.Avatar.Value != nil || !retry.Banner.OK || retry.Banner.Value != nil || retry.Bio == nil || *retry.Bio != "" {
		t.Fatalf("expected reset retry to clear avatar=nil, banner=nil, bio=\"\" without nick, got %+v", retry)
	}
}

func TestApplyUpdateSequentialAvatarAndBanner(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tinyPNG := makeTinyPNG(t)
	avatar := discord.NewIconRaw(discord.IconTypePNG, tinyPNG)
	banner := discord.NewIconRaw(discord.IconTypePNG, tinyPNG)
	nick := "読み上げ"

	// Both Avatar and Banner must be sent in separate UpdateCurrentMember requests
	// so two large Base64 payloads are never JSON-marshaled simultaneously (BOT-P01).
	up := &fakeMemberUpdater{}
	msg, err := ApplyUpdateLocale(ctx, i18n.LocaleJA, up, 100, UpdateInput{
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

func TestApplyModalUpdateSequentialAvatarAndBanner(t *testing.T) {
	ctx := context.Background()
	tinyPNG := makeTinyPNG(t)
	avatarID := snowflake.ID(1001)
	bannerID := snowflake.ID(1002)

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

func TestDetectDiscordIconTypeRedirectsChunkedOversizeAndHandlerModal(t *testing.T) {
	t.Parallel()

	// 1. Magic-byte detection for PNG, JPEG, GIF87a/89a, WEBP, and invalid payloads.
	cases := []struct {
		name string
		data []byte
		want discord.IconType
		ok   bool
	}{
		{"png", []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00}, discord.IconTypePNG, true},
		{"jpeg", []byte{0xFF, 0xD8, 0xFF, 0xE0}, discord.IconTypeJPEG, true},
		{"gif87a", []byte("GIF87a0000"), discord.IconTypeGIF, true},
		{"gif89a", []byte("GIF89a0000"), discord.IconTypeGIF, true},
		{"webp", []byte("RIFF\x00\x00\x00\x00WEBP"), discord.IconTypeWEBP, true},
		{"svg rejected", []byte("<svg></svg>"), "", false},
		{"truncated", []byte{0x89, 'P'}, "", false},
	}
	for _, tc := range cases {
		got, ok := detectDiscordIconType(tc.data)
		if ok != tc.ok || got != tc.want {
			t.Errorf("%s: got (%q, %v), want (%q, %v)", tc.name, got, ok, tc.want, tc.ok)
		}
	}

	// 2. Redirect loop exceeding maxRedirectHops and chunked response > maxProfileImageBytes must be rejected.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redir":
			http.Redirect(w, r, "/redir", http.StatusFound)
		case "/oversize-chunked":
			if f, ok := w.(http.Flusher); ok {
				f.Flush() // force chunked transfer encoding (Content-Length = -1)
			}
			chunk := make([]byte, 64*1024)
			for written := 0; written <= maxProfileImageBytes; written += len(chunk) {
				_, _ = w.Write(chunk)
			}
		}
	}))
	defer srv.Close()
	su, _ := url.Parse(srv.URL)
	allowed := map[string]bool{strings.ToLower(su.Hostname()): true}

	if _, err := fetchAttachmentIconWithHosts(context.Background(), i18n.LocaleJA, srv.Client(), discord.Attachment{URL: srv.URL + "/redir"}, allowed, false); err == nil {
		t.Fatal("expected redirect loop exceeding maxRedirectHops to fail")
	}
	if _, err := fetchAttachmentIconWithHosts(context.Background(), i18n.LocaleJA, srv.Client(), discord.Attachment{URL: srv.URL + "/oversize-chunked"}, allowed, false); err == nil {
		t.Fatal("expected chunked image exceeding 8 MiB to fail")
	}

	// 3. Handler.HandleComponent(edit) opens Modal V2 directly (never calling DeferUpdateMessage).
	h := NewHandler(HandlerConfig{Prefix: "voicett", BotDisplayName: "voicett"})
	var respTypes []discord.InteractionResponseType
	var gotModal discord.ModalCreate
	compEv := &events.ComponentInteractionCreate{
		Respond: func(rt discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			respTypes = append(respTypes, rt)
			if m, ok := data.(discord.ModalCreate); ok {
				gotModal = m
			}
			return nil
		},
	}
	if !h.HandleComponent(compEv, snowflake.ID(100), CustomIDEdit("voicett"), true) {
		t.Fatal("expected HandleComponent to match edit custom_id")
	}
	if len(respTypes) != 1 || respTypes[0] != discord.InteractionResponseTypeModal {
		t.Fatalf("HandleComponent(edit) must open modal directly without Defer, got %v", respTypes)
	}
	testkit.AssertModalV2(t, gotModal)

	// Unrelated custom_id returns false without responding.
	if h.HandleComponent(compEv, snowflake.ID(100), "unrelated:id", true) {
		t.Fatal("expected unrelated custom_id to return false")
	}

	// HandleModalSubmit denies non-manager ephemerally and returns false for unrelated modal.
	var modalDenied bool
	modalEv := &events.ModalSubmitInteractionCreate{
		ModalSubmitInteraction: discord.ModalSubmitInteraction{
			Data: discord.ModalSubmitInteractionData{CustomID: CustomIDModal("voicett")},
		},
		Respond: func(rt discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			if rt == discord.InteractionResponseTypeCreateMessage {
				if mc, ok := data.(discord.MessageCreate); ok && mc.Flags.Has(discord.MessageFlagEphemeral) {
					modalDenied = true
				}
			}
			return nil
		},
	}
	if !h.HandleModalSubmit(modalEv, snowflake.ID(100), false) || !modalDenied {
		t.Fatalf("expected non-manager HandleModalSubmit to reply ephemerally, denied=%v", modalDenied)
	}
	modalEv.Data.CustomID = "other:modal"
	if h.HandleModalSubmit(modalEv, snowflake.ID(100), true) {
		t.Fatal("expected unrelated modal custom_id to return false")
	}
}
