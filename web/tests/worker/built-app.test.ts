import { afterAll, beforeAll, describe, expect, test } from "vitest";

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
                    slug: "2026-12-ga-release",
                    version: "v1.0.0",
                    category: "feature",
                    title_ja: "一般提供を開始しました",
                    summary_ja: "更新履歴ページと多言語対応を追加しました。",
                    body_ja: "- Web で過去の更新を確認可能\n- /join で最新のお知らせを表示",
                    title_en: "General availability launch",
                    summary_en: "Added public changelog and Japanese-first localization.",
                    body_en: "- Browse history on the web\n- See updates on /join",
                    published_at: "2026-12-25T00:00:00Z",
                },
                {
                    id: 2,
                    slug: "2026-12-ja-only-note",
                    version: "",
                    category: "improvement",
                    title_ja: "読み上げの遅延を短縮しました",
                    summary_ja: "初回発話までの待ち時間を改善しました。",
                    body_ja: "",
                    title_en: "",
                    summary_en: "",
                    body_en: "",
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
                "INSERT INTO changelog_cache (cache_key, payload_json, fetched_at, expires_at) VALUES ('published:v1', ?, ?, ?)",
            ).bind(seededChangelogPayload, nowSec, nowSec + 3600),
        ]);
    }, 60_000);

    afterAll(async () => {
        await app?.close();
    });

    test("rejects unauthenticated requests to all admin API endpoints with 401", async () => {
        const paths = [
            "/api/admin/overview",
            "/api/admin/uptime",
            "/api/admin/timeseries",
            "/api/admin/guilds",
            "/api/admin/activity",
            "/api/admin/feedback",
            "/api/admin/changelog",
            "/api/admin/presence",
            "/api/admin/flags",
            "/api/admin/railway",
            "/api/admin/cloudflare",
            "/api/admin/source-control",
            "/api/admin/security",
            "/api/admin/infra",
            "/api/admin/infra/logs",
            "/api/admin/infra/logs/stream",
        ];
        for (const path of paths) {
            const res = await app.server.fetch(path);
            expect(res.status, path).toBe(401);
        }
        for (const method of ["PUT", "DELETE"] as const) {
            const presenceRes = await app.server.fetch("/api/admin/presence", { method });
            expect(presenceRes.status, `${method} /api/admin/presence`).toBe(401);

            const flagRes = await app.server.fetch("/api/admin/flags/prewarm.typing", { method });
            expect(flagRes.status, `${method} /api/admin/flags/prewarm.typing`).toBe(401);
        }
    });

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

    test("renders locale-aware /changelog SSR HTML (ja default + en fallback) and serves /api/public/changelog", async () => {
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
        expect(defaultHtml).toContain("更新履歴");
        expect(defaultHtml).toContain("一般提供を開始しました");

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

        const apiRes = await app.server.fetch("/api/public/changelog");
        expect(apiRes.status).toBe(200);
        const apiBody = (await apiRes.json()) as {
            stale: boolean;
            items: Array<{ slug: string }>;
        };
        expect(apiBody.stale).toBe(false);
        expect(apiBody.items.map((item) => item.slug)).toEqual([
            "2026-12-ga-release",
            "2026-12-ja-only-note",
        ]);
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
        } finally {
            await previewApp.close();
        }
    }, 30_000);
});
