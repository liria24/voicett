package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/liria24/voicett/internal/i18n"
	"github.com/liria24/voicett/internal/store"
	"github.com/liria24/voicett/internal/textutil"
)

const (
	discordAnnounceBodyMaxRunes = 3000
	discordReviewBodyMaxRunes   = 1100
)

// ChangelogReviewCardInput carries fields needed to render the official review channel draft/published card.
type ChangelogReviewCardInput struct {
	Entry            store.ChangelogEntry
	AdminEditURL     string
	PublicWebURL     string
	PublishedByLabel string
}

// ChangelogDraftFailureInput carries fields needed to render a Gemini draft failure alert in the review channel.
type ChangelogDraftFailureInput struct {
	Version        string
	Reason         string
	WorkflowRunURL string
	AdminWebURL    string
	OccurredAt     time.Time
}

// BuildChangelogReviewCard builds the Components V2 card posted in the official admin review channel.
// In draft state it exposes a confirmed Publish button and Web edit link; once published it displays
// a read-only published summary so the same release cannot be published twice.
func BuildChangelogReviewCard(in ChangelogReviewCardInput) []discord.LayoutComponent {
	ent := in.Entry
	_, catJA := formatChangelogCategories(i18n.LocaleJA, ent.Categories)
	leadJA := textutil.TruncateRunes(ent.LeadJA(), 260)
	leadEN := textutil.TruncateRunes(ent.LeadEN(), 220)

	isPublished := ent.Status == store.ChangelogStatusPublished
	accent := WarningAccentColor
	header := fmt.Sprintf("### 📝 リリース下書きレビュー: `%s`\n**%s**\n種別: %s", ent.Version, textutil.TruncateRunes(ent.TitleJA, 100), catJA)
	if isPublished {
		accent = AccentColor
		header = fmt.Sprintf("### ✅ リリース公開済み: `%s`\n**%s**\n種別: %s", ent.Version, textutil.TruncateRunes(ent.TitleJA, 100), catJA)
	}

	var meta strings.Builder
	if ent.GitFromRef != "" || ent.GitToSHA != "" {
		shortSHA := ent.GitToSHA
		if len(shortSHA) > 7 {
			shortSHA = shortSHA[:7]
		}
		if ent.GitFromRef != "" && shortSHA != "" {
			fmt.Fprintf(&meta, "対象範囲: `%s` → `%s`\n", ent.GitFromRef, shortSHA)
		} else if shortSHA != "" {
			fmt.Fprintf(&meta, "対象コミット: `%s`\n", shortSHA)
		}
	}
	notifyLabel := "有効"
	if !ent.NotifyOnJoin {
		notifyLabel = "オフ（Web・一覧のみ）"
	}
	fmt.Fprintf(&meta, "`/join` 新着通知: %s", notifyLabel)
	if isPublished && ent.PublishedAt != nil {
		fmt.Fprintf(&meta, "\n公開日時: %s UTC", ent.PublishedAt.UTC().Format("2006/01/02 15:04"))
	}
	if isPublished && strings.TrimSpace(in.PublishedByLabel) != "" {
		fmt.Fprintf(&meta, "\n公開実行: %s", strings.TrimSpace(in.PublishedByLabel))
	}

	var preview strings.Builder
	preview.WriteString("**🇯🇵 日本語プレビュー**\n")
	if leadJA != "" {
		preview.WriteString(leadJA)
	} else {
		preview.WriteString(textutil.TruncateRunes(ent.BodyJA, discordReviewBodyMaxRunes))
	}
	preview.WriteString("\n\n**🇬🇧 English Preview**\n")
	if strings.TrimSpace(ent.TitleEN) != "" || strings.TrimSpace(ent.BodyEN) != "" {
		if strings.TrimSpace(ent.TitleEN) != "" {
			fmt.Fprintf(&preview, "**%s**\n", textutil.TruncateRunes(ent.TitleEN, 100))
		}
		if leadEN != "" {
			preview.WriteString(leadEN)
		}
	} else {
		preview.WriteString("-# 英語版は未記入です（公開前に Web 管理画面で追記できます）")
	}

	items := []discord.ContainerSubComponent{
		discord.NewTextDisplay(header),
		discord.NewTextDisplay(meta.String()),
		discord.NewSmallSeparator(),
		discord.NewTextDisplay(textutil.TruncateRunes(preview.String(), 2200)),
	}

	var buttons []discord.ActionRowSubComponent
	if !isPublished {
		buttons = append(buttons,
			discord.NewSuccessButton("公開する", CustomIDChangelogReviewPublishPrefix+ent.Version).
				WithEmoji(discord.NewComponentEmoji("🚀")),
		)
		if strings.TrimSpace(in.AdminEditURL) != "" {
			buttons = append(buttons, discord.NewLinkButton("Web で編集", strings.TrimSpace(in.AdminEditURL)))
		}
	} else {
		if strings.TrimSpace(in.PublicWebURL) != "" {
			buttons = append(buttons, discord.NewLinkButton("Web で確認", strings.TrimSpace(in.PublicWebURL)))
		}
		if strings.TrimSpace(in.AdminEditURL) != "" {
			buttons = append(buttons, discord.NewLinkButton("管理画面を開く", strings.TrimSpace(in.AdminEditURL)))
		}
	}
	if len(buttons) > 0 {
		items = append(items, discord.NewSmallSeparator(), discord.NewActionRow(buttons...))
	}

	return []discord.LayoutComponent{
		discord.NewContainer(items...).WithAccentColor(accent),
	}
}

// BuildChangelogReviewConfirmCard builds the Ephemeral 2-step confirmation card before publishing from Discord.
func BuildChangelogReviewConfirmCard(ent store.ChangelogEntry, announceChannelID string, autoCrosspost bool) []discord.LayoutComponent {
	var checklist strings.Builder
	fmt.Fprintf(&checklist, "`%s` **%s** を公開します。よろしいですか？\n\n", ent.Version, textutil.TruncateRunes(ent.TitleJA, 100))
	checklist.WriteString("公開すると以下が実行されます：\n")
	checklist.WriteString("• 公開 `/changelog` および Atom フィードへ即時反映\n")
	if ent.NotifyOnJoin {
		checklist.WriteString("• 各サーバーの次回 `/join` 折りたたみ新着欄へ表示\n")
	}
	if strings.TrimSpace(announceChannelID) != "" {
		if autoCrosspost {
			fmt.Fprintf(&checklist, "• <#%s> へお知らせ投稿＋自動 Crosspost\n", strings.TrimSpace(announceChannelID))
		} else {
			fmt.Fprintf(&checklist, "• <#%s> へお知らせ投稿\n", strings.TrimSpace(announceChannelID))
		}
	}
	checklist.WriteString("• GitHub Release・タグの作成と公開")

	return []discord.LayoutComponent{
		discord.NewContainer(
			discord.NewTextDisplay("### 🚀 リリース公開の確認"),
			discord.NewTextDisplay(checklist.String()),
			discord.NewSmallSeparator(),
			discord.NewActionRow(
				discord.NewSuccessButton("公開を実行する", CustomIDChangelogConfirmPublishPrefix+ent.Version),
				discord.NewSecondaryButton("キャンセル", CustomIDChangelogCancelPublishPrefix+ent.Version),
			),
		).WithAccentColor(WarningAccentColor),
	}
}

// BuildChangelogDraftFailureCard builds the admin alert card when Gemini draft generation fails.
func BuildChangelogDraftFailureCard(in ChangelogDraftFailureInput) []discord.LayoutComponent {
	ver := strings.TrimSpace(in.Version)
	if ver == "" {
		ver = "（バージョン未指定）"
	}
	reason := textutil.TruncateRunes(strings.TrimSpace(in.Reason), 600)
	if reason == "" {
		reason = "AI ドラフト生成中にエラーが発生しました。GitHub Actions のログを確認してください。"
	}
	ts := in.OccurredAt
	if ts.IsZero() {
		ts = time.Now().UTC()
	}

	body := fmt.Sprintf(
		"バージョン: `%s`\n発生時刻: %s UTC\n\n**原因の要約**\n%s\n\n-# フォールバック下書きは自動作成していません。管理画面からリトライするか、手動で下書きを作成してください。",
		ver,
		ts.UTC().Format("2006/01/02 15:04"),
		reason,
	)

	items := []discord.ContainerSubComponent{
		discord.NewTextDisplay("### ⚠️ 変更履歴ドラフト生成に失敗しました"),
		discord.NewTextDisplay(body),
	}
	var buttons []discord.ActionRowSubComponent
	if strings.TrimSpace(in.WorkflowRunURL) != "" {
		buttons = append(buttons, discord.NewLinkButton("GitHub Actions ログ", strings.TrimSpace(in.WorkflowRunURL)))
	}
	if strings.TrimSpace(in.AdminWebURL) != "" {
		buttons = append(buttons, discord.NewLinkButton("管理画面を開く", strings.TrimSpace(in.AdminWebURL)))
	}
	if len(buttons) > 0 {
		items = append(items, discord.NewSmallSeparator(), discord.NewActionRow(buttons...))
	}

	return []discord.LayoutComponent{
		discord.NewContainer(items...).WithAccentColor(DangerAccentColor),
	}
}

// BuildChangelogAnnouncementCard builds the Japanese public announcement card for the official server's
// #announcements channel. Includes a 🌐 Translate button (Ephemeral EN) plus an inline web anchor link
// inside the body so Crosspost followers can still reach the English/full changelog even where Discord
// disables interactive buttons on crossposted messages.
func BuildChangelogAnnouncementCard(ent store.ChangelogEntry, publicChangelogURL string) []discord.LayoutComponent {
	mJA := i18n.Catalog(i18n.LocaleJA)
	emoji, catLabels := formatChangelogCategories(i18n.LocaleJA, ent.Categories)

	pubDate := ent.UpdatedAt
	if ent.PublishedAt != nil && !ent.PublishedAt.IsZero() {
		pubDate = *ent.PublishedAt
	}
	header := fmt.Sprintf(
		"## %s voicett %s · %s\n-# %s · %s",
		emoji,
		ent.Version,
		textutil.TruncateRunes(ent.TitleJA, 100),
		catLabels,
		pubDate.UTC().Format(mJA.ChangelogDateLayout),
	)

	body := textutil.TruncateRunes(strings.TrimSpace(ent.BodyJA), discordAnnounceBodyMaxRunes)
	anchorURL := ""
	if base := strings.TrimSpace(publicChangelogURL); base != "" {
		anchorURL = base + "#" + ent.Version
		body += fmt.Sprintf("\n\n-# 詳細・英語版（English）: <%s>", anchorURL)
	}

	buttons := []discord.ActionRowSubComponent{
		discord.NewSecondaryButton(mJA.ChangelogTranslateBtn, CustomIDChangelogTranslatePrefix+ent.Version).
			WithEmoji(discord.NewComponentEmoji("🌐")),
	}
	if anchorURL != "" {
		buttons = append(buttons, discord.NewLinkButton(mJA.ChangelogBtnWeb, anchorURL))
	}

	return []discord.LayoutComponent{
		discord.NewContainer(
			discord.NewTextDisplay(header),
			discord.NewSmallSeparator(),
			discord.NewTextDisplay(body),
			discord.NewSmallSeparator(),
			discord.NewActionRow(buttons...),
		).WithAccentColor(UpdateAccentColor),
	}
}

// BuildChangelogTranslateCard builds the Ephemeral English translation card returned when clicking 🌐 Translate.
func BuildChangelogTranslateCard(ent store.ChangelogEntry, publicChangelogURL string) []discord.LayoutComponent {
	mEN := i18n.Catalog(i18n.LocaleEN)
	emoji, catLabels := formatChangelogCategories(i18n.LocaleEN, ent.Categories)

	pubDate := ent.UpdatedAt
	if ent.PublishedAt != nil && !ent.PublishedAt.IsZero() {
		pubDate = *ent.PublishedAt
	}

	title := strings.TrimSpace(ent.TitleEN)
	body := strings.TrimSpace(ent.BodyEN)
	if title == "" {
		title = ent.TitleJA + mEN.ChangelogFallbackJaSuffix
	}
	if body == "" {
		body = mEN.ChangelogTranslateFallbackNote + "\n\n" + textutil.TruncateRunes(strings.TrimSpace(ent.BodyJA), 2400)
	} else {
		body = textutil.TruncateRunes(body, discordAnnounceBodyMaxRunes)
	}

	header := fmt.Sprintf(
		"## %s voicett %s · %s\n-# %s · %s",
		emoji,
		ent.Version,
		textutil.TruncateRunes(title, 100),
		catLabels,
		pubDate.UTC().Format(mEN.ChangelogDateLayout),
	)

	items := []discord.ContainerSubComponent{
		discord.NewTextDisplay(header),
		discord.NewSmallSeparator(),
		discord.NewTextDisplay(body),
	}
	if base := strings.TrimSpace(publicChangelogURL); base != "" {
		items = append(items,
			discord.NewSmallSeparator(),
			discord.NewActionRow(
				discord.NewLinkButton(mEN.ChangelogBtnWeb, base+"#"+ent.Version),
			),
		)
	}

	return []discord.LayoutComponent{
		discord.NewContainer(items...).WithAccentColor(UpdateAccentColor),
	}
}

// BuildOfficialServerTestReviewCard builds a minimal test message sent from /admin/settings to verify channel permissions.
func BuildOfficialServerTestReviewCard(sentAt time.Time) []discord.LayoutComponent {
	if sentAt.IsZero() {
		sentAt = time.Now().UTC()
	}
	return []discord.LayoutComponent{
		discord.NewContainer(
			discord.NewTextDisplay("### ✅ 公式サーバー管理者チャンネル接続テスト"),
			discord.NewTextDisplay(fmt.Sprintf(
				"voicett 管理画面からのテスト通知が正常に届きました。\n下書き完成通知やドラフト生成エラー通知がこのチャンネルへ配信されます。\n-# 送信時刻: %s UTC",
				sentAt.UTC().Format("2006/01/02 15:04:05"),
			)),
		).WithAccentColor(AccentColor),
	}
}
