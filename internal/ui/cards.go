package ui

import (
	"fmt"
	"strings"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
	"github.com/liria24/voicett/internal/appemoji"
	"github.com/liria24/voicett/internal/speech"
)

// headerBlock builds a Section with a Small Thumbnail when avatarURL is non-empty,
// or returns the text blocks directly to avoid invalid Accessory-less Sections.
func headerBlock(avatarURL string, texts ...discord.TextDisplayComponent) []discord.ContainerSubComponent {
	if avatarURL == "" {
		out := make([]discord.ContainerSubComponent, 0, len(texts))
		for _, t := range texts {
			out = append(out, t)
		}
		return out
	}
	sub := make([]discord.SectionSubComponent, 0, len(texts))
	for _, t := range texts {
		sub = append(sub, t)
	}
	return []discord.ContainerSubComponent{
		discord.NewSection(sub...).WithAccessory(
			discord.NewThumbnail(avatarURL).WithSize(discord.ThumbnailSizeSmall),
		),
	}
}

func BuildHelpComponents(avatarURL string) []discord.LayoutComponent {
	collapsibleItems := []discord.CollapsibleItem{
		discord.NewCollapsibleItem(
			"基本操作",
			discord.NewTextDisplay(
				"`/join [text_channel]` 参加中の VC へ接続してチャットを読み上げ\n"+
					"`/leave` ボイスチャンネルから切断\n"+
					"`/skip [all]` 現在再生中の 1 件をスキップ（`all` で待機キューも全消去）\n"+
					"`/feedback` 不具合報告や機能要望を運営へ送信",
			),
		).WithExpanded(true),
		discord.NewCollapsibleItem(
			"自分のボイス設定",
			discord.NewTextDisplay(
				"`/voice` 自分の声設定カードを表示してボタンやメニューから編集\n"+
					"`/voice [voice] [speed]` 全エンジン横断で声や速度をその場ですぐ変更\n"+
					"※ 声の高さ・声質・適用範囲（このサーバー限定／全サーバー共通）・リセットはカードから調整できます。",
			),
		),
		discord.NewCollapsibleItem(
			"読み替え辞書・サーバー設定",
			discord.NewTextDisplay(
				"`/dict list` 読み替え辞書の一覧を表示（画面から追加・削除も可能）\n"+
					"`/dict add <word> <reading>` 単語の読み方を登録・更新\n"+
					"`/dict remove <word>` 登録済みの単語を検索して削除\n"+
					"`/settings` サーバーの既定設定を確認・変更（サーバー管理権限が必要）\n"+
					"`/profile` このサーバー専用の名前・アイコン・バナー・自己紹介を設定",
			),
		),
		discord.NewCollapsibleItem(
			"読み上げルール",
			discord.NewTextDisplay(
				"• 先頭に `;`・`；`・`/` を付けたメッセージは読み上げません\n"+
					"• URL やコードブロックは省略して読み上げます\n"+
					"• スポイラー（伏せ字）は「伏せ字」と読み上げます\n"+
					"• 長すぎるメッセージは一定の長さで「以下省略」となります\n"+
					"• VC に参加者がいなくなると自動で切断します",
			),
		),
		discord.NewCollapsibleItem(
			"OSS ライセンス・クレジット表記",
			discord.NewTextDisplay(
				"• **Open JTalk / hts_engine / NAIST-jdic / nitech_jp_atr503_m001**: Nagoya Institute of Technology & Nara Institute of Science and Technology (Modified BSD License)\n"+
					"• **HTS Voice \"Mei\" & \"Takumi\"**: Copyright (c) 2009-2018 MMDAgent Project Team, Nagoya Institute of Technology — **CC BY 3.0** (https://creativecommons.org/licenses/by/3.0/)\n"+
					"• **Chibi-TTS / Chibi-Yomi**: Simulacra Inc. — **Apache-2.0** (https://github.com/simulacra-inc/chibi-runtime)\n"+
					"• **VOICEVOX**: 各キャラクターの利用規約に基づき、必要に応じてクレジット表記（例: `VOICEVOX:ずんだもん`）をご利用ください。詳細なライセンス通知はリポジトリの `THIRD_PARTY_NOTICES.md` を参照してください。",
			),
		),
	}
	items := make([]discord.ContainerSubComponent, 0, 4)
	items = append(items, headerBlock(
		avatarURL,
		discord.NewTextDisplay("## 🗣️ voicett ヘルプ"),
		discord.NewTextDisplay("VOICEVOX・Chibi-TTS・Open JTalk の 3 つのエンジンに対応した、Discord ボイスチャンネル読み上げ Bot です。"),
	)...)
	items = append(items,
		discord.NewSmallSeparator(),
		discord.NewCollapsible(collapsibleItems...),
	)
	return []discord.LayoutComponent{
		discord.NewContainer(items...).WithAccentColor(AccentColor),
	}
}

func BuildHelpMessage(avatarURL string) discord.MessageCreate {
	return discord.NewMessageCreateV2(BuildHelpComponents(avatarURL)...).WithEphemeral(true)
}

func BuildJoinPanelComponents(vcID, textChID snowflake.ID, cfg GuildSettingsView, avatarURL string) []discord.LayoutComponent {
	vcOnlyNote := ""
	if cfg.ReadVCMembersOnly {
		vcOnlyNote = "（VC 参加者のみ）"
	}
	items := make([]discord.ContainerSubComponent, 0, 5)
	items = append(items, headerBlock(
		avatarURL,
		discord.NewTextDisplay("### 🔊 ボイスチャンネルへ接続しました"),
		discord.NewTextDisplay(fmt.Sprintf(
			"接続先 VC: <#%s>\n読み上げ対象: <#%s>%s\nサーバー音量: `%d%%` / 既定速度: `%.2fx`",
			vcID.String(), textChID.String(), vcOnlyNote, cfg.VolumePercent, cfg.SpeedScale,
		)),
	)...)
	items = append(items,
		discord.NewSmallSeparator(),
		discord.NewActionRow(
			discord.NewPrimaryButton("自分の声", CustomIDJoinOpenVoice).WithEmoji(discord.NewComponentEmoji("🎙️")),
			discord.NewSecondaryButton("スキップ", CustomIDJoinSkip).WithEmoji(discord.NewComponentEmoji("⏭️")),
			discord.NewDangerButton("切断", CustomIDJoinLeave).WithEmoji(discord.NewComponentEmoji("👋")),
			discord.NewOverflowMenu(
				discord.NewOverflowMenuGroup(
					discord.NewDefaultMenuActionItem("キューをすべてスキップ", CustomIDJoinSkipAll).
						WithEmoji(discord.NewComponentEmoji("⏩")).
						WithDescription("再生中と待機中の読み上げを全消去"),
				).WithLabel("再生操作"),
				discord.NewOverflowMenuGroup(
					discord.NewDefaultMenuActionItem("読み替え辞書", CustomIDJoinOpenDict).
						WithEmoji(discord.NewComponentEmoji("📖")).
						WithDescription("単語・正規表現の読み替え一覧"),
					discord.NewDefaultMenuActionItem("サーバー既定設定", CustomIDJoinOpenSettings).
						WithEmoji(discord.NewComponentEmoji("⚙️")).
						WithDescription("既定エンジン・音量・併読設定"),
				).WithLabel("サーバー設定"),
				discord.NewOverflowMenuGroup(
					discord.NewDefaultMenuActionItem("ヘルプ", CustomIDJoinOpenHelp).
						WithEmoji(discord.NewComponentEmoji("❓")).
						WithDescription("使い方・コマンド一覧・ライセンス"),
				).WithLabel("その他"),
			),
		),
	)
	return []discord.LayoutComponent{
		discord.NewContainer(items...).WithAccentColor(AccentColor),
	}
}

func BuildDisconnectedPanelComponents(avatarURL string) []discord.LayoutComponent {
	items := headerBlock(
		avatarURL,
		discord.NewTextDisplay("### 👋 ボイスチャンネルから切断しました"),
		discord.NewTextDisplay("再度読み上げを始める場合は `/join` を実行してください。"),
	)
	return []discord.LayoutComponent{
		discord.NewContainer(items...).WithAccentColor(MutedAccentColor),
	}
}

func BuildVoiceCard(
	req speech.SynthesisRequest,
	guildCfg GuildSettingsView,
	source string,
	voiceLabel string,
	userAvatarURL string,
	notice string,
	voiceOptions []discord.StringSelectMenuOption,
	speakerOptions []discord.StringSelectMenuOption,
	totalSpeakers int,
	emojis *appemoji.Registry,
) []discord.LayoutComponent {
	summary := strings.Builder{}
	if notice != "" {
		summary.WriteString(notice)
		summary.WriteString("\n\n")
	}
	voiceDisplay := voiceLabel
	if source == "guild_auto_assigned" {
		voiceDisplay += "（自動割り当て）"
	}
	fmt.Fprintf(&summary,
		"適用元: **%s**\nエンジン: %s\n声: **%s**\n速度: `%.2fx` / サーバー音量: `%d%%`",
		FormatVoiceSourceLabel(source),
		ProviderBadge(req.Provider, emojis),
		voiceDisplay,
		req.SpeedScale,
		guildCfg.VolumePercent,
	)

	normPitch := speech.NormalizePitchToScale(req.Provider, req.PitchScale)
	detail := strings.Builder{}
	fmt.Fprintf(&detail, "声の高さ（共通スケール -5.0〜+5.0）: `%+.1f`\n", normPitch)
	if req.Provider == speech.ProviderOpenJTalk {
		alphaText := "既定"
		if req.AlphaScale != nil {
			alphaText = fmt.Sprintf("%.3f", *req.AlphaScale)
		}
		fmt.Fprintf(&detail, "声質・声の太さ: `%s`\n", alphaText)
	}
	detail.WriteString("適用順位: 手動設定（このサーバー ＞ 全サーバー） ＞ 自動割り当て ＞ サーバー既定")

	toggleLabel := FormatProviderName(NextProvider(req.Provider)) + " に切替"

	items := make([]discord.ContainerSubComponent, 0, 10)
	items = append(items, headerBlock(
		userAvatarURL,
		discord.NewTextDisplay("### 🎙️ 自分のボイス設定"),
		discord.NewTextDisplay(summary.String()),
	)...)
	items = append(items,
		discord.NewCollapsible(
			discord.NewCollapsibleItem(
				"詳細パラメータ・設定の優先順位",
				discord.NewTextDisplay(detail.String()),
			),
		),
		discord.NewSmallSeparator(),
	)
	items = appendVoiceSelectRows(items, voiceSelectRowConfig{
		provider:            req.Provider,
		providerCustomID:    CustomIDVoiceSelectProvider,
		providerPlaceholder: "エンジンを選択...",
		speakerCustomID:     CustomIDVoiceSelectSpeaker,
		speakerPlaceholder:  "キャラクターを選択...",
		voiceCustomID:       CustomIDVoiceSelect,
		voicePlaceholder:    "声をクイック変更...",
		stylePlaceholder:    "スタイルを選択...",
		overflowHintCommand: "/voice voice:",
		voiceOptions:        voiceOptions,
		speakerOptions:      speakerOptions,
		totalSpeakers:       totalSpeakers,
		emojis:              emojis,
	})
	items = append(items, discord.NewActionRow(
		discord.NewPrimaryButton("詳細設定を編集", CustomIDVoiceEdit).WithEmoji(discord.NewComponentEmoji("🎛️")),
		discord.NewSecondaryButton("ランダムに引き直す", CustomIDVoiceReroll).WithEmoji(emojis.ComponentEmoji(appemoji.EmojiDice, "🎲")),
		discord.NewOverflowMenu(
			discord.NewOverflowMenuGroup(
				discord.NewDefaultMenuActionItem(toggleLabel, CustomIDVoiceToggleProvider).
					WithEmoji(discord.NewComponentEmoji("🔁")).
					WithDescription("次の読み上げエンジンへ切り替え"),
			).WithLabel("エンジン切替"),
			discord.NewOverflowMenuGroup(
				discord.NewDangerMenuActionItem("このサーバー限定をリセット", CustomIDVoiceResetGuild).
					WithDescription("このサーバーだけの個別設定を削除"),
				discord.NewDangerMenuActionItem("全サーバー共通をリセット", CustomIDVoiceResetGlobal).
					WithDescription("全サーバー共通の個別設定を削除"),
				discord.NewDangerMenuActionItem("すべてリセット", CustomIDVoiceResetAll).
					WithDescription("すべての個別設定を削除してサーバー既定へ"),
			).WithLabel("設定のリセット"),
		),
	))

	return []discord.LayoutComponent{
		discord.NewContainer(items...).WithAccentColor(AccentColor),
	}
}

func BuildDictListComponents(entries []DictEntryView, page int, canManage bool, allowMemberDict bool, notice string) []discord.LayoutComponent {
	totalPages := max(1, (len(entries)+DictPageSize-1)/DictPageSize)
	if page < 0 {
		page = 0
	}
	if page >= totalPages {
		page = totalPages - 1
	}

	header := strings.Builder{}
	header.WriteString("### 📖 読み替え辞書")
	if notice != "" {
		header.WriteString("\n")
		header.WriteString(notice)
	}
	fmt.Fprintf(&header, "\n登録数: `%d / %d 件` • ページ `%d / %d`", len(entries), speech.MaxDictEntriesPerGuild, page+1, totalPages)

	var body string
	if len(entries) == 0 {
		body = "このサーバーの読み替え辞書はまだ登録されていません。"
	} else {
		start := page * DictPageSize
		end := min(len(entries), start+DictPageSize)
		var out strings.Builder
		for _, ent := range entries[start:end] {
			kind := "単語"
			if ent.IsRegex {
				kind = "正規表現"
			}
			fmt.Fprintf(&out, "- `#%d` %s（優先度 %d）: `%s` → `%s`\n", ent.EntryID, kind, ent.Priority, ent.Pattern, ent.Replacement)
		}
		body = strings.TrimRight(out.String(), "\n")
	}

	var rowItems []discord.ActionRowSubComponent
	if totalPages > 1 {
		rowItems = append(rowItems,
			discord.NewSecondaryButton("前へ", fmt.Sprintf("%s%d", CustomIDDictPagePrefix, page-1)).
				WithEmoji(discord.NewComponentEmoji("◀️")).
				WithDisabled(page == 0),
			discord.NewSecondaryButton("次へ", fmt.Sprintf("%s%d", CustomIDDictPagePrefix, page+1)).
				WithEmoji(discord.NewComponentEmoji("▶️")).
				WithDisabled(page >= totalPages-1),
		)
	}
	if canManage {
		rowItems = append(rowItems,
			discord.NewPrimaryButton("ルールを追加", fmt.Sprintf("%s%d", CustomIDDictAddPrefix, page)).WithEmoji(discord.NewComponentEmoji("➕")),
			discord.NewOverflowMenu(
				discord.NewOverflowMenuGroup(
					discord.NewDangerMenuActionItem("ルールを削除", fmt.Sprintf("%s%d", CustomIDDictRemovePrefix, page)).
						WithEmoji(discord.NewComponentEmoji("🗑️")).
						WithDescription("登録済みの単語または ID を削除"),
					discord.NewDefaultMenuActionItem("一覧を更新", fmt.Sprintf("%s%d", CustomIDDictRefreshPrefix, page)).
						WithEmoji(discord.NewComponentEmoji("🔄")).
						WithDescription("最新の辞書内容を再読み込み"),
				).WithLabel("辞書操作"),
			),
		)
	} else if allowMemberDict {
		rowItems = append(rowItems,
			discord.NewPrimaryButton("単語を追加", fmt.Sprintf("%s%d", CustomIDDictAddPrefix, page)).WithEmoji(discord.NewComponentEmoji("➕")),
			discord.NewOverflowMenu(
				discord.NewOverflowMenuGroup(
					discord.NewDangerMenuActionItem("単語を削除", fmt.Sprintf("%s%d", CustomIDDictRemovePrefix, page)).
						WithEmoji(discord.NewComponentEmoji("🗑️")).
						WithDescription("通常単語の登録を削除"),
					discord.NewDefaultMenuActionItem("一覧を更新", fmt.Sprintf("%s%d", CustomIDDictRefreshPrefix, page)).
						WithEmoji(discord.NewComponentEmoji("🔄")).
						WithDescription("最新の辞書内容を再読み込み"),
				).WithLabel("辞書操作"),
			),
		)
	} else {
		rowItems = append(rowItems,
			discord.NewSecondaryButton("一覧を更新", fmt.Sprintf("%s%d", CustomIDDictRefreshPrefix, page)).
				WithEmoji(discord.NewComponentEmoji("🔄")),
		)
	}

	rulesText := "• 優先度が高い順（同じ場合は登録 ID 順）に適用されます\n• 1 サーバーあたり最大 200 件まで登録できます"
	if allowMemberDict {
		rulesText += "\n• 一般メンバーは通常単語の追加・削除が可能です（正規表現・優先度調整は管理者限定）"
	} else {
		rulesText += "\n• 辞書の追加・削除はサーバー管理権限を持つメンバーのみ利用できます"
	}

	items := []discord.ContainerSubComponent{
		discord.NewTextDisplay(header.String()),
		discord.NewSmallSeparator(),
		discord.NewTextDisplay(body),
		discord.NewCollapsible(
			discord.NewCollapsibleItem(
				"辞書の適用ルール",
				discord.NewTextDisplay(rulesText),
			),
		),
		discord.NewSmallSeparator(),
		discord.NewActionRow(rowItems...),
	}
	return []discord.LayoutComponent{
		discord.NewContainer(items...).WithAccentColor(AccentColor),
	}
}

func BuildSettingsCard(
	cfg GuildSettingsView,
	voiceLabel string,
	avatarURL string,
	canManage bool,
	notice string,
	voiceOptions []discord.StringSelectMenuOption,
	speakerOptions []discord.StringSelectMenuOption,
	totalSpeakers int,
	emojis *appemoji.Registry,
) []discord.LayoutComponent {
	summary := strings.Builder{}
	if notice != "" {
		summary.WriteString(notice)
		summary.WriteString("\n\n")
	}
	fmt.Fprintf(&summary,
		"既定エンジン: %s\n既定の声: **%s**\n既定速度: `%.2fx` / サーバー音量: `%d%%`\nランダム自動割り当て: `%s`\nVC 内チャット併読: `%s`\nVC 参加者のみ読み上げ: `%s`\n一般メンバーの辞書編集: `%s`",
		ProviderBadge(cfg.DefaultProvider, emojis),
		voiceLabel,
		cfg.SpeedScale,
		cfg.VolumePercent,
		FormatBoolOnOff(cfg.AutoAssignVoice),
		FormatBoolOnOff(cfg.AutoReadTextInVoice),
		FormatBoolOnOff(cfg.ReadVCMembersOnly),
		FormatMemberDictLabel(cfg.AllowMemberDict),
	)

	items := make([]discord.ContainerSubComponent, 0, 8)
	items = append(items, headerBlock(
		avatarURL,
		discord.NewTextDisplay("### ⚙️ サーバー既定の読み上げ設定"),
		discord.NewTextDisplay(summary.String()),
	)...)
	items = append(items, discord.NewSmallSeparator())

	if canManage {
		items = appendVoiceSelectRows(items, voiceSelectRowConfig{
			provider:            cfg.DefaultProvider,
			providerCustomID:    CustomIDSettingsSelectProvider,
			providerPlaceholder: "既定エンジンを選択...",
			speakerCustomID:     CustomIDSettingsSelectSpeaker,
			speakerPlaceholder:  "既定キャラクターを選択...",
			voiceCustomID:       CustomIDSettingsSelectVoice,
			voicePlaceholder:    "既定の声をクイック変更...",
			stylePlaceholder:    "既定スタイルを選択...",
			overflowHintCommand: "/settings voice:",
			voiceOptions:        voiceOptions,
			speakerOptions:      speakerOptions,
			totalSpeakers:       totalSpeakers,
			emojis:              emojis,
		})
		toggleLabel := FormatProviderName(NextProvider(cfg.DefaultProvider)) + " に切替"
		items = append(items, discord.NewActionRow(
			discord.NewPrimaryButton("設定を編集", CustomIDSettingsEdit).WithEmoji(discord.NewComponentEmoji("⚙️")),
			discord.NewSecondaryButton(toggleLabel, CustomIDSettingsToggleProvider).WithEmoji(discord.NewComponentEmoji("🔁")),
			discord.NewOverflowMenu(
				discord.NewOverflowMenuGroup(
					discord.NewDefaultMenuActionItem("サーバー別プロフィール", CustomIDSettingsOpenProfile).
						WithEmoji(discord.NewComponentEmoji("🪪")).
						WithDescription("このサーバー専用の名前・アイコン・自己紹介"),
				).WithLabel("表示カスタマイズ"),
			),
		))
	} else {
		items = append(items, discord.NewTextDisplay("-# 設定を変更するには「サーバー管理」権限が必要です。"))
	}

	return []discord.LayoutComponent{
		discord.NewContainer(items...).WithAccentColor(AccentColor),
	}
}

type voiceSelectRowConfig struct {
	provider            string
	providerCustomID    string
	providerPlaceholder string
	speakerCustomID     string
	speakerPlaceholder  string
	voiceCustomID       string
	voicePlaceholder    string
	stylePlaceholder    string
	overflowHintCommand string
	voiceOptions        []discord.StringSelectMenuOption
	speakerOptions      []discord.StringSelectMenuOption
	totalSpeakers       int
	emojis              *appemoji.Registry
}

func appendVoiceSelectRows(items []discord.ContainerSubComponent, cfg voiceSelectRowConfig) []discord.ContainerSubComponent {
	items = append(items, discord.NewActionRow(
		discord.NewStringSelectMenu(cfg.providerCustomID, cfg.providerPlaceholder, BuildProviderSelectOptions(cfg.provider, cfg.emojis)...),
	))
	if cfg.provider == speech.ProviderVoicevox && len(cfg.speakerOptions) > 0 {
		items = append(items, discord.NewActionRow(
			discord.NewStringSelectMenu(cfg.speakerCustomID, cfg.speakerPlaceholder, cfg.speakerOptions...),
		))
	}
	if len(cfg.voiceOptions) > 0 {
		placeholder := cfg.voicePlaceholder
		if cfg.provider == speech.ProviderVoicevox {
			placeholder = cfg.stylePlaceholder
		}
		items = append(items, discord.NewActionRow(
			discord.NewStringSelectMenu(cfg.voiceCustomID, placeholder, cfg.voiceOptions...),
		))
	}
	if cfg.provider == speech.ProviderVoicevox && cfg.totalSpeakers > 25 {
		items = append(items, discord.NewTextDisplay(fmt.Sprintf("-# 26 キャラクター以上は `%s` で検索できます。", cfg.overflowHintCommand)))
	}
	return items
}
