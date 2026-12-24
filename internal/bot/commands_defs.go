package bot

import (
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/omit"
	"github.com/liria24/voicett/internal/guildguard"
	"github.com/liria24/voicett/internal/guildprofile"
	"github.com/liria24/voicett/internal/speech"
)

const voicettProfilePrefix = "voicett"

const (
	errMsgGuildOnly         = "このコマンドはサーバー内でのみ利用できます。"
	errMsgManageRequired    = "⛔ サーバー既定設定の変更には「サーバー管理」権限が必要です。"
	errMsgDictPerm          = "⛔ 辞書の編集には「サーバー管理」権限が必要です。"
	errMsgDictRegexPerm     = "⛔ 正規表現ルールの削除には「サーバー管理」権限が必要です。"
	errMsgGenericLoad       = "❌ 設定の取得に失敗しました。時間をおいて再度お試しください。"
	errMsgGenericSave       = "❌ 設定の保存に失敗しました。時間をおいて再度お試しください。"
	errMsgGenericDelete     = "❌ 削除に失敗しました。時間をおいて再度お試しください。"
	errMsgGenericList       = "❌ 一覧の取得に失敗しました。時間をおいて再度お試しください。"
	errMsgNotConnected      = "現在ボイスチャンネルに接続していません。"
	errMsgVCControlRequired = "⛔ この操作は同じボイスチャンネルに参加しているメンバー、またはサーバー管理権限を持つメンバーのみ実行できます。"
)

func buildSlashCommands() []discord.ApplicationCommandCreate {
	minSpeed := speech.MinSpeedScale
	maxSpeed := speech.MaxSpeedScale
	minVolume := speech.MinVolumePercent
	maxVolume := speech.MaxVolumePercent

	providerChoices := []discord.ApplicationCommandOptionChoiceString{
		{Name: "VOICEVOX", Value: speech.ProviderVoicevox},
		{Name: "Open JTalk", Value: speech.ProviderOpenJTalk},
		{Name: "Chibi-TTS", Value: speech.ProviderChibi},
	}

	cmds := []discord.ApplicationCommandCreate{
		discord.SlashCommandCreate{
			Name:        "join",
			Description: "参加中のVCに接続してチャットを読み上げ",
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionChannel{
					Name:         "text_channel",
					Description:  "読み上げ対象のテキストチャンネル（省略時はコマンド実行チャンネル）",
					Required:     false,
					ChannelTypes: []discord.ChannelType{discord.ChannelTypeGuildText, discord.ChannelTypeGuildVoice},
				},
			},
		},
		discord.SlashCommandCreate{
			Name:        "leave",
			Description: "ボイスチャンネルから切断",
		},
		discord.SlashCommandCreate{
			Name:        "skip",
			Description: "読み上げをスキップ（既定: 現在の1件のみ）",
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionBool{
					Name:        "all",
					Description: "待機中の読み上げもすべて消去する（既定: オフ）",
					Required:    false,
				},
			},
		},
		discord.SlashCommandCreate{
			Name:        "voice",
			Description: "自分の声・速度を確認・変更（引数なしで設定カードを表示）",
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionString{
					Name:         "voice",
					Description:  "声・キャラクターを検索して変更（全エンジン横断検索）",
					Required:     false,
					Autocomplete: true,
				},
				discord.ApplicationCommandOptionFloat{
					Name:        "speed",
					Description: "自分の読み上げ速度（0.50〜2.00、標準: 1.00）",
					Required:    false,
					MinValue:    &minSpeed,
					MaxValue:    &maxSpeed,
				},
			},
		},
		discord.SlashCommandCreate{
			Name:        "dict",
			Description: "サーバー別の読み替え辞書を管理",
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionSubCommand{
					Name:        "list",
					Description: "このサーバーの読み替え辞書一覧を表示",
				},
				discord.ApplicationCommandOptionSubCommand{
					Name:        "add",
					Description: "単語の読み方を追加・更新",
					Options: []discord.ApplicationCommandOption{
						discord.ApplicationCommandOptionString{
							Name:        "word",
							Description: "読み替え前の単語",
							Required:    true,
						},
						discord.ApplicationCommandOptionString{
							Name:        "reading",
							Description: "読み方（ひらがな・カタカナ推奨）",
							Required:    true,
						},
					},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name:        "remove",
					Description: "登録済みの単語を辞書から削除",
					Options: []discord.ApplicationCommandOption{
						discord.ApplicationCommandOptionString{
							Name:         "word",
							Description:  "削除する単語を選択（検索可能）",
							Required:     true,
							Autocomplete: true,
						},
					},
				},
			},
		},
		discord.SlashCommandCreate{
			Name:                     "settings",
			Description:              "サーバーの既定設定を確認・変更（サーバー管理権限が必要）",
			DefaultMemberPermissions: omit.NewPtr(discord.PermissionManageGuild),
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionString{
					Name:        "provider",
					Description: "既定エンジン",
					Required:    false,
					Choices:     providerChoices,
				},
				discord.ApplicationCommandOptionString{
					Name:         "voice",
					Description:  "既定の声・スタイル",
					Required:     false,
					Autocomplete: true,
				},
				discord.ApplicationCommandOptionFloat{
					Name:        "speed",
					Description: "既定の読み上げ速度（0.50〜2.00）",
					Required:    false,
					MinValue:    &minSpeed,
					MaxValue:    &maxSpeed,
				},
				discord.ApplicationCommandOptionInt{
					Name:        "volume",
					Description: "サーバー音量（10〜200%、標準: 100%）",
					Required:    false,
					MinValue:    &minVolume,
					MaxValue:    &maxVolume,
				},
				discord.ApplicationCommandOptionBool{
					Name:        "auto_assign",
					Description: "未設定ユーザーの声を初回発話時にランダムで自動割り当てする",
					Required:    false,
				},
				discord.ApplicationCommandOptionBool{
					Name:        "auto_read_text_in_voice",
					Description: "別チャンネル指定時も VC 内チャットを併読する",
					Required:    false,
				},
				discord.ApplicationCommandOptionBool{
					Name:        "vc_members_only",
					Description: "ボイスチャンネル参加中のメンバーの発言のみ読み上げる",
					Required:    false,
				},
				discord.ApplicationCommandOptionBool{
					Name:        "allow_member_dict",
					Description: "一般メンバーにも通常単語の辞書追加・削除を許可する",
					Required:    false,
				},
			},
		},
		guildprofile.BuildCommand(),
		discord.SlashCommandCreate{
			Name:        "feedback",
			Description: "不具合報告や機能要望を運営へ送信",
		},
		discord.SlashCommandCreate{
			Name:        "help",
			Description: "使い方・コマンド一覧・ライセンス表記を表示",
		},
	}
	return guildguard.EnforceGuildOnlyCommands(cmds)
}
