# AGENTS.md

このリポジトリ（`github.com/liria24/voicett`）で開発・修正を行う全エージェント・開発者向けの規約です。
`web/` 配下を変更する場合は、あわせて [web/AGENTS.md](./web/AGENTS.md) を参照してください。

## プロダクト境界・表現方針

- **対象ユーザー別の表現分離**
  - **Discord Bot（エンドユーザー向け）**: 日本語をメイン（既定・フォールバック）としつつ、英語 UI ユーザー・英語設定サーバーには自然な英語で記述し、いずれの言語でも内部実装や技術用語を露出しません。
  - **Web 管理画面（運営者向け）**: 英語統一・モノクローム基調のミニマルな UI を維持します。
  - **Web 公開ページ（`/uptime`・`/changelog` や将来のエンドユーザー向けページ）**: 管理画面の英語・モノクロ規約は適用せず、日本語優先（`ja` 既定）の i18n 対応やエンドユーザー向けの別スタイルを採用していく方針とします。
- **運営機能とエンドユーザー機能の分離**
  - 運営・診断・テレメトリ・セキュリティトリアージ系の機能は Discord スラッシュコマンドへ配置せず、Web 管理画面・管理 API・MCP へ集約します。
  - 例外として、公式サポートサーバーに登録された運営レビュー専用チャンネルに投稿される変更履歴ドラフトカードのみ、オーナー限定の 2 段階確認付き「公開」ボタン（`guildguard.RequireGuild` + 登録済み公式サーバー ID + 登録済みレビューチャンネル ID + `OWNER_USER_IDS` の 4 層検証）を許容します（新規スラッシュコマンドは追加しません）。
- **プライバシー・信頼境界**
  - ユーザーの発話本文はログ・テレメトリ・集計データのいずれにも保持・出力しません。公開向けエンドポイントにも内部識別子や障害の詳細を含めません。
  - ユーザー投稿（`/feedback` 等）や外部由来のテレメトリ文字列は信頼できないデータ（untrusted data）として扱い、管理画面・MCP の双方で間接プロンプトインジェクション検知・DLP ガードを通します。プロンプトインジェクション検知済みの投稿は AI / MCP ツールで自動 Issue 化せず、`/admin/feedback` で人手が直接目視確認します。

## 認証・認可・セキュリティ運用方針

- **セキュアな認証・認可の優先**
  - 静的な Bearer トークン等の長命シークレットよりも、OIDC や OAuth のような短命かつ暗号学的に検証可能な認証・認可基盤を優先して採用します。静的トークンは開発・テストや限定的なフォールバックに留め、本番の管理系経路では採用しません。
- **侵害時の緊急失効手順**
  - **アカウント・セッション侵害疑い**: Discord のパスワード変更・MFA 確認に加え、D1 の `session` / `oauth_access_token` / `oauth_refresh_token` を全削除し、`BETTER_AUTH_SECRET` をローテーションします（署名済み `cookieCache` を含めて即時失効させるため）。
  - **不正な MCP OAuth クライアント悪用疑い**: D1 の `oauth_client` を `disabled = 1`（または削除）にして関連トークンを失効させ、MCP の書き込み先（GitHub Issue・フィードバック等）に不正変更がないか確認します。

## スラッシュコマンド設計規約（厳守）

- **Bot 名プレフィックスのトップレベルコマンド禁止**
  - `/voicett <cmd>`・`/tts <cmd>` のように、Bot 名をトップレベルコマンドにして機能をぶら下げる形式を禁止します。
  - 各機能は必ずトップレベル `/<command>` として定義してください（例: `/join`, `/leave`, `/skip`, `/voice`, `/dict`, `/settings`, `/profile`, `/feedback`, `/help`）。
  - サブコマンドは機能内の CRUD・操作グループ（例: `/dict add|remove|list`）に限定します。
- **`/help` の単一化**
  - `/help` は常にトップレベルの単一コマンドとして提供し、サブコマンド等に重複配置しません。
- **変更時の同期更新**
  - コマンド名・階層・オプション名を変更した場合は、必ず以下を同時に更新してください。
    1. `onAutocomplete` のコマンド名判定・プロバイダ解決
    2. `/help` 表示テキスト・コマンド説明文・応答メッセージ内のコマンド参照（例: `/dict list`）
    3. ユニットテスト（`/voicett`・`/tts` トップレベルコマンドが存在しないことの検証を含む）

## サーバー専用コマンド規約

- スラッシュコマンド定義は必ず `guildguard.EnforceGuildOnlyCommands(cmds)` でラップしてください。
- 全インタラクションハンドラ（Slash Command / Autocomplete / Component / Modal Submit）の先頭で必ず `guildguard.RequireGuild(e.GuildID())` を検証してください（DM / グループ DM での実行拒否のみを行い、サーバー ID の許可リストや自動退出ガードは設けません）。

## Discord UX・文言・Components V2 規約

- **可視性基準**
  - チャンネル全体へ表示する Public 応答は読み上げ開始パネルなど共有が必須な場面に限定し、設定・確認・エラー等の応答はすべて操作者限定の Ephemeral としてください。
- **ユーザー向け文言**
  - エンドユーザー視点の自然な文言（日本語メイン、英語クライアント・英語設定サーバー向けは自然な英語）で記述してください。
  - 内部実装名・運用コスト・権限識別子・生のエラー文字列をそのまま露出させないでください（例: `$0`, `voicevox-go`, `RE2`, `ManageGuild`, `dict: ...`, Go の `error` の `%v`, `true`/`false` など）。
  - 内部エラーの詳細は `slog` へ出力し、ユーザーへは落ち着いた案内（再試行等）を返してください。
- **Components V2（`IS_COMPONENTS_V2`）の制約**
  - `MessageFlagIsComponentsV2` を設定したメッセージでは `Content` および `Embeds` を併用できません（テキストは必ず `TextDisplayComponent` に入れてください）。
  - 1 メッセージあたりのコンポーネント総数は **最大 40** です（`CollapsibleItem` 自体はカウントされませんが、その子コンポーネントと `OverflowMenu` 配下の `MenuActionItem` はカウントされます）。
  - `CollapsibleItem` の `label` および `description` はプレーンテキスト（Markdown 非対応、各最大 100 文字）です。
  - `OverflowMenu` は全グループ合計で **最大 8 個** の `MenuActionItem` に収めてください。
  - `Section` は必ず `Accessory` を持つ必要があります。アバター URL が空の場合は `Section` ではなく `TextDisplay` を直接配置してください。
- **Modal（V2）の制約**
  - 1 モーダルあたりのトップレベル `Label` は **最大 5 個** です。
  - `ModalCreate.Title` および `LabelComponent.Label` は **最大 45 文字**（補足や範囲説明は `LabelComponent.WithDescription(...)` 最大 100 文字へ配置）です。
  - ボタンや `OverflowMenu` から `e.Modal(...)` を開くハンドラでは、`DeferUpdateMessage` / `DeferCreateMessage` を先に呼ばないでください（モーダルが開かなくなります）。

## 省リソース・Sleep-Safe・音声基盤方針

- **Sleep-Safe（アイドル時ゼロ起床）原則**
  - ヘルスチェック・稼働監視・テレメトリ収集・セキュリティ集計・管理画面閲覧・起動時初期化などの処理が、休止中の TTS エンジンや従量課金リソースを起こさない設計を貫いてください。
  - 活動がない時間帯は CPU・メモリ・ページキャッシュ・ディスク I/O・外部通信が実質ゼロに収束するようにします（無条件の定期ポーリングや不要な定期書き出しを増やさない）。
- **全 TTS エンジンの子プロセス隔離と動的リソース制御**
  - 重い TTS エンジン（VOICEVOX / Chibi-TTS / Open JTalk）はいずれも親プロセスへ直接リンクせず、オンデマンド起動・アイドル時完全解放する子プロセスとして隔離します。
  - Railway の cgroup メモリ課金（匿名メモリ＋ファイルページキャッシュ）を意識し、ワーカー停止・DB チェックポイント後のページキャッシュ解放および同時利用数に応じた動的リソース調整を維持します。
- **後方互換を保つ既定値設計**
  - 新規サーバーの既定エンジン・話者は品質と商用利用条件を満たす標準構成を選びますが、既存サーバーの設定は破壊せず維持します。
- **ネイティブ依存の隔離**
  - CGO・Rust FFI・OS 固有機能は抽象境界とビルド条件（`-tags nochibi` 等を含む）で分離し、ネイティブ環境がない開発マシン（Windows 等）でも基本テストが通る状態を維持します。

## インフラ・プラットフォーム固有ガードレール

- **単一コンテナ前提のシームレスデプロイ（Gateway Session Handoff）**
  - 追加インフラコストを増やさず単一コンテナ（オーバーラップなし）を維持しつつ、デプロイ時に VC 退室・発話途中切断・読み飛ばしを起こさない Gateway Session Handoff を前提とします。
  - シャットダウン順序・`/health` のドレイン応答・イベントディスパッチ・Voice 再接続・Uptime 監視を変更する際は、このハンドオフ不変条件を壊さないようにします。
- **変更境界と権利表記の同期**
  - バックエンド・Railway IaC・Web の CI/デプロイ境界を保ちます（`web/` の変更で Railway 再ビルドを起こさない）。本番デプロイは常にテスト合格後にのみ実行します（Railway 本番は `checkSuites: true` で Wait for CI を有効化、Cloudflare Workers 本番は `.github/workflows/ci.yml` の `deploy-web` が全チェック通過後に検証済み `.output` をデプロイ）。
  - 同梱モデルやサードパーティ依存を追加・更新した場合は、コンテナ内ライセンス・`THIRD_PARTY_NOTICES.md`・`/help` クレジット表記・CI 検証を必ず同期更新します。
- **Railway / Docker の制約**
  - Railway V3 ビルダーと非互換な Dockerfile 構文（BuildKit cache mount 等）を使わないでください。
  - Railway IaC では管理外シークレットや既存リソース設定を上書き破壊しないでください（`preserve()` 等で保全する）。
- **Discord Voice / サブプロセスの制約**
  - Voice 接続の切断・再接続・リカバリはライブラリ任せにせず、切断完了の確認・セッション再構築・一貫したロック順序を厳守します。
  - 子プロセスの死活監視は OS スレッド移動や権限降格の影響を受けやすい機構に頼らず、確実なライフサイクル通知手段（標準入力パイプ等）を使います。

## 検証環境・パフォーマンス実測規約

- **常設 `staging` 環境と本番隔離（オンデマンド・非稼働時 `$0`）**
  - パフォーマンス計測やアップデート実機検証のたびに一時環境を作り直さず、同一 Railway プロジェクト内に常設 **`staging`** 環境（[`.railway/railway.ts`](./.railway/railway.ts) で `production` と環境分岐管理、GitHub 自動デプロイ無効）を使用します。本番コンテナ（`production`）へ負荷試験や手動デプロイを行ってはいけません。
  - `staging` 環境は **`voicett`**（開発用 Bot、`voicett-staging-data` Volume、`DEV_IDLE_SHUTDOWN=30m` / `DEV_MAX_UPTIME=2h`、`restartPolicy: NEVER`、`sleepApplication: true`）と **`voicett-bench`**（ベンチ専用、`voicett-bench-data` Volume、`DISCORD_TOKEN` 未設定、ワンショット終了＋`restartPolicy: NEVER`＋`sleepApplication: true`）の 2 サービスで構成し、非稼働時のコンピュート課金を `$0` に保ちます。
  - ローカルからの起動・停止・ベンチマーク・`staging` IaC 適用は常に [`scripts/railway-staging.ts`](./scripts/railway-staging.ts)（`bun run staging:*` / `bun run bench:*`、内部で `--environment staging` を強制）経由で実行します。初回セットアップ（開発用 Discord Bot 準備を含む）と詳細手順は [docs/railway-staging.md](./docs/railway-staging.md) を参照してください。
- **計測バイナリと採取指標**
  - 通常バイナリ（`/usr/local/bin/voicett`）のサイズ・ページキャッシュに影響を与えないよう、計測ハーネスは別バイナリ **`/usr/local/bin/voicett-bench`** として分離します（`DISCORD_TOKEN` 設定環境や `/data` 直下指定では安全ガードにより実行を拒否します）。
  - ユーザー体験に直結する **レイテンシ（TTFA・合成 p50/p99）と音飛び指標（20ms ペーシング下のアンダーラン回数・ジッタ p99 / >20ms%）**、およびコストに直結する **Linux cgroup v2（`cpu.stat` / `memory.current` / `memory.stat` の匿名メモリ＋ファイルページキャッシュ）、プロセス別 `/proc/<pid>/smaps_rollup`、Go `runtime/metrics`、`/data/bench-tmp` Volume 使用量と終了後残存メモリ** を 5 シナリオ（`idle` / `tts` / `playback` / `volume` / `mixed`）で採取します。
- **実測・A/B 比較・実機検証の標準手順**
  - パフォーマンス改善の効果検証・退行チェックは `bun run bench:run`（単発・前回ローカル結果との自動差分）または `bun run bench:compare -- --base main`（同一 `staging/voicett-bench` 上での `main` → 作業ツリー直列 A/B 比較）を実行します。完了・中断時はスクリプトが自動でコンテナを停止します。
  - アップデート実機検証（スラッシュコマンド・実 VC 読み上げ・デプロイ時の Gateway Session Handoff）は `bun run staging:up` で開発用 Bot を起動し、VC 参加中に再度 `bun run staging:up` を実行してハンドオフを確認後、`bun run staging:stop` で即停止します。
- **ベンチマーク消費コストの報告（必須）**
  - Railway 上でベンチマークを実行した際は、パフォーマンス比較結果とあわせて **そのベンチマーク実行自体で消費した Railway 上のコスト** を必ず報告してください（PR 説明文およびユーザーへの完了報告の双方に記載）。
  - `voicett-bench` が自動出力する `run_cost`（開始〜終了 UTC・稼働時間・vCPU 秒・メモリ GB 秒・Volume スクラッチ前後バイト・推計消費額 USD）をベースに、必要に応じて `railway metrics --raw` / `usage` 差分とあわせて明記してください。

## 言語・テスト規約

- TypeScript（`.railway/railway.ts`, `web/` 等）では `any` を絶対に使用しないでください。
- テストは `voicett` 固有のロジックと配線に集中し、依存ライブラリ側が既に保証している挙動を重複テストしないでください。
