# voicett Security Monitoring & Operations Guide

このドキュメントは、voicett に組み込まれたアプリ内インシデント検知（Cloudflare Workers + D1 + Railway Go Runtime）と併用する、Cloudflare / Railway 側の推奨設定およびインシデント一次対応手順をまとめた運用ガイドです。

---

## 1. 環境変数（Cloudflare Workers Secrets / Vars）

`voicett-web`（Cloudflare Workers）に以下を設定します。すべて任意ですが、`SECURITY_WEBHOOK_URL` の設定を強く推奨します。

| 変数名 | 種別 | 既定値 | 用途 |
| --- | --- | --- | --- |
| `SECURITY_WEBHOOK_URL` | Secret | 未設定 | 管理者用プライベート Discord チャンネルの Webhook URL（`https://discord.com/api/webhooks/...` のみ受理）。未設定でも D1 記録・管理画面・MCP はすべて動作します。 |
| `SECURITY_ALERT_MIN_SEVERITY` | Var | `medium` | Discord 通知を送る最小重要度（`low` / `medium` / `high` / `critical`）。 |
| `SECURITY_RAILWAY_MONTHLY_USD_THRESHOLD` | Var | `15` | Railway 推計月額コストがこの閾値（USD）またはプラン付属クレジットの 90% を超えた際に `infra_anomaly` インシデントを起票します。 |
| `SECURITY_RAILWAY_MEMORY_PRESSURE_MIB` | Var | `768` | Railway コンテナ全体の cgroup メモリ使用量（親 Go プロセス + 稼働中 TTS ワーカー + ページキャッシュ）が 2 バケット連続でこの閾値（MiB）を超過した際に `infra_anomaly` インシデントを起票します。 |
| `SECURITY_ALLOWED_COUNTRIES` | Var | 未設定 | 管理者ログインを許可する ISO 3166-1 alpha-2 国コードのカンマ区切り（例: `JP`）。設定時、それ以外の国からのログインを即 `high` インシデント化します。 |

設定後は管理画面 `/admin/security` 右上の **Test alert** ボタンで Webhook 疎通を確認できます。

---

## 2. Cloudflare Edge 推奨設定（予防・コスト保護）

AI ベースの自律型スキャナや総当たり攻撃は、Workers や D1 に到達させる前に Cloudflare エッジで落とすのが最も低コストかつ確実です。

### 2-1. WAF Custom Rules（高危険探索パスの即時ブロック）

Cloudflare Dashboard → **Security → WAF → Custom rules** に以下を追加してください。

- **Rule name**: `Block sensitive dotfiles and exploit probes`
- **Expression**:
  ```text
  (http.request.uri.path matches "(?i)^/(\\.(env|git|aws|ssh)|wp-(admin|login|content|includes)|xmlrpc\\.php|phpmyadmin|actuator|vendor/phpunit)")
  or (http.request.uri.path matches "(?i)\\.(php|bak|sql)$")
  ```
- **Action**: `Block`

> アプリ側の `security-monitor.ts` でも同等の検知・404 応答を行いますが、Cloudflare WAF で先に遮断することで Workers 実行数・D1 負荷をゼロにできます。

### 2-2. Rate Limiting Rules（認証・MCP・招待エンドポイント保護）

Cloudflare Dashboard → **Security → WAF → Rate limiting rules** に追加します（Free プランでも 1 ルール作成可能）。

- **Rule name**: `Limit auth, MCP, and invite endpoints`
- **Expression**:
  ```text
  starts_with(http.request.uri.path, "/api/auth/")
  or starts_with(http.request.uri.path, "/mcp")
  or starts_with(http.request.uri.path, "/api/invite/")
  or starts_with(http.request.uri.path, "/api/admin/")
  ```
- **Threshold**: 同一 IP から 10 秒間に 25 リクエスト超
- **Action**: `Managed Challenge`（または `Block` 10 秒）

### 2-3. Bot / AI クローラ対策

- **Security → Bots**: **Bot Fight Mode** を有効化（管理画面・認証エンドポイントへの自動化されたヘッドレスアクセスを抑制）。
- **AI Crawl Control**: 不要な AI スクレイパーをブロック。
- **任意（最強の二重防御）**: `/admin` と `/api/admin/*` の前段に **Cloudflare Access（Zero Trust）** を配置すると、Better Auth に到達する前にエッジで身元検証を強制できます（`/mcp` と `/uptime` と `/invite` は除外してください）。

---

## 3. Railway（Go バックエンド）推奨ハードニング

1. **完全 OIDC 化の徹底**
   - Railway Variables で `OIDC_ALLOW_STATIC_BEARER` を未設定または `false` に保ってください。
   - 外部の静的監視ツールが不要であれば `TELEMETRY_BEARER_TOKEN` 自体を削除してください。静的トークンが使われた場合、voicett は `go:static_bearer_used`（`high`）インシデントを起票します。
2. **公開ドメイン露出の最小化**
   - Railway サービスの Public Domain を Cloudflare Proxied CNAME 経由にするか、推測しにくいドメイン構成にして直接スキャンを抑止してください。
   - `/v1/admin/*` はすべて Cloudflare Workers OIDC JWT（`OIDC_ISSUER` / `OIDC_AUDIENCE` / `OIDC_ALLOWED_SUBJECTS`）で厳格に保護されています。

---

## 4. インシデント種別ごとの一次対応プレイブック

| カテゴリ / シグナル | 想定される事象 | 一次対応手順 |
| --- | --- | --- |
| `account_takeover`（未知 IP / 国 / ASN からのログイン） | オーナー Discord アカウントまたはセッション Cookie 侵害 | 1. 自分の外出先・VPN・モバイル回線か確認。心当たりがあれば `/admin/security` の **Origins** タブで `Trust` にし、インシデントを `False positive` にする。<br>2. 心当たりがなければ Discord のパスワード変更・MFA 確認後、D1 の `session` / `oauth_access_token` / `oauth_refresh_token` を全削除し `BETTER_AUTH_SECRET` をローテーションする。 |
| `mcp_abuse`（新規 OAuth DCR 登録・書き込み連打） | 悪意ある MCP クライアント登録や認可トークン悪用 | 1. `/admin/security` の証跡から `client_id` と `redirect_uris` を確認。<br>2. 心当たりがないクライアントは D1 の `oauth_client` で `disabled = 1`（または削除）し、関連トークンを失効させる。<br>3. GitHub Issue・フィードバック状態に不正な変更がないか確認する。 |
| `prompt_injection`（`/feedback` リスク検知・DLP ブロック） | ユーザー投稿を介した MCP / AI エージェント誘導試行 | 1. `/admin/feedback` で該当 ID を直接目視確認し、AI ツールでの自動 Issue 化は行わない。<br>2. スパム・悪意ある投稿であればフィードバックを `resolved` に閉じ、インシデントを `resolved` 化する。 |
| `supply_chain`（Secret Scanning / Critical CVE） | 秘密鍵・トークン漏洩または重大脆弱性 | 1. **Secret Scanning** は最優先で該当シークレットを即ローテーション（Discord Token / GitHub App Private Key / Railway Token 等）。<br>2. CVE は `/admin/source-control` で修正バージョンを確認し依存更新 PR をマージする（解消後 Cron が自動クローズします）。 |
| `infra_anomaly`（連続ダウン・再起動ループ・コスト急増） | OOM / DoS / 障害 / デプロイ失敗 | 1. Railway ログと `/admin/cost` の CPU / Memory / Egress を確認。<br>2. 攻撃起因の負荷であれば Cloudflare Under Attack Mode または Rate Limit を一時強化する。 |
| `bot_abuse`（DM 拒否・権限拒否・大量 Guild 参加・TTS エラー急増） | Discord Bot 悪用・荒らし | 1. `/admin/security` の **Bot Signals** タブで対象 `guild_id` やイベント種別を確認。<br>2. `/admin/usage` で異常リクエストを出しているギルドを特定する。 |

---

## 5. インシデント抑止・通知ポリシー・検知閾値

アラート疲れと誤検知のフラッピングを防ぐため、以下のルールでライフサイクルと通知を制御します。

- **`false_positive` による再検知抑止**
  - **エンティティ固有インシデント**（`cve:*`, `secret:*`, `feedback:prompt_injection:*`, `railway:deploy:*`, `oauth:new_client:*`）: `false_positive` に設定すると、手動で `Reopen` するまで同一 fingerprint（CVE は `GHSA-` / `CVE-` / `GO-` / `RUSTSEC-` エイリアス横断）の再起票・通知・監査イベント連打および 180 日自動削除を永続抑止します。
  - **動的・バースト系インシデント**（`admin_api:*`, `mcp:*`, `edge:probe:*`, `auth:*`, `dlp:*`, `uptime:*`, `railway:cost_threshold`, `railway:memory_pressure`, `go:*`, `bot:*`, `invite:*`）: `false_positive` から 24 時間は同一以下の重要度を抑止します。重要度が上がった場合または 24 時間経過後は再検知します（なお `dlp:*` は抑止中であっても監査イベント `security_events` への記録を継続します）。
- **Discord Webhook 再通知（クールダウン）**
  - `acknowledged` にすると、重要度がさらに上昇しない限り定期リマインド通知を停止します（重要度上昇時は `open` に戻し再通知します）。
  - `supply_chain` の CVE（`cve:*`）は初回検知時と重要度上昇時のみ通知します（`secret:*` のみ未対応 `open` の間 6 時間間隔でリマインド）。
  - その他の `open` インシデントの再通知間隔は `critical: 1h` / `high: 6h` / `medium: 24h` / `low: 初回のみ` です。
  - `supply_chain` Cron は同ティックでウォームアップ済みのスナップショット、または PoP ローカルの Edge Cache を経由しないグローバル D1 を直接参照し、OSV 詳細取得が上限到達・失敗した不完全スナップショットでは自動クローズ（`[RESOLVED]` 通知）を実行しません。
- **アクセス制御・探索系の適正化閾値**
  - `/api/admin/*`・`/mcp` の未認証 `401` バースト: 5 分間に `10〜24` 件で `low`、`25〜99` 件で `medium`、`100` 件以上で `high`（認証済み非オーナー `403` は 1 件から `high`）。
  - エッジ `404` 探索（`/.env`, `/wp-login.php` 等）: 5 分間に `1〜9` 件（一般探索は `5〜9` 件）で `low`、`10〜49` 件で `medium`、`50` 件以上で `high`。
  - Better Auth `rate_limit`: 信頼済み `owner_ip` の `/get-session` は 100 件未満を除外（`100→medium`, `300→high`）。未信頼 IP の `/get-session` は `40→medium`, `100→high`、その他認証パスは `20→medium`, `50→high`。
  - MCP OAuth DCR（`oauth:new_client:*`）: 外部リダイレクト URI を含む場合は `high`、ループバック専用（`localhost` / `127.0.0.1` / `::1`）は `low`。
