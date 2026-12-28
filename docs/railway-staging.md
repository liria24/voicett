# Railway `staging` 開発・ベンチマーク運用ガイド

`voicett` のアップデート実機検証（Discord Bot / Gateway Session Handoff）と、Railway 実環境でのパフォーマンス・コスト計測を **非稼働時コンピュート `$0`** で回すための手順書です。

## 構成概要

`.railway/railway.ts` で `production` と `staging` の 2 環境を管理します。

| 環境 | サービス | Volume | 自動デプロイ | 非稼働時コスト制御 |
|---|---|---|---|---|
| `production` | `voicett` | `voicett-data` (`/data`) | `main` 連動 | 常時稼働（変更なし） |
| `staging` | `voicett`（開発 Bot） | `voicett-staging-data` (`/data`) | なし | `DEV_IDLE_SHUTDOWN=30m` / `DEV_MAX_UPTIME=2h` + `restartPolicy: NEVER` + `sleepApplication: true` + 手動停止 |
| `staging` | `voicett-bench`（ベンチ専用） | `voicett-bench-data` (`/data`) | なし | ワンショット終了 + 実行スクリプト終了/中断時 `deploymentStop` + `restartPolicy: NEVER` + `sleepApplication: true` |

- 非稼働時は両サービスとも CPU/RAM `$0`。常設コストはテスト用 Volume 2 本の実使用量のみ（月 `$0.01` 未満）。
- `scripts/railway-staging.ts` は常に `--project voicett --environment staging` を明示指定し、`production` 指定はエラーで拒否します。

---

## 初回セットアップ（1 回のみ）

### 1. 開発用 Discord Bot と検証サーバーの作成

本番と同一の `DISCORD_TOKEN` は Gateway 競合を起こすため、必ず別 Application を作成します。

1. [Discord Developer Portal](https://discord.com/developers/applications) で新規 Application（例: `voicett-dev`）を作成。
2. **Bot** タブで Bot Token を発行し、**Privileged Gateway Intents** の **Message Content Intent** を有効化（本番と同一設定）。
3. **OAuth2 → URL Generator** で `bot` / `applications.commands` スコープと必要な権限（チャンネル閲覧・メッセージ送信・接続・発言）を選び、検証用テストサーバーへ招待。

### 2. Railway `staging` 環境の作成と IaC 適用

```bash
# 1) 空の staging 環境をプロジェクト voicett に作成
railway environment new staging --project voicett

# 2) staging 用 IaC の plan 確認と適用（production には影響しません）
bun run staging:iac:plan
bun run staging:iac:apply
```

### 3. `staging/voicett` へシークレット登録（Sealed 推奨）

```bash
printf "%s" "<DEV_DISCORD_TOKEN>" | railway variable set DISCORD_TOKEN --stdin --project voicett --environment staging --service voicett --skip-deploys
railway variable set OWNER_GUILD_ID=<TEST_GUILD_ID> OWNER_USER_IDS=<YOUR_USER_ID> --project voicett --environment staging --service voicett --skip-deploys
```

- `DISCORD_TOKEN` は Railway ダッシュボード上で **Seal** しておくと安全です（IaC では `preserve()` により上書きされません）。
- `staging/voicett-bench` には **`DISCORD_TOKEN` を設定しないでください**（安全ガードにより起動拒否されます）。
- Web 管理画面（Cloudflare Workers Preview）と接続したい時だけ、一時的に `staging/voicett` の公開ドメイン・`OIDC_*` 変数を設定してください。

---

## 日常の開発・アップデート検証（`staging/voicett`）

```bash
# 現在の作業ツリー（未コミット変更含む）を開発 Bot へデプロイ
bun run staging:up

# ログ・状態確認
bun run staging:status
bun run staging:logs

# 作業終了時に即停止（$0 化）
bun run staging:stop
```

### Gateway Session Handoff の実機検証手順
1. `bun run staging:up` で開発 Bot を起動し、テストサーバーの VC で `/join` して読み上げ開始。
2. 発話中または VC 参加中に、手元の変更を反映した状態で再度 `bun run staging:up` を実行。
3. 本番と同じ `drainingSeconds=60` / `overlapSeconds=0` / `/health` / `/data` マウント条件で `SIGTERM` → 発話ドレイン → `handoff.json` 引き継ぎ → VC 退室なし復帰を確認。
4. 検証が終わったら `bun run staging:stop` で停止（止め忘れても VC 未参加・無操作 30 分または最大稼働 2 時間で handoff 状態を残さず自動終了します）。

---

## パフォーマンス・コストベンチマーク（`staging/voicett-bench`）

### 計測シナリオ（5 種類）

| シナリオ | 主な UX 指標（レイテンシ・音飛び） | 主なコスト指標（CPU・RAM・Volume） |
|---|---|---|
| `idle` | — | 0 VC・ワーカー未起動時の cgroup `anon` / `file` メモリ下限 |
| `tts` | VOICEVOX / Chibi / Open JTalk のコールド起動・TTFA・合成 p50/p99・vol75 キャッシュヒット | `vcpu_sec / audio_sec`・ピーク cgroup RAM・**終了後残存 RAM / ページキャッシュ** |
| `playback` | 実ストリーミング 20ms ペーシング時の **TTFA・アンダーラン（音飛び）回数・最大ギャップ**、多 VC 同時送出ジッタ p99 / >20ms% | 100 VC あたり vCPU / メモリ・Go GC CPU 比率 |
| `volume` | `/data/bench-tmp` 上の SQLite 設定/辞書参照・`audio_cache.db` 読み書き/Evict p50/p99 | **Volume ピーク使用量（Bytes）**・`IdleMaintenance` 後ページキャッシュ解放 |
| `mixed` | 複数エンジン混在＋キャッシュ再利用時の合成 p50/p99・エラー数 | 連続負荷時の cgroup vCPU / RAM・終了後残存 RAM・Railway 換算月額（`railway metrics --raw` 突合区間付き） |

### 実行コマンド

```bash
# 単発実行（現在の作業ツリーを実測し、.bench-results/ へ保存＆前回結果との差分を表示）
bun run bench:run

# シナリオや計測時間を絞って素早く回す
bun run bench:run -- --scenario tts,playback --duration 10s

# main と現在の作業ツリーを同一サービス・同一時間帯で直列 A/B 比較（git worktree 使用）
bun run bench:compare -- --base main --scenario all

# ローカルの保存済みレポート同士を再比較
go run ./cmd/voicett-bench compare --base .bench-results/<base>.json --head .bench-results/<head>.json

# 万一ベンチコンテナが残っていた場合の手動停止
bun run bench:stop
```

- ベンチ実行終了時および `Ctrl+C` 中断時は、スクリプトのクリーンアップハンドラが即座に `voicett-bench` デプロイを停止します。
- 出力に含まれる `run-cost:` および `compare` の **Benchmark Run Cost** 表を使って、PR 説明文・完了報告にベンチマーク自体の消費コストを記載してください。
