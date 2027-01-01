import { readFile } from "node:fs/promises";
import { resolve } from "node:path";

import { afterAll, beforeAll, describe, expect, test } from "vitest";

import { signBetterAuthCookieValue } from "../../server/utils/dev-local-auth";
import { builtWorker } from "../helpers/built-worker";

type Worker = Awaited<ReturnType<typeof builtWorker>>;

describe.runIf(process.env.VOICETT_TEST_BUILT_WORKER === "true")("built Worker", () => {
    let app: Worker;

    beforeAll(async () => {
        app = await builtWorker();
        const nowSec = Math.floor(Date.now() / 1000);
        const minuteUnix = Math.floor(nowSec / 60) * 60;
        const hourUnix = Math.floor(nowSec / 3600) * 3600;
        const seededChangelogPayload = JSON.stringify({
            checked_at: new Date(nowSec * 1000).toISOString(),
            stale: false,
            items: [
                {
                    id: 1,
                    slug: "v1.0.0",
                    version: "v1.0.0",
                    categories: ["feature", "improvement"],
                    title_ja: "一般提供を開始しました",
                    body_ja:
                        "更新履歴ページと多言語対応を追加しました。\n\n## 主な変更点\n\n- Web で過去の更新を確認可能\n- `/join` で最新のお知らせを表示",
                    body_ja_nodes: [
                        ["p", {}, "更新履歴ページと多言語対応を追加しました。"],
                        ["h2", {}, "主な変更点"],
                        [
                            "ul",
                            {},
                            ["li", {}, "Web で過去の更新を確認可能"],
                            ["li", {}, ["code", {}, "/join"], " で最新のお知らせを表示"],
                        ],
                    ],
                    title_en: "General availability launch",
                    body_en:
                        "Added public changelog and Japanese-first localization.\n\n## Highlights\n\n- Browse history on the web\n- See updates on `/join`",
                    body_en_nodes: [
                        ["p", {}, "Added public changelog and Japanese-first localization."],
                        ["h2", {}, "Highlights"],
                        [
                            "ul",
                            {},
                            ["li", {}, "Browse history on the web"],
                            ["li", {}, "See updates on ", ["code", {}, "/join"]],
                        ],
                    ],
                    published_at: "2026-12-25T00:00:00Z",
                },
                {
                    id: 2,
                    slug: "v0.9.0",
                    version: "v0.9.0",
                    categories: ["improvement"],
                    title_ja: "読み上げの遅延を短縮しました",
                    body_ja: "初回発話までの待ち時間を改善しました。",
                    body_ja_nodes: [["p", {}, "初回発話までの待ち時間を改善しました。"]],
                    title_en: "",
                    body_en: "",
                    body_en_nodes: [],
                    published_at: "2026-12-24T00:00:00Z",
                },
            ],
        });
        await app.env.DB.batch([
            app.env.DB.prepare(
                "INSERT INTO uptime_minutes (minute_unix, status, reason, boot_id, latency_ms, checked_at) VALUES (?, 'operational', NULL, 'boot-secret-id', 18, ?)",
            ).bind(minuteUnix, nowSec),
            app.env.DB.prepare(
                "INSERT INTO uptime_hourly (hour_unix, total_minutes, operational_minutes, degraded_minutes, down_minutes, restart_count, first_minute_unix) VALUES (?, 1, 1, 0, 0, 0, ?)",
            ).bind(hourUnix, minuteUnix),
            app.env.DB.prepare(
                "INSERT INTO uptime_monitor_state (id, last_minute_unix, last_status, last_reason, last_boot_id, last_checked_at, last_latency_ms) VALUES (1, ?, 'operational', NULL, 'boot-secret-id', ?, 18)",
            ).bind(minuteUnix, nowSec),
            app.env.DB.prepare(
                "INSERT INTO changelog_cache (cache_key, payload_json, fetched_at, expires_at) VALUES ('published:v2', ?, ?, ?)",
            ).bind(seededChangelogPayload, nowSec, nowSec + 3600),
        ]);
    }, 60_000);

    afterAll(async () => {
        await app?.close();
    });

    test("rejects unauthenticated requests to all admin API endpoints with 401", async () => {
        const paths = [
            "/api/admin/overview",
            "/api/admin/badges",
            "/api/admin/search?q=test",
            "/api/admin/uptime",
            "/api/admin/timeseries",
            "/api/admin/guilds",
            "/api/admin/activity",
            "/api/admin/feedback",
            "/api/admin/changelog",
            "/api/admin/changelog/runs",
            "/api/admin/official-server",
            "/api/admin/presence",
            "/api/admin/flags",
            "/api/admin/railway",
            "/api/admin/cloudflare",
            "/api/admin/source-control",
            "/api/admin/security",
            "/api/admin/security/alert-config",
            "/api/admin/bans",
            "/api/admin/infra",
            "/api/admin/infra/logs",
            "/api/admin/infra/logs/stream",
        ];
        for (const path of paths) {
            const res = await app.server.fetch(path);
            expect(res.status, path).toBe(401);
            await res.body?.cancel();
        }
        for (const method of ["PUT", "DELETE"] as const) {
            const presenceRes = await app.server.fetch("/api/admin/presence", { method });
            expect(presenceRes.status, `${method} /api/admin/presence`).toBe(401);
            await presenceRes.body?.cancel();

            const officialRes = await app.server.fetch("/api/admin/official-server", { method });
            expect(officialRes.status, `${method} /api/admin/official-server`).toBe(401);
            await officialRes.body?.cancel();

            const flagRes = await app.server.fetch("/api/admin/flags/prewarm.typing", { method });
            expect(flagRes.status, `${method} /api/admin/flags/prewarm.typing`).toBe(401);
            await flagRes.body?.cancel();

            const alertConfigRes = await app.server.fetch("/api/admin/security/alert-config", {
                method,
            });
            expect(alertConfigRes.status, `${method} /api/admin/security/alert-config`).toBe(401);
            await alertConfigRes.body?.cancel();
        }
        for (const deletePath of ["/api/admin/feedback/1", "/api/admin/bans/1"]) {
            const res = await app.server.fetch(deletePath, { method: "DELETE" });
            expect(res.status, `DELETE ${deletePath}`).toBe(401);
            await res.body?.cancel();
        }
        for (const postPath of [
            "/api/admin/bans",
            "/api/admin/changelog/generate",
            "/api/admin/changelog/resync",
            "/api/admin/official-server/test-review",
            "/api/admin/security/test-webhook",
        ]) {
            const res = await app.server.fetch(postPath, { method: "POST" });
            expect(res.status, `POST ${postPath}`).toBe(401);
            await res.body?.cancel();
        }
        for (const internalPath of [
            "/api/internal/changelog/draft",
            "/api/internal/changelog/draft-failed",
            "/api/internal/changelog/post-publish",
        ]) {
            const res = await app.server.fetch(internalPath, { method: "POST" });
            expect([401, 503], `POST ${internalPath}`).toContain(res.status);
            await res.body?.cancel();
        }
    }, 30_000);

    test("renders locale-aware /uptime SSR HTML with index/follow and serves sanitized /api/public/uptime", async () => {
        const enRes = await app.server.fetch("/uptime", {
            headers: { Accept: "text/html", "Accept-Language": "en-US,en;q=0.9" },
        });
        expect(enRes.status).toBe(200);
        expect(enRes.headers.get("content-type")).toContain("text/html");
        expect(enRes.headers.get("vary")).toContain("Accept-Language");
        expect(enRes.headers.get("vary")).toContain("Cookie");
        const enHtml = await enRes.text();
        expect(enHtml).toContain('lang="en"');
        expect(enHtml).toContain('content="index, follow"');
        expect(enHtml).toContain("All systems operational");
        expect(enHtml).not.toContain("boot-secret-id");
        expect(enHtml).not.toContain("restart_count");

        const jaRes = await app.server.fetch("/uptime", {
            headers: { Accept: "text/html", "Accept-Language": "ja,en;q=0.5" },
        });
        expect(jaRes.status).toBe(200);
        const jaHtml = await jaRes.text();
        expect(jaHtml).toContain('lang="ja"');
        expect(jaHtml).toContain("正常に稼働しています");
        expect(jaHtml).not.toContain("boot-secret-id");

        const cookieOverrideRes = await app.server.fetch("/uptime", {
            headers: {
                Accept: "text/html",
                "Accept-Language": "en-US",
                Cookie: "voicett_locale=ja",
            },
        });
        expect(cookieOverrideRes.status).toBe(200);
        const cookieHtml = await cookieOverrideRes.text();
        expect(cookieHtml).toContain('lang="ja"');
        expect(cookieHtml).toContain("正常に稼働しています");

        const enAgainRes = await app.server.fetch("/uptime", {
            headers: { Accept: "text/html", "Accept-Language": "en-US" },
        });
        expect(enAgainRes.status).toBe(200);
        const enAgainHtml = await enAgainRes.text();
        expect(enAgainHtml).toContain('lang="en"');
        expect(enAgainHtml).toContain("All systems operational");

        const apiRes = await app.server.fetch("/api/public/uptime?window=72h");
        expect(apiRes.status).toBe(200);
        const body = (await apiRes.json()) as {
            status: string;
            uptime: { has_data: boolean; overall_pct: number };
        };
        expect(body.status).toBe("operational");
        expect(body.uptime.has_data).toBe(true);
        expect(body.uptime.overall_pct).toBe(100);
        expect(JSON.stringify(body)).not.toContain("boot-secret-id");
        expect(JSON.stringify(body)).not.toContain("restart_count");
    });

    test("renders locale-aware /changelog SSR HTML, Atom feeds, and /api/public/changelog", async () => {
        // Default without Accept-Language renders in Japanese
        const defaultRes = await app.server.fetch("/changelog", {
            headers: { Accept: "text/html" },
        });
        expect(defaultRes.status).toBe(200);
        expect(defaultRes.headers.get("content-type")).toContain("text/html");
        expect(defaultRes.headers.get("vary")).toContain("Accept-Language");
        expect(defaultRes.headers.get("vary")).toContain("Cookie");
        const defaultHtml = await defaultRes.text();
        expect(defaultHtml).toContain('lang="ja"');
        expect(defaultHtml).toContain('content="index, follow"');
        expect(defaultHtml).toContain("application/atom+xml");
        expect(defaultHtml).toContain("/changelog.xml");
        expect(defaultHtml).toContain("/changelog.en.xml");
        expect(defaultHtml).toContain("更新履歴");
        expect(defaultHtml).toContain("一般提供を開始しました");
        expect(defaultHtml).toContain('id="v1.0.0"');

        // English Accept-Language renders English UI + English entry + Japanese fallback entry
        const enRes = await app.server.fetch("/changelog", {
            headers: { Accept: "text/html", "Accept-Language": "en-US,en;q=0.9" },
        });
        expect(enRes.status).toBe(200);
        const enHtml = await enRes.text();
        expect(enHtml).toContain('lang="en"');
        expect(enHtml).toContain("General availability launch");
        expect(enHtml).toContain("読み上げの遅延を短縮しました");
        expect(enHtml).toContain("Showing Japanese release notes");

        // Atom 1.0 feeds (JA and EN)
        const atomJaRes = await app.server.fetch("/changelog.xml");
        expect(atomJaRes.status).toBe(200);
        expect(atomJaRes.headers.get("content-type")).toContain("application/atom+xml");
        const atomJaXml = await atomJaRes.text();
        expect(atomJaXml).toContain('<feed xmlns="http://www.w3.org/2005/Atom"');
        expect(atomJaXml).toContain("一般提供を開始しました");
        expect(atomJaXml).toContain("/changelog#v1.0.0");

        const atomEnRes = await app.server.fetch("/changelog.en.xml");
        expect(atomEnRes.status).toBe(200);
        expect(atomEnRes.headers.get("content-type")).toContain("application/atom+xml");
        const atomEnXml = await atomEnRes.text();
        expect(atomEnXml).toContain("General availability launch");
        expect(atomEnXml).toContain("/changelog#v1.0.0");

        const apiRes = await app.server.fetch("/api/public/changelog");
        expect(apiRes.status).toBe(200);
        const apiBody = (await apiRes.json()) as {
            stale: boolean;
            items: Array<{ slug: string; version: string; categories: string[] }>;
        };
        expect(apiBody.stale).toBe(false);
        expect(apiBody.items.map((item) => item.version)).toEqual(["v1.0.0", "v0.9.0"]);
        expect(apiBody.items[0]?.categories).toEqual(["feature", "improvement"]);
    });

    test("renders locale-aware /terms and /privacy SSR HTML unauthenticated with public cache headers", async () => {
        for (const page of [
            {
                path: "/terms",
                jaTitle: "利用規約",
                enTitle: "Terms of Service",
                jaBody: "第1条（適用）",
            },
            {
                path: "/privacy",
                jaTitle: "プライバシーポリシー",
                enTitle: "Privacy Policy",
                jaBody: "第1条（個人情報）",
            },
        ] as const) {
            const jaRes = await app.server.fetch(page.path, {
                headers: { Accept: "text/html" },
            });
            expect(jaRes.status, `JA ${page.path}`).toBe(200);
            expect(jaRes.headers.get("content-type")).toContain("text/html");
            expect(jaRes.headers.get("cache-control")).toContain("public");
            expect(jaRes.headers.get("vary")).toContain("Accept-Language");
            expect(jaRes.headers.get("vary")).toContain("Cookie");
            const jaHtml = await jaRes.text();
            expect(jaHtml).toContain('lang="ja"');
            expect(jaHtml).toContain('content="index, follow"');
            expect(jaHtml).toContain(page.jaTitle);
            expect(jaHtml).toContain(page.jaBody);
            expect(jaHtml).not.toContain("An English translation is not yet available");

            const enRes = await app.server.fetch(page.path, {
                headers: { Accept: "text/html", "Accept-Language": "en-US,en;q=0.9" },
            });
            expect(enRes.status, `EN ${page.path}`).toBe(200);
            const enHtml = await enRes.text();
            expect(enHtml).toContain('lang="en"');
            expect(enHtml).toContain(page.enTitle);
            expect(enHtml).toContain("An English translation is not yet available");
            expect(enHtml).toContain(page.jaBody);
        }
    });

    test("keeps /login strictly English and noindex even with a Japanese locale cookie, and renders error.vue on 404", async () => {
        const loginRes = await app.server.fetch("/login", {
            headers: { Accept: "text/html", Cookie: "voicett_locale=ja" },
        });
        expect(loginRes.status).toBe(200);
        expect(loginRes.headers.get("x-robots-tag")).toBe("noindex, nofollow");
        expect(loginRes.headers.get("cache-control")).toBe("private, no-store");
        const loginHtml = await loginRes.text();
        expect(loginHtml).toContain('lang="en"');
        expect(loginHtml).toContain("Continue with Discord");

        const notFoundRes = await app.server.fetch("/definitely-missing-page-xyz", {
            headers: { Accept: "text/html" },
        });
        expect(notFoundRes.status).toBe(404);
        const notFoundHtml = await notFoundRes.text();
        expect(notFoundHtml).toContain("ページが見つかりません");
        expect(notFoundHtml).toContain('content="noindex, nofollow"');

        const notFoundEnRes = await app.server.fetch("/definitely-missing-page-xyz", {
            headers: { Accept: "text/html", "Accept-Language": "en-US" },
        });
        expect(notFoundEnRes.status).toBe(404);
        const notFoundEnHtml = await notFoundEnRes.text();
        expect(notFoundEnHtml).toContain("Page not found");

        const callbackRes = await app.server.fetch("/invite/callback?error=access_denied", {
            headers: { Accept: "text/html" },
        });
        expect(callbackRes.status).toBe(200);
        expect(callbackRes.headers.get("cache-control")).toContain("no-store");
        expect(callbackRes.headers.get("referrer-policy")).toBe("no-referrer");
        expect(callbackRes.headers.get("x-robots-tag")).toBe("noindex, nofollow");
    });

    test("redirects / to /invite and seals OAuth state cookie with VITEHUB_SECRET", async () => {
        const rootRes = await app.server.fetch("/", { redirect: "manual" });
        expect(rootRes.status).toBe(302);
        expect(rootRes.headers.get("location")).toBe("/invite");

        const inviteRes = await app.server.fetch("/invite", { redirect: "manual" });
        expect(inviteRes.status).toBe(302);
        const location = inviteRes.headers.get("location") ?? "";
        expect(location).toContain("https://discord.com/oauth2/authorize");
        expect(location).toContain("permissions=3148800");
        const setCookie = inviteRes.headers.get("set-cookie") ?? "";
        expect(setCookie).toContain("voicett_invite_state=");
        expect(setCookie).toContain("HttpOnly");
        expect(inviteRes.headers.get("cache-control")).toBe("no-store");
    });

    test("fails closed with 503 on /invite when VITEHUB_SECRET is missing", async () => {
        const withoutSecret = await builtWorker({ secrets: { VITEHUB_SECRET: "" } });
        try {
            const res = await withoutSecret.server.fetch("/invite", { redirect: "manual" });
            expect(res.status).toBe(503);
            expect(res.headers.get("cache-control")).toBe("no-store");
        } finally {
            await withoutSecret.close();
        }
    }, 30_000);

    test("disables /api/dev/session in production builds even on loopback with opt-in flag", async () => {
        const withDevFlag = await builtWorker({
            secrets: {
                VOICETT_DEV_LOCAL_AUTH: "1",
                OWNER_USER_IDS: "111111111111111111",
            },
        });
        try {
            const getRes = await withDevFlag.server.fetch("/api/dev/session");
            expect(getRes.status).toBe(404);

            const postRes = await withDevFlag.server.fetch("/api/dev/session", {
                method: "POST",
            });
            expect(postRes.status).toBe(404);
            expect(postRes.headers.get("set-cookie")).toBeNull();
        } finally {
            await withDevFlag.close();
        }
    }, 30_000);

    test("disables /api/preview/session in production and fails closed with 403 + noindex in preview without Access JWT", async () => {
        const prodRes = await app.server.fetch("/api/preview/session", {
            method: "POST",
        });
        expect(prodRes.status).toBe(404);

        const previewApp = await builtWorker({
            secrets: {
                VOICETT_ENV: "preview",
                CF_ACCESS_TEAM_DOMAIN: "example.cloudflareaccess.com",
                CF_ACCESS_PREVIEW_AUD: "preview-aud-123",
                CF_ACCESS_PREVIEW_ALLOWED_EMAILS: "owner@example.com",
            },
        });
        try {
            const unauthUptime = await previewApp.server.fetch("/uptime");
            expect(unauthUptime.status).toBe(403);
            expect(unauthUptime.headers.get("x-robots-tag")).toBe("noindex, nofollow, noarchive");
            expect(unauthUptime.headers.get("cache-control")).toBe("private, no-store");

            const blockedMcp = await previewApp.server.fetch("/mcp");
            expect(blockedMcp.status).toBe(403);

            const blockedPreviewSession = await previewApp.server.fetch("/api/preview/session", {
                method: "POST",
            });
            expect(blockedPreviewSession.status).toBe(403);

            const blockedInternal = await previewApp.server.fetch("/api/internal/changelog/draft", {
                method: "POST",
            });
            expect(blockedInternal.status).toBe(403);

            const blockedOverlay = await previewApp.server.fetch("/overlay/v1");
            expect(blockedOverlay.status).toBe(403);
            expect(blockedOverlay.headers.get("referrer-policy")).toBe("no-referrer");
            expect(blockedOverlay.headers.get("x-robots-tag")).toBe("noindex, nofollow, noarchive");

            const blockedLive = await previewApp.server.fetch("/live");
            expect(blockedLive.status).toBe(403);
            expect(blockedLive.headers.get("referrer-policy")).toBe("no-referrer");

            const blockedLiveApi = await previewApp.server.fetch("/api/live/workspaces");
            expect(blockedLiveApi.status).toBe(403);

            const blockedLiveBootstrap = await previewApp.server.fetch("/api/live/bootstrap");
            expect(blockedLiveBootstrap.status).toBe(403);

            const blockedTokenRefresh = await previewApp.server.fetch(
                "/api/internal/stream-tokens/refresh",
                { method: "POST" },
            );
            expect(blockedTokenRefresh.status).toBe(403);
        } finally {
            await previewApp.close();
        }
    }, 30_000);

    test("serves /overlay/v1 as an edge-cacheable no-referrer noindex shell without leaking tokens", async () => {
        const res = await app.server.fetch("/overlay/v1");
        expect(res.status).toBe(200);
        expect(res.headers.get("referrer-policy")).toBe("no-referrer");
        expect(res.headers.get("x-robots-tag")).toContain("noindex");
        expect(res.headers.get("cache-control")).toContain("public");
        const html = await res.text();
        expect(html).toContain('name="referrer" content="no-referrer"');
        expect(html).toContain('name="robots" content="noindex, nofollow"');
    }, 30_000);

    test("renders /live/login with strict noindex/no-store/no-referrer headers and rejects unauthenticated /api/live/* with 401", async () => {
        const loginRes = await app.server.fetch("/live/login", {
            headers: { Accept: "text/html" },
        });
        expect(loginRes.status).toBe(200);
        expect(loginRes.headers.get("x-robots-tag")).toBe("noindex, nofollow");
        expect(loginRes.headers.get("cache-control")).toBe("private, no-store");
        expect(loginRes.headers.get("referrer-policy")).toBe("no-referrer");
        const loginHtml = await loginRes.text();
        expect(loginHtml).toContain('lang="ja"');
        expect(loginHtml).toContain('content="noindex, nofollow"');
        expect(loginHtml).toContain("Twitch");
        expect(loginHtml).toContain("Google");

        for (const legacyPath of ["/studio", "/studio/login"]) {
            const legacyRes = await app.server.fetch(legacyPath, {
                headers: { Accept: "text/html" },
            });
            expect(legacyRes.status, legacyPath).toBe(404);
            await legacyRes.body?.cancel();
        }

        for (const livePath of [
            "/api/live/me",
            "/api/live/bootstrap",
            "/api/live/workspaces",
            "/api/live/workspaces/ws_0123456789abcdef01234567",
            "/api/live/workspaces/ws_0123456789abcdef01234567/bundle",
            "/api/live/workspaces/ws_0123456789abcdef01234567/status",
            "/api/live/workspaces/ws_0123456789abcdef01234567/sessions",
            "/api/live/workspaces/ws_0123456789abcdef01234567/bindings",
            "/api/live/workspaces/ws_0123456789abcdef01234567/dict",
        ]) {
            const res = await app.server.fetch(livePath);
            expect(res.status, livePath).toBe(401);
            expect(res.headers.get("cache-control")).toBe("private, no-store");
            expect(res.headers.get("referrer-policy")).toBe("no-referrer");
            await res.body?.cancel();
        }

        const mutatingChecks: ReadonlyArray<{ method: string; path: string }> = [
            { method: "POST", path: "/api/live/consent" },
            { method: "POST", path: "/api/live/workspaces" },
            { method: "PATCH", path: "/api/live/workspaces/ws_0123456789abcdef01234567" },
            { method: "DELETE", path: "/api/live/workspaces/ws_0123456789abcdef01234567" },
            {
                method: "POST",
                path: "/api/live/workspaces/ws_0123456789abcdef01234567/sessions",
            },
            {
                method: "POST",
                path: "/api/live/workspaces/ws_0123456789abcdef01234567/sessions/sess_0123456789abcdef01234567/rotate-token",
            },
            {
                method: "PATCH",
                path: "/api/live/workspaces/ws_0123456789abcdef01234567/sessions/sess_0123456789abcdef01234567",
            },
            {
                method: "DELETE",
                path: "/api/live/workspaces/ws_0123456789abcdef01234567/sessions/sess_0123456789abcdef01234567",
            },
            {
                method: "PUT",
                path: "/api/live/workspaces/ws_0123456789abcdef01234567/bindings",
            },
            {
                method: "DELETE",
                path: "/api/live/workspaces/ws_0123456789abcdef01234567/bindings/1",
            },
            {
                method: "PUT",
                path: "/api/live/workspaces/ws_0123456789abcdef01234567/dict",
            },
            {
                method: "DELETE",
                path: "/api/live/workspaces/ws_0123456789abcdef01234567/dict/1",
            },
        ];
        for (const check of mutatingChecks) {
            const res = await app.server.fetch(check.path, { method: check.method });
            expect(res.status, `${check.method} ${check.path}`).toBe(401);
            expect(res.headers.get("cache-control")).toBe("private, no-store");
            await res.body?.cancel();
        }
    }, 30_000);

    test("backfills legacy pure-Discord owner session cookie for /admin while blocking Live /api/auth/update-user discordId forgery", async () => {
        const nowMs = Date.now();
        const ownerDiscordId = app.secrets.OWNER_USER_IDS!;
        const authSecret = app.secrets.BETTER_AUTH_SECRET!;

        // Seed a legacy Discord owner (discord_id = NULL) and a Twitch Live user.
        await app.env.DB.batch([
            app.env.DB.prepare(
                "INSERT INTO user (id, name, email, email_verified, created_at, updated_at, discord_id) VALUES (?, ?, ?, 1, ?, ?, NULL)",
            ).bind(
                "built_legacy_owner",
                "Legacy Owner",
                `${ownerDiscordId}@users.discord.invalid`,
                nowMs,
                nowMs,
            ),
            app.env.DB.prepare(
                "INSERT INTO account (id, account_id, provider_id, user_id, created_at, updated_at) VALUES (?, ?, 'discord', ?, ?, ?)",
            ).bind("built_acc_owner", ownerDiscordId, "built_legacy_owner", nowMs, nowMs),
            app.env.DB.prepare(
                "INSERT INTO session (id, expires_at, token, created_at, updated_at, user_id) VALUES (?, ?, ?, ?, ?, ?)",
            ).bind(
                "built_sess_owner",
                nowMs + 3_600_000,
                "built-owner-token-1",
                nowMs,
                nowMs,
                "built_legacy_owner",
            ),
            app.env.DB.prepare(
                "INSERT INTO user (id, name, email, email_verified, created_at, updated_at, discord_id) VALUES (?, ?, ?, 1, ?, ?, NULL)",
            ).bind("built_live_user", "Streamer", "77777@users.twitch.invalid", nowMs, nowMs),
            app.env.DB.prepare(
                "INSERT INTO account (id, account_id, provider_id, user_id, created_at, updated_at) VALUES (?, ?, 'twitch', ?, ?, ?)",
            ).bind("built_acc_live", "77777", "built_live_user", nowMs, nowMs),
            app.env.DB.prepare(
                "INSERT INTO session (id, expires_at, token, created_at, updated_at, user_id) VALUES (?, ?, ?, ?, ?, ?)",
            ).bind(
                "built_sess_live",
                nowMs + 3_600_000,
                "built-live-token-1",
                nowMs,
                nowMs,
                "built_live_user",
            ),
        ]);

        const ownerCookie = `__Secure-better-auth.session_token=${await signBetterAuthCookieValue("built-owner-token-1", authSecret)}; better-auth.session_token=${await signBetterAuthCookieValue("built-owner-token-1", authSecret)}`;
        const liveCookie = `__Secure-better-auth.session_token=${await signBetterAuthCookieValue("built-live-token-1", authSecret)}; better-auth.session_token=${await signBetterAuthCookieValue("built-live-token-1", authSecret)}`;

        // Before migration 0010, legacy owner with discord_id = NULL is blocked at the owner boundary.
        const beforeRes = await app.server.fetch("/admin", {
            headers: { Cookie: ownerCookie, Accept: "text/html" },
        });
        expect(beforeRes.status).toBe(403);
        await beforeRes.body?.cancel();

        // Run migration 0010 against D1 (same SQL bundled into .output/server/migrations).
        const backfillSql = await readFile(
            resolve(
                "server/databases/default/migrations/20261229180000_backfill_owner_discord_id/migration.sql",
            ),
            "utf8",
        );
        await app.env.DB.prepare(backfillSql).run();

        // Existing owner session cookie now accesses /admin and /api/admin/badges without re-logging in.
        const afterRes = await app.server.fetch("/admin", {
            headers: { Cookie: ownerCookie, Accept: "text/html" },
            redirect: "manual",
        });
        expect(afterRes.status).toBe(200);
        await afterRes.body?.cancel();

        const badgesRes = await app.server.fetch("/api/admin/badges", {
            headers: { Cookie: ownerCookie },
        });
        expect(badgesRes.status).toBe(200);
        await badgesRes.body?.cancel();

        // Live user attempts to spoof `discordId` via Better Auth `/api/auth/update-user`:
        // `input: false` MUST reject `discordId` (400) while allowing normal profile updates (200).
        const legitUpdateRes = await app.server.fetch("/api/auth/update-user", {
            method: "POST",
            headers: {
                Cookie: liveCookie,
                "Content-Type": "application/json",
                Origin: "https://voicett.liria.me",
            },
            body: JSON.stringify({ name: "Renamed Streamer" }),
        });
        expect(legitUpdateRes.status).toBe(200);
        await legitUpdateRes.body?.cancel();

        const spoofRes = await app.server.fetch("/api/auth/update-user", {
            method: "POST",
            headers: {
                Cookie: liveCookie,
                "Content-Type": "application/json",
                Origin: "https://voicett.liria.me",
            },
            body: JSON.stringify({ name: "Renamed Streamer", discordId: ownerDiscordId }),
        });
        expect(spoofRes.status).toBe(400);
        await spoofRes.body?.cancel();

        const liveRow = await app.env.DB.prepare("SELECT name, discord_id FROM user WHERE id = ?")
            .bind("built_live_user")
            .first<{ name: string; discord_id: string | null }>();
        expect(liveRow?.name).toBe("Renamed Streamer");
        expect(liveRow?.discord_id ?? null).toBeNull();

        const liveAdminRes = await app.server.fetch("/admin", {
            headers: { Cookie: liveCookie, Accept: "text/html" },
        });
        expect(liveAdminRes.status).toBe(403);
        await liveAdminRes.body?.cancel();
    }, 30_000);
});
