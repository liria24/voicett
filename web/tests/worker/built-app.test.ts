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
            "/api/admin/railway",
            "/api/admin/cloudflare",
            "/api/admin/source-control",
            "/api/admin/security",
        ];
        for (const path of paths) {
            const res = await app.server.fetch(path);
            expect(res.status, path).toBe(401);
        }
    });

    test("renders /uptime SSR HTML with index/follow and serves sanitized /api/public/uptime", async () => {
        const htmlRes = await app.server.fetch("/uptime", {
            headers: { Accept: "text/html" },
        });
        expect(htmlRes.status).toBe(200);
        expect(htmlRes.headers.get("content-type")).toContain("text/html");
        const html = await htmlRes.text();
        expect(html).toContain('content="index, follow"');
        expect(html).toContain("voicett");
        expect(html).not.toContain("boot-secret-id");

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
});
