package bot

import (
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/omit"
	"github.com/liria24/voicett/internal/guildguard"
	"github.com/liria24/voicett/internal/guildprofile"
	"github.com/liria24/voicett/internal/speech"
)

const voicettProfilePrefix = "voicett"

func locDesc(ja, en string) map[discord.Locale]string {
	return map[discord.Locale]string{
		discord.LocaleJapanese:  ja,
		discord.LocaleEnglishUS: en,
		discord.LocaleEnglishGB: en,
	}
}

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

	languageChoices := []discord.ApplicationCommandOptionChoiceString{
		{
			Name:              "自動（日本語優先）",
			NameLocalizations: locDesc("自動（日本語優先）", "Auto (Japanese default)"),
			Value:             "auto",
		},
		{
			Name:              "日本語",
			NameLocalizations: locDesc("日本語", "Japanese"),
			Value:             "ja",
		},
		{
			Name:              "English",
			NameLocalizations: locDesc("英語 (English)", "English"),
			Value:             "en",
		},
	}

	cmds := []discord.ApplicationCommandCreate{
		discord.SlashCommandCreate{
			Name:                     "join",
			Description:              "参加中のVCに接続してチャットを読み上げ",
			DescriptionLocalizations: locDesc("参加中のVCに接続してチャットを読み上げ", "Join your voice channel and read chat messages"),
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionChannel{
					Name:                     "text_channel",
					Description:              "読み上げ対象のテキストチャンネル（省略時はコマンド実行チャンネル）",
					DescriptionLocalizations: locDesc("読み上げ対象のテキストチャンネル（省略時はコマンド実行チャンネル）", "Text channel to read (defaults to the current channel)"),
					Required:                 false,
					ChannelTypes:             []discord.ChannelType{discord.ChannelTypeGuildText, discord.ChannelTypeGuildVoice},
				},
			},
		},
		discord.SlashCommandCreate{
			Name:                     "leave",
			Description:              "ボイスチャンネルから切断",
			DescriptionLocalizations: locDesc("ボイスチャンネルから切断", "Disconnect from the voice channel"),
		},
		discord.SlashCommandCreate{
			Name:                     "skip",
			Description:              "読み上げをスキップ（既定: 現在の1件のみ）",
			DescriptionLocalizations: locDesc("読み上げをスキップ（既定: 現在の1件のみ）", "Skip speech playback (default: current message only)"),
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionBool{
					Name:                     "all",
					Description:              "待機中の読み上げもすべて消去する（既定: オフ）",
					DescriptionLocalizations: locDesc("待機中の読み上げもすべて消去する（既定: オフ）", "Also clear all queued messages (default: off)"),
					Required:                 false,
				},
			},
		},
		discord.SlashCommandCreate{
			Name:                     "voice",
			Description:              "読み上げのボイス・速度を確認・変更（引数なしで設定カードを表示）",
			DescriptionLocalizations: locDesc("読み上げのボイス・速度を確認・変更（引数なしで設定カードを表示）", "View or change your reading voice and speed (run without options for the card)"),
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionString{
					Name:                     "voice",
					Description:              "声・キャラクターを検索して変更（全エンジン横断検索）",
					DescriptionLocalizations: locDesc("声・キャラクターを検索して変更（全エンジン横断検索）", "Search and select a voice across all engines"),
					Required:                 false,
					Autocomplete:             true,
				},
				discord.ApplicationCommandOptionFloat{
					Name:                     "speed",
					Description:              "自分の読み上げ速度（0.50〜2.00、標準: 1.00）",
					DescriptionLocalizations: locDesc("自分の読み上げ速度（0.50〜2.00、標準: 1.00）", "Your speaking speed (0.50-2.00, default: 1.00)"),
					Required:                 false,
					MinValue:                 &minSpeed,
					MaxValue:                 &maxSpeed,
				},
			},
		},
		discord.SlashCommandCreate{
			Name:                     "dict",
			Description:              "サーバー別の読み替え辞書を管理",
			DescriptionLocalizations: locDesc("サーバー別の読み替え辞書を管理", "Manage this server's pronunciation dictionary"),
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionSubCommand{
					Name:                     "list",
					Description:              "このサーバーの読み替え辞書一覧を表示",
					DescriptionLocalizations: locDesc("このサーバーの読み替え辞書一覧を表示", "Show this server's pronunciation dictionary"),
				},
				discord.ApplicationCommandOptionSubCommand{
					Name:                     "add",
					Description:              "単語の読み方を追加・更新",
					DescriptionLocalizations: locDesc("単語の読み方を追加・更新", "Add or update a word pronunciation"),
					Options: []discord.ApplicationCommandOption{
						discord.ApplicationCommandOptionString{
							Name:                     "word",
							Description:              "読み替え前の単語",
							DescriptionLocalizations: locDesc("読み替え前の単語", "Word to replace"),
							Required:                 true,
						},
						discord.ApplicationCommandOptionString{
							Name:                     "reading",
							Description:              "読み方（ひらがな・カタカナ推奨）",
							DescriptionLocalizations: locDesc("読み方（ひらがな・カタカナ推奨）", "Pronunciation reading (kana recommended)"),
							Required:                 true,
						},
					},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name:                     "remove",
					Description:              "登録済みの単語を辞書から削除",
					DescriptionLocalizations: locDesc("登録済みの単語を辞書から削除", "Remove a registered word from the dictionary"),
					Options: []discord.ApplicationCommandOption{
						discord.ApplicationCommandOptionString{
							Name:                     "word",
							Description:              "削除する単語を選択（検索可能）",
							DescriptionLocalizations: locDesc("削除する単語を選択（検索可能）", "Select the word or ID to remove"),
							Required:                 true,
							Autocomplete:             true,
						},
					},
				},
			},
		},
		discord.SlashCommandCreate{
			Name:                     "settings",
			Description:              "サーバーの既定設定を確認・変更（サーバー管理権限が必要）",
			DescriptionLocalizations: locDesc("サーバーの既定設定を確認・変更（サーバー管理権限が必要）", "View or update server defaults (Manage Server required)"),
			DefaultMemberPermissions: omit.NewPtr(discord.PermissionManageGuild),
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionString{
					Name:                     "provider",
					Description:              "既定エンジン",
					DescriptionLocalizations: locDesc("既定エンジン", "Default speech engine"),
					Required:                 false,
					Choices:                  providerChoices,
				},
				discord.ApplicationCommandOptionString{
					Name:                     "voice",
					Description:              "既定の声・スタイル",
					DescriptionLocalizations: locDesc("既定の声・スタイル", "Default voice or style"),
					Required:                 false,
					Autocomplete:             true,
				},
				discord.ApplicationCommandOptionFloat{
					Name:                     "speed",
					Description:              "既定の読み上げ速度（0.50〜2.00）",
					DescriptionLocalizations: locDesc("既定の読み上げ速度（0.50〜2.00）", "Default speaking speed (0.50-2.00)"),
					Required:                 false,
					MinValue:                 &minSpeed,
					MaxValue:                 &maxSpeed,
				},
				discord.ApplicationCommandOptionInt{
					Name:                     "volume",
					Description:              "サーバー音量（10〜200%、標準: 100%）",
					DescriptionLocalizations: locDesc("サーバー音量（10〜200%、標準: 100%）", "Server volume (10-200%, default: 100%)"),
					Required:                 false,
					MinValue:                 &minVolume,
					MaxValue:                 &maxVolume,
				},
				discord.ApplicationCommandOptionBool{
					Name:                     "auto_assign",
					Description:              "未設定ユーザーの声を初回発話時にランダムで自動割り当てする",
					DescriptionLocalizations: locDesc("未設定ユーザーの声を初回発話時にランダムで自動割り当てする", "Auto-assign random voices to new speakers on first message"),
					Required:                 false,
				},
				discord.ApplicationCommandOptionBool{
					Name:                     "auto_read_text_in_voice",
					Description:              "別チャンネル指定時も VC 内チャットを併読する",
					DescriptionLocalizations: locDesc("別チャンネル指定時も VC 内チャットを併読する", "Also read text-in-voice chat alongside another text channel"),
					Required:                 false,
				},
				discord.ApplicationCommandOptionBool{
					Name:                     "vc_members_only",
					Description:              "ボイスチャンネル参加中のメンバーの発言のみ読み上げる",
					DescriptionLocalizations: locDesc("ボイスチャンネル参加中のメンバーの発言のみ読み上げる", "Only read messages from members inside the voice channel"),
					Required:                 false,
				},
				discord.ApplicationCommandOptionBool{
					Name:                     "allow_member_dict",
					Description:              "一般メンバーにも通常単語の辞書追加・削除を許可する",
					DescriptionLocalizations: locDesc("一般メンバーにも通常単語の辞書追加・削除を許可する", "Allow regular members to add and remove plain dictionary words"),
					Required:                 false,
				},
				discord.ApplicationCommandOptionString{
					Name:                     "language",
					Description:              "共有パネルの表示言語（既定: 自動・日本語優先）",
					DescriptionLocalizations: locDesc("共有パネルの表示言語（既定: 自動・日本語優先）", "Shared panel display language (default: Auto, Japanese first)"),
					Required:                 false,
					Choices:                  languageChoices,
				},
			},
		},
		guildprofile.BuildCommand(),
		discord.SlashCommandCreate{
			Name:                     "feedback",
			Description:              "不具合報告や機能要望を運営へ送信",
			DescriptionLocalizations: locDesc("不具合報告や機能要望を運営へ送信", "Send bug reports or feature requests to the team"),
		},
		discord.SlashCommandCreate{
			Name:                     "help",
			Description:              "使い方・コマンド一覧・ライセンス表記を表示",
			DescriptionLocalizations: locDesc("使い方・コマンド一覧・ライセンス表記を表示", "Show usage guide, commands, and license credits"),
		},
	}
	return guildguard.EnforceGuildOnlyCommands(cmds)
}
