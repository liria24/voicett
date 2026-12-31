# web/AGENTS.md

`web/`（Nuxt 5 / Nitro 3 / ViteHub / Cloudflare Workers / D1）向けの規約です。共通方針はルート [AGENTS.md](../AGENTS.md) を参照してください。

## スタイル・公開ページロードマップ

- **管理画面（`/admin/**` および管理系認証）**: 英語統一・純モノクローム基調のミニマル UI を維持します。
- **公開ページ（`/uptime` および将来のエンドユーザー向けページ）**: 管理画面のスタイル規約は適用しません。コンポーネントは `components/public/` へ分離し、`vite-hub/i18n` による多言語化（`/uptime` の Edge HTML キャッシュはロケール単位で分離）、エンドユーザー向けの独自デザイン、Playwright + `axe-core` による Light / Dark・多言語アクセシビリティ監査（`test:a11y`）を適用します。
- **日本語フォント**: 管理画面・公開ページともに日本語フォントは `Noto Sans JP`（Google Fonts 可変フォントによる unicode-range 分割配信）を優先します（公開ページは欧文・数字に `Geist Mono`、日本語に `Noto Sans JP`）。
- **検索エンジン非公開の原則**: サイト全体はデフォルトで `noindex` とし、公開意図のあるページ（`/uptime` 等）のみ本番環境で明示的にインデックスを許可します。プレビュー環境（`VOICETT_ENV=preview` / `*.workers.dev`）は全ルートで `X-Robots-Tag: noindex, nofollow, noarchive` および `Cache-Control: private, no-store` を強制します。

### Admin Console UI デザイン規約

今後の管理画面機能追加でもデザイン言語を一貫維持するため、以下を標準ルールとします。

- **サーフェスとカラー規律**: 外周キャンバス（`#F5F5F5` / `#000000`）と浮いた角丸シート（`#FFFFFF` / `#0A0A0A`）の純モノクローム構成を維持します。色付き要素は状態ドット・稼働バー（`UptimeStrip`）・アラートアイコン・高重要度バッジ・既存チャートのセマンティック系列に限定し、アラート背景やサイドバー等の UI クロームへ色味を付けません。
- **Nuxt UI 一元設定と UI SDK 併用方針**: `UButton` / `UInput` / `UTextarea` / `USelect` / `UAlert` / `UModal` / `USlideover` / `UAvatar` / `UTooltip` / `UCheckbox` / `UEmpty` の余白・サイズ・フォーカス・オーバーレイは `app/app.config.ts` を単一ソースとします。ページ側での個別 `:ui` / 背景色上書きや不要なアニメーション追加を避けてください。Nuxt UI で提供されないヘッドレスプリミティブやカスタムインタラクション（`SegmentedControl`, `AdminTabbedCard`, `AdminCommandPalette`, 折りたたみ、Infrastructure トポロジキャンバス等）は `@ui-sdk/core` / `@ui-sdk/vue` を明示サブパス import で採用します。
- **共通プリミティブの利用**: 新規セクションやワークスペースは手組みせず、以下を組み合わせて構築します。
  - `AdminPanel`: フル幅ワークスペース枠・`h-14` トップバー・更新コントロール（サイドバー展開ボタンは展開・折りたたみ合わせて画面上 1 個のみ）
  - `AdminCard`: `@container` 対応カード（通常・`flat` モードとも均一 `p-5 sm:p-6`）
  - `InlineSwitch`: カード見出し右側のテキストベース切替（ピル枠を使わず左側タイトルと厳密ベースライン整列）
  - `AdminTabbedCard`: タブ付きワークスペース（`h-14`・`12:12:12` 角対称・`@xl:flex-row` 自動折返し・キーボード操作内蔵）
  - `AdminTable`: `.voicett-admin-table` 共通テーブル（ヘッダ・数値・状態・単位は `whitespace-nowrap`、狭い幅では `@container` の `@lg:table-cell` / `@lg:hidden` で副列を折畳む）
  - `StatGrid` / `StatCard` / `AdminEmptyState`: KPI カード（均一 `p-5 sm:p-6`・統合プログレスバー対応 `#footer` スロット）および空状態（アクションは `#actions` スロットへ配置し負マージンを使わない）
- **タイポグラフィとユーティリティ（`main.css`）**:
  - `text-micro`: Geist Mono 大文字マイクロ見出し・テーブルヘッダ
  - `text-trim`: 英語・数値 UI クロームの光学トリム専用。`truncate`（`overflow: hidden`）および日本語・ユーザー投稿文には絶対に併用しない
  - `font-id`: SHA・IP・Snowflake ID・スコープ等の識別子専用（`ss02` + `slashed-zero tabular-nums`）
  - `touch-target`: 粗いポインタ環境でのタップ領域拡張、`no-scrollbar`: 横スクロールタブのバー非表示
- **角対称・情報設計・Sleep-Safe**: `h-14` ヘッダ右端コントロールは `h-8` + `pe-3`（上・右・下 `12px` 等間隔）、カード内余白は均一 `p-5 sm:p-6`、モーダル／スライドオーバーの閉じるボタンは `top-3 end-3` とします。Overview と Usage は `/admin` へ統合し（`/admin/usage` はリダイレクト）、プライバシー保護のためアクティブセッション詳細やサーバー一覧は表示せずセッション数カウント（Discord / Live TTS）のみ表示します。公開ページ群への導線はサイドバーの `Public pages` ポップオーバーへ集約します。サイドバー補助表示（Cost の日次バーンバッジ等）や `⌘K` グローバル検索（`/api/admin/search`）は D1 と既存キャッシュのみを参照し、Go / Railway Core を絶対に起床させないでください。

## ViteHub 採用方針・非採用判断

- **ViteHub 公開サブパス**: ViteHub のランタイム API は `@vite-hub/*` を直接参照せず、必ず `vite-hub/*` の公開サブパスから import してください。
- **ネイティブプリミティブの優先**:
  - D1 クエリは自前生 SQL を増やさず `useDatabase()`（Drizzle ORM + `db.batch()` + `chunkParameters()`）を使います（Better Auth 管理テーブルのみ raw D1 バインディング経由）。
  - 管理画面の横断全文検索は `vite-hub/search`（D1 FTS5 インデックス＋Sleep-Safe D1 テーブル横断）を使い、Go / Railway へプロキシしません。
  - 環境変数・シークレットは `web/server/env.ts`（`defineEnv` + `secret: true`）で一元宣言し、OAuth state 等の署名・暗号化は `vite-hub/env` の `seal()` / `unseal()` を使います（Workers 固有バインディングのみ `vite-hub/runtime` 経由）。
  - GitHub App 連携・条件付き取得は手書き JWT/DER 実装を増やさず `vite-hub/forge` を使います。
- **意図的に不採用としている機能（再導入しない）**:
  - `@vite-hub/kv` / `vite-hub/cache`: 無料枠書込上限・最小 TTL 制約のため不採用（現行の Edge Cache + D1 SWR を維持）。
  - `@vite-hub/webhooks`: Paid プラン / Queue 強制のため不採用。
  - `@vite-hub/schedule`: 毎分 Cron での D1 実行ログ負荷のため不採用（現行 Cron プラグインを維持）。
  - D1 `readReplication: true`: 日本からの利用中心のため不採用。

## SSR・フロントエンド・型チェック境界

- **SSR とクライアントの分離**:
  - チャート等の重量級・ブラウザ専用ライブラリは SSR バンドルへ混入させず、クライアント専用境界（`.client.vue` / `.client.ts` + `<ClientOnly>`）へ分離します。
  - 高速な内部データ（Go API / D1・キャッシュ済スナップショット）は SSR で返し、低速な外部 API 取得は SSR クリティカルパスから外してクライアント側で競合制御（中断可能）付きで取得します（SSR キャッシュ読込でバックグラウンド再取得を連鎖させない）。
  - テーマ（ダークモード）や描画領域は SSR 時点から安定させ、FOUC やレイアウトシフト（CLS）を起こさない設計を維持します。
- **Nuxt 5 / TypeScript の制約**:
  - Nuxt 5 の `useCookie` へオブジェクトを保存するコンポーネント（サイドバー等）はシリアライザ（`serializer: "json"` 等）を明示します。
  - 型チェックは `nuxt typecheck`（`vue-tsc`）を維持します（`vize` は不採用）。`vue-tsc` の対応が整うまで TypeScript 7 へ上げないでください。

## Cloudflare Workers・D1・認証・MCP ガードレール

- **リクエスト跨ぎ I/O Promise 共有禁止**: Cloudflare Workers では進行中の `fetch` / D1 `Promise` をモジュールスコープでリクエスト間共有（singleflight）しないでください。キャッシュには必ず解決済みのプレーン値のみを保持します。
- **Edge Cache（Cache API）の前提**:
  - 対象ゾーンのオリジン・公開キャッシュ条件（`public`）・Cookie 非混在・非ブロッキング書き込み（`waitUntil`）を前提に設計し、HTML キャッシュ時はクライアント向け `Cache-Control` を破壊しません。
  - GitHub Installation Token 等の機密 Bearer 資格情報は共有 Edge Cache へ書き込まず、isolate メモリ限定とします。
- **外部 API の `User-Agent` とサブリクエスト予算**: Workers の `fetch` は既定で `User-Agent` を付与しないため要求する外部 API（GitHub 等）へ明示付与し、外部 fetch＋Edge Cache の合算が Workers サブリクエスト上限を超えないよう予算制御します。
- **Better Auth / `mcpOAuth`**: `mcpOAuth(...)` は `defineAuth(...)` 内にインライン記述し、`session.cookieCache` を維持します（トップレベル定義やファクトリ化はバンドラ／静的スキャナと衝突します）。
- **D1 エポック単位の区別**: アプリ独自テーブルは **Unix 秒**、Better Auth / `rate_limit` テーブルは **Unix ミリ秒** です。期限計算・削除クエリで混同しないでください。
- **MCP とセキュリティ境界**: 各ツールは入力スキーマ・説明・副作用メタデータ（`readOnlyHint` / `idempotentHint` / `openWorldHint` / `destructiveHint`）を明示し、書き込み系ツールは再実行されても安全な冪等設計とします。ユーザー投稿や外部テレメトリは untrusted data として DLP / インジェクションガードを通します。

## ローカル開発・検証・Cloudflare 運用

- **現行チェック**: `web/` で `bun run format:check`, `bun run lint`, `bun run lint:tailwind`, `bun run check:doctor`, `bun run typecheck`, `bun run test`（Vitest 統一、`bun test` は不使用。Nuxt auto-import 依存テストは `tests/nuxt/` へ配置）, `bun run build`, `bun run check:wrangler`, `bun run test:worker`, `bun run test:a11y` がすべて通ることを確認してください（TypeScript の `any` は厳禁）。
- **ローカル認証バイパス方針**: ローカル開発向けバイパスは `voicett` の認証構成（Discord OAuth + Bot Owner 判定）に合わせ、`import.meta.dev`・ループバック限定・明示オプトイン（`VOICETT_DEV_LOCAL_AUTH=1`）で Better Auth 実セッションを発行する最小構成とし、本番ビルドでは常に 404 で無効化します。
- **Cloudflare 運用と Workers Previews セキュリティ境界**:
  - Cloudflare の確認・操作は `cf` CLI を優先し、`wrangler` は `cf` で代替できない操作および生成済み設定の検証に限定します。本番 D1 や本番設定への破壊的変更は明示確認なしに行わないでください。
  - **本番デプロイの CI ゲート**: `voicett-web` 本番デプロイ（本番 D1 マイグレーション + `wrangler deploy`）は Workers Builds の `main` 自動トリガーではなく、`.github/workflows/ci.yml` の `deploy-web` ジョブが全テスト合格後に検証済み `.output` を用いて実行します（PR プレビューのみ Workers Builds を維持）。
  - **PR プレビュー環境（Workers Previews）の多層防御**:
    1. **エッジ認証**: `voicett-web` のプレビュー専用 Cloudflare Access アプリ（`preview_worker` 宛先 + オーナーメール限定ポリシー + Binding Cookie / `HttpOnly`）で未認証通信を Worker 到達前に遮断します。
    2. **アプリ側 Fail-Closed 検証**: `server/middleware/00-preview-guard.ts` が `VOICETT_ENV=preview` および `*.workers.dev` で `Cf-Access-Jwt-Assertion` の RS256 署名・`iss`・`aud`・許可メールを検証し、未設定・不正時は `403` で遮断します。`/mcp`・`/invite`・`/overlay/**`・`/live/**`・`/api/live/**`・`/oauth/**` はプレビューで全面拒否します。
    3. **本番リソース完全分離**: `nuxt.config.ts` の `previews` ブロックは専用の `voicett-web-preview` D1 のみをバインドし、本番 D1・`VOICETT_OIDC`・Cron・本番シークレットを一切継承させません。プレビュー限定 `/admin` ログイン（`POST /api/preview/session`）は Access JWT 再検証のうえ分離済み D1 にのみセッションを発行します。
