# VoiceTT (`liria24/voicett`)

VOICEVOX・Chibi-TTS・Open JTalk の 3 つの読み上げエンジンに対応した、低メモリ・高効率な Discord ボイスチャンネル読み上げ Bot（Go + DAVE E2EE + SQLite）です。

## 主な特徴

- **3 エンジン内蔵 & オンデマンド常駐制御**:
  - **VOICEVOX（既定）**: 埋め込み `voicevox-go`（UDS 子プロセス）をオンデマンド起動・動的スロット/TTL 制御・アイドル時自動停止（待機時 0 MB）
  - **Chibi-TTS**: 量子化 int8 GGUF モデルを遅延 mmap ロード・アイドル時アンマップ
  - **Open JTalk**: 常駐 UDS ワーカー（`ojt-worker`）＋ Opus 24kbps VOIP 直接エンコード
- **低コスト・多数 VC 同時運用向け最適化**:
  - 無音時 0 Hz / 0 CGO パークの `AudioSender`
  - サーバー横断の `vol100` VOICEVOX 音声キャッシュ共有＋インプロセス `libopus` 音量再スケール
  - 同時リクエスト統合（参照カウント付き `singleflight`）および Window-LRU + 時間減衰 LFU 音声キャッシュ（`audio_cache.db`）
  - Discord DAVE（E2EE）対応（`libdave`）
- **Discord Components V2 UI**:
  - `/join`・`/leave`・`/skip`・`/voice`・`/dict`・`/settings`・`/profile`・`/help`（すべてサーバー専用）
  - オーナーサーバー限定 `/telemetry` によるスリープ安全な稼働メトリクス表示

設計規約は [AGENTS.md](./AGENTS.md) を参照してください。

## HTTP エンドポイント

| メソッド / パス | 用途 |
| --- | --- |
| `GET /health` | 死活監視（`voicevox-go` を起床させないスリープ安全設計） |
| `GET /v1/telemetry` | テレメトリ取得（`TELEMETRY_BEARER_TOKEN` 設定時のみ Bearer 認証で有効） |

## ディレクトリ構成

```text
cmd/
  voicett/      # 本体バイナリ (`voicett` / `voicett smoke`)
  ojt-worker/   # Open JTalk 常駐 UDS Opus ワーカー
csrc/
  chibi-capi/   # Chibi-TTS / Chibi-Yomi Rust C ABI ブリッジ
internal/
  bot/          # Discord Bot コア・インタラクションハンドラ
  ui/           # Components V2 カード・モーダル生成
  speech/       # 音声合成・配信パイプライン・常駐ポリシー・テレメトリ
  store/        # SQLite 永続化 (voicett.db + audio_cache.db)
  server/       # 軽量 HTTP サーバー (/health, /v1/telemetry)
  supervisor/   # モジュール監視・フェーズ別グレースフル停止
  appemoji/     # アプリケーション絵文字同期
  authz/        # Discord アプリケーションオーナー判定
  discordx/     # コンポーネントルーター・返信ヘルパー
  guildguard/   # サーバー専用コマンドガード
  guildprofile/ # サーバー別 /profile 管理
  textutil/     # テキスト整形ヘルパー
```

## ローカル開発・テスト

Go 1.27.5 以上が必要です（CGO 無効環境でも単体テスト・ビルドが可能。`libdave` / `libopus` / `ojt-worker` / `voicevox-go` を含む CGO ビルドは `Dockerfile` および CI で検証します）。

```bash
gofmt -l .
go vet ./...
go test -count=1 ./...
go build ./cmd/voicett
```

## 主な環境変数

- 基本: `DISCORD_TOKEN`, `PORT`（既定 `8080`）, `DATA_DIR`（既定 `./data`）, `LOG_LEVEL`
- オーナー・テレメトリ: `OWNER_GUILD_ID`, `OWNER_USER_IDS`, `TELEMETRY_BEARER_TOKEN`
- VOICEVOX: `VOICEVOX_MODE`（`embedded` / `remote`）, `VOICEVOX_VVM_TIER`（`commercial` / `full`）, `VOICEVOX_THREADS`（既定 `1`）, `VOICEVOX_MAX_CONCURRENCY`（既定 `2`）, `VOICEVOX_MAX_RSS_MB`（既定 `340`）, `VOICEVOX_IDLE_TTL`, `VOICEVOX_STOP_GRACE`
- Open JTalk / Chibi-TTS / 常駐: `OPEN_JTALK_MAX_CONCURRENCY`, `OPEN_JTALK_IDLE_TTL`, `CHIBI_IDLE_TTL`, `SINGLE_ENGINE_MODE`（既定 `true`）

## デプロイ構成

- コンテナビルド: [Dockerfile](./Dockerfile)
- Railway IaC: [.railway/railway.ts](./.railway/railway.ts)（単一サービス `voicett` + 永続ボリューム `voicett-data`、公開ドメインなし）
- CI: [.github/workflows/ci.yml](./.github/workflows/ci.yml)（`go-test` / `docker-cgo` / `railway-iac`）

## ライセンス・クレジット

サードパーティ製ライブラリ・音声モデル・辞書のライセンス表記は [THIRD_PARTY_NOTICES.md](./THIRD_PARTY_NOTICES.md) を参照してください。
