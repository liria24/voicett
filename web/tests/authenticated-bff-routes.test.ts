import type { H3Event } from "vite-hub/server";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";

import adminBadgesHandler from "../server/api/admin/badges.get";
import adminFeedbackIssueHandler from "../server/api/admin/feedback/issue.post";
import adminFlagPutHandler from "../server/api/admin/flags/[key].put";
import adminOverviewHandler from "../server/api/admin/overview.get";
import internalChangelogPostPublishHandler from "../server/api/internal/changelog/post-publish.post";
import studioWorkspacesGetHandler from "../server/api/studio/workspaces.get";
import studioSessionsPostHandler from "../server/api/studio/workspaces/[id]/sessions.post";
import type { EnvRecord } from "../server/utils/env";
import { resetInternalJwtCachesForTest, sha256HexUtf8 } from "../server/utils/internal-jwt";
import { resetOwnerCacheForTest } from "../server/utils/owner";
import { setVerifiedRequestOwner } from "../server/utils/owner-boundary";
import {
    querySecuritySnapshot,
    resetSecuritySnapshotCacheForTest,
    upsertSecurityIncident,
} from "../server/utils/security-store";
import { clearStudioAuthCacheForTest } from "../server/utils/studio-delegation";
import { resetVoicettCacheForTest } from "../server/utils/voicett-client";
import { openMigratedTestD1 } from "./helpers/sqlite-d1";
import { base64UrlEncode, encodeJsonBase64Url } from "./helpers/test-crypto";

const { mockRequireAuth, mockGetRuntimeEnv, mockRouterParams } = vi.hoisted(() => ({
    mockRequireAuth: vi.fn(),
    mockGetRuntimeEnv: vi.fn(),
    mockRouterParams: new WeakMap<object, Record<string, string>>(),
}));

vi.mock("vite-hub/auth/server", () => ({
    requireAuth: mockRequireAuth,
}));

vi.mock("../server/utils/runtime-env", async (importOriginal) => {
    const actual = await importOriginal<Record<string, unknown>>();
    const createWaitUntil = actual.createWaitUntil as (
        event?: object,
    ) => (promise: Promise<unknown>) => void;
    return {
        ...actual,
        getRuntimeEnv: mockGetRuntimeEnv,
        getRequestContext: (event?: object) => ({
            env: mockGetRuntimeEnv(event) as EnvRecord,
            waitUntil: createWaitUntil(event),
        }),
    };
});

vi.mock("vite-hub/server", async (importOriginal) => {
    const actual = await importOriginal<Record<string, unknown>>();
    return {
        ...actual,
        getRouterParam: (event: object, name: string) => mockRouterParams.get(event)?.[name],
    };
});

function bytesToPem(label: string, bytes: Uint8Array): string {
    let bin = "";
    for (const b of bytes) {
        bin += String.fromCharCode(b);
    }
    return `-----BEGIN ${label}-----\n${btoa(bin)}\n-----END ${label}-----`;
}

async function generateEs256KeyPair(): Promise<{
    privateKey: CryptoKey;
    privateKeyPem: string;
    publicKeyPem: string;
}> {
    const pair = await crypto.subtle.generateKey({ name: "ECDSA", namedCurve: "P-256" }, true, [
        "sign",
        "verify",
    ]);
    const pkcs8 = new Uint8Array(await crypto.subtle.exportKey("pkcs8", pair.privateKey));
    const spki = new Uint8Array(await crypto.subtle.exportKey("spki", pair.publicKey));
    return {
        privateKey: pair.privateKey,
        privateKeyPem: bytesToPem("PRIVATE KEY", pkcs8),
        publicKeyPem: bytesToPem("PUBLIC KEY", spki),
    };
}

async function signEs256(
    privateKey: CryptoKey,
    header: Record<string, unknown>,
    payload: Record<string, unknown>,
): Promise<string> {
    const input = `${encodeJsonBase64Url(header)}.${encodeJsonBase64Url(payload)}`;
    const sig = await crypto.subtle.sign(
        { name: "ECDSA", hash: "SHA-256" },
        privateKey,
        new TextEncoder().encode(input),
    );
    return `${input}.${base64UrlEncode(new Uint8Array(sig))}`;
}

function makeEvent(options: {
    url: string;
    method?: string;
    headers?: Record<string, string>;
    body?: string;
    params?: Record<string, string>;
    pendingWaitUntil?: Promise<unknown>[];
}): H3Event {
    const req = new Request(options.url, {
        method: options.method ?? "GET",
        headers: options.headers,
        body: options.body,
    });
    const event = {
        req,
        res: { headers: new Headers() },
        context: {},
        ...(options.pendingWaitUntil
            ? {
                  waitUntil: (p: Promise<unknown>) => {
                      options.pendingWaitUntil!.push(p);
                  },
              }
            : {}),
    } as unknown as H3Event;
    if (options.params) {
        mockRouterParams.set(event, options.params);
    }
    return event;
}

const OWNER_DISCORD_ID = "111111111111111111";

describe("Authenticated BFF API route wiring (/api/admin, /api/studio, /api/internal)", () => {
    beforeEach(() => {
        resetOwnerCacheForTest();
        resetVoicettCacheForTest();
        resetSecuritySnapshotCacheForTest();
        clearStudioAuthCacheForTest();
        resetInternalJwtCachesForTest();
    });

    afterEach(() => {
        vi.restoreAllMocks();
        mockRequireAuth.mockReset();
        mockGetRuntimeEnv.mockReset();
    });

    test("/api/admin/* authorizes verified Bot Owner, rejects non-owner with 403, and keeps /api/admin/badges Sleep-Safe", async () => {
        const { sqlite, db } = openMigratedTestD1();
        const nowMs = Date.now();
        sqlite
            .prepare(
                "INSERT INTO user (id, name, email, email_verified, created_at, updated_at, discord_id) VALUES (?, ?, ?, 1, ?, ?, ?)",
            )
            .run(
                "u_owner",
                "Owner",
                `${OWNER_DISCORD_ID}@users.discord.invalid`,
                nowMs,
                nowMs,
                OWNER_DISCORD_ID,
            );
        sqlite
            .prepare(
                "INSERT INTO user (id, name, email, email_verified, created_at, updated_at, discord_id) VALUES (?, ?, ?, 1, ?, ?, NULL)",
            )
            .run("u_streamer", "Streamer", "tw@users.twitch.invalid", nowMs, nowMs);

        const env: EnvRecord = {
            DB: db,
            OWNER_USER_IDS: OWNER_DISCORD_ID,
            VOICETT_API_BASE_URL: "https://api.voicett.internal",
            VOICETT_OIDC: { getToken: async () => "oidc-admin-jwt" },
        };
        mockGetRuntimeEnv.mockReturnValue(env);

        await upsertSecurityIncident(env, {
            fingerprint: "test:badge-open",
            category: "unauthorized_access",
            severity: "high",
            title: "Open alert",
            description: "Badge verification",
            nowSec: Math.floor(nowMs / 1000),
        });

        const pendingWaitUntil: Promise<unknown>[] = [];

        // 1. Authenticated non-owner is rejected with 403 on /api/admin/badges.
        mockRequireAuth.mockResolvedValue({
            user: { id: "u_streamer", name: "Streamer", image: null },
        });
        await expect(
            adminBadgesHandler(
                makeEvent({
                    url: "https://voicett.liria.me/api/admin/badges",
                    pendingWaitUntil,
                }),
            ),
        ).rejects.toMatchObject({ status: 403 });

        // 2. Authenticated Bot Owner hits /api/admin/badges: D1-only (ZERO Go API fetches).
        mockRequireAuth.mockResolvedValue({
            user: {
                id: "u_owner",
                name: "Owner",
                image: null,
                discordId: OWNER_DISCORD_ID,
            },
        });
        const fetchSpy = vi.spyOn(globalThis, "fetch");
        const badgesEvent = makeEvent({
            url: "https://voicett.liria.me/api/admin/badges",
            pendingWaitUntil,
        });
        setVerifiedRequestOwner(badgesEvent, { userId: "u_owner", discordId: OWNER_DISCORD_ID });
        const badgesRes = await adminBadgesHandler(badgesEvent);
        if (!(badgesRes instanceof Response)) {
            throw new Error("Expected Response with ETag from GET admin handler");
        }
        expect(badgesRes.status).toBe(200);
        expect(badgesRes.headers.get("etag")).toBeTruthy();
        const badges = await badgesRes.json<{
            feedback_open: number | null;
            security_open: number;
            security_open_high_plus: number;
        }>();
        expect(fetchSpy).not.toHaveBeenCalled();
        expect(badges.feedback_open).toBeNull();
        expect(badges.security_open).toBeGreaterThanOrEqual(1);
        expect(badges.security_open_high_plus).toBeGreaterThanOrEqual(1);

        // 3. Authenticated /api/admin/overview forwards OIDC request to Go /health + /v1/admin/overview.
        fetchSpy.mockImplementation(async (input, init) => {
            const url = new URL(String(input));
            const method = init?.method ?? "GET";
            if (url.pathname === "/health") {
                return new Response(
                    JSON.stringify({ status: "ok", uptime_seconds: 120, version: "1.0.0" }),
                    { status: 200 },
                );
            }
            if (url.pathname === "/v1/admin/overview") {
                return new Response(
                    JSON.stringify({
                        timestamp: "2026-12-29T00:00:00Z",
                        started_at: "2026-12-29T00:00:00Z",
                        uptime_seconds: 120,
                        discord_connected: true,
                        total_guilds: 5,
                        active_guilds_24h: 2,
                        active_guilds_7d: 3,
                        chibi_loaded: false,
                        audio_cache_max_bytes: 1024,
                        active_sessions: [],
                        store: {},
                        telemetry: {},
                    }),
                    { status: 200 },
                );
            }
            if (method === "PUT" && url.pathname === "/v1/admin/flags/prewarm.typing") {
                return new Response(
                    JSON.stringify({ timestamp: "2026-12-29T00:00:00Z", flags: [] }),
                    { status: 200 },
                );
            }
            return new Response("not found", { status: 404 });
        });
        const overviewRes = await adminOverviewHandler(
            makeEvent({
                url: "https://voicett.liria.me/api/admin/overview?refresh=1",
                pendingWaitUntil,
            }),
        );
        if (!(overviewRes instanceof Response)) {
            throw new Error("Expected Response with ETag from GET admin overview handler");
        }
        expect(overviewRes.status).toBe(200);
        const overviewBody = await overviewRes.json<{
            online: boolean;
            overview?: { total_guilds: number };
        }>();
        expect(overviewBody.online).toBe(true);
        expect(overviewBody.overview?.total_guilds).toBe(5);

        // 4. Authenticated /api/admin/flags/[key] validates payload and forwards PUT to Go.
        const flagRes = await adminFlagPutHandler(
            makeEvent({
                url: "https://voicett.liria.me/api/admin/flags/prewarm.typing",
                method: "PUT",
                headers: { "Content-Type": "application/json" },
                body: JSON.stringify({
                    enabled: true,
                    rollout_percent: 25,
                    rollout_scope: "guild",
                    guild_overrides: {},
                    user_overrides: {},
                }),
                params: { key: "prewarm.typing" },
                pendingWaitUntil,
            }),
        );
        expect(flagRes).toMatchObject({ flags: [] });

        // 5. Authenticated /api/admin/feedback/issue blocks secrets via DLP with 422.
        await expect(
            adminFeedbackIssueHandler(
                makeEvent({
                    url: "https://voicett.liria.me/api/admin/feedback/issue",
                    method: "POST",
                    headers: { "Content-Type": "application/json" },
                    body: JSON.stringify({
                        feedback_id: 42,
                        title: "Token ghp_1234567890abcdef1234567890abcdef1234",
                        body: "details",
                    }),
                    pendingWaitUntil,
                }),
            ),
        ).rejects.toMatchObject({ status: 422 });

        await Promise.allSettled(pendingWaitUntil);
        const snap = await querySecuritySnapshot(env, { status: "open", refresh: true });
        expect(snap.incidents.some((i) => i.fingerprint === "admin_api:forbidden:u_streamer")).toBe(
            true,
        );
    });

    test("/api/studio/* forwards Studio OIDC + ES256 Actor JWT for non-Discord streamer users and validates workspace IDs", async () => {
        const { db } = openMigratedTestD1();
        const { privateKeyPem } = await generateEs256KeyPair();
        const env: EnvRecord = {
            DB: db,
            VOICETT_API_BASE_URL: "https://api.voicett.internal",
            VOICETT_STUDIO_OIDC: {
                getToken: async () => "studio-oidc-jwt",
            },
            STUDIO_DELEGATION_PRIVATE_KEY: privateKeyPem,
            STUDIO_DELEGATION_KEY_ID: "studio-k1",
        };
        mockGetRuntimeEnv.mockReturnValue(env);
        mockRequireAuth.mockResolvedValue({
            user: { id: "u_twitch_only", name: "Streamer", image: null },
        });

        let lastHeaders: Headers | null = null;
        vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
            const url = new URL(String(input));
            lastHeaders = new Headers(init?.headers);
            if (url.pathname === "/v1/studio/workspaces") {
                return new Response(JSON.stringify({ workspaces: [] }), { status: 200 });
            }
            if (url.pathname === "/v1/studio/workspaces/ws_0123456789abcdef/sessions") {
                return new Response(
                    JSON.stringify({
                        session_id: "sess_0123456789abcdef",
                        workspace_id: "ws_0123456789abcdef",
                        label: "OBS #1",
                        show_caption: false,
                        show_credit: false,
                        created_at: 1,
                        rotated_at: 1,
                        last_used_at: 0,
                    }),
                    { status: 201 },
                );
            }
            return new Response("not found", { status: 404 });
        });

        const wsList = await studioWorkspacesGetHandler(
            makeEvent({ url: "https://voicett.liria.me/api/studio/workspaces" }),
        );
        expect(wsList).toEqual({ workspaces: [] });
        expect(lastHeaders!.get("authorization")).toBe("Bearer studio-oidc-jwt");
        expect(lastHeaders!.get("x-voicett-actor-token")?.split(".")).toHaveLength(3);

        // Invalid workspace ID fails with 400 before reaching Go.
        await expect(
            studioSessionsPostHandler(
                makeEvent({
                    url: "https://voicett.liria.me/api/studio/workspaces/discord:123/sessions",
                    method: "POST",
                    headers: { "Content-Type": "application/json" },
                    body: JSON.stringify({ label: "OBS" }),
                    params: { id: "discord:123" },
                }),
            ),
        ).rejects.toMatchObject({ status: 400 });

        // Valid workspace ID creates OBS session cleanly.
        const created = await studioSessionsPostHandler(
            makeEvent({
                url: "https://voicett.liria.me/api/studio/workspaces/ws_0123456789abcdef/sessions",
                method: "POST",
                headers: { "Content-Type": "application/json" },
                body: JSON.stringify({ label: "OBS #1" }),
                params: { id: "ws_0123456789abcdef" },
            }),
        );
        expect(created.session_id).toBe("sess_0123456789abcdef");
    });

    test("/api/internal/changelog/post-publish verifies ES256 Bot Sync JWT, body hash, replay guard, and returns 404 when entry missing", async () => {
        const { db } = openMigratedTestD1();
        const { privateKey, publicKeyPem } = await generateEs256KeyPair();
        const env: EnvRecord = {
            DB: db,
            BOT_SYNC_PUBLIC_KEY: publicKeyPem,
            VOICETT_API_BASE_URL: "https://api.voicett.internal",
            VOICETT_OIDC: { getToken: async () => "oidc-admin-jwt" },
        };
        mockGetRuntimeEnv.mockReturnValue(env);

        const rawBody = JSON.stringify({ entry_id: 999, version: "v1.9.9" });
        const nowSec = Math.floor(Date.now() / 1000);
        const jwt = await signEs256(
            privateKey,
            { alg: "ES256", typ: "JWT" },
            {
                iss: "voicett-bot",
                aud: "voicett-web-sync",
                sub: "changelog-post-publish",
                jti: "jti-unique-post-publish-1",
                iat: nowSec,
                exp: nowSec + 60,
                bh: await sha256HexUtf8(rawBody),
            },
        );

        vi.spyOn(globalThis, "fetch").mockResolvedValue(
            new Response(
                JSON.stringify({
                    timestamp: "2026-12-29T00:00:00Z",
                    status: "published",
                    counts: { draft: 0, published: 0, archived: 0, total: 0 },
                    items: [],
                }),
                { status: 200 },
            ),
        );

        // Valid signed request reaches handler and maps missing published entry to 404.
        await expect(
            internalChangelogPostPublishHandler(
                makeEvent({
                    url: "https://voicett.liria.me/api/internal/changelog/post-publish",
                    method: "POST",
                    headers: {
                        "Content-Type": "application/json",
                        Authorization: `Bearer ${jwt}`,
                    },
                    body: rawBody,
                }),
            ),
        ).rejects.toMatchObject({ status: 404 });

        // Replaying the exact same jti MUST be rejected with 403.
        await expect(
            internalChangelogPostPublishHandler(
                makeEvent({
                    url: "https://voicett.liria.me/api/internal/changelog/post-publish",
                    method: "POST",
                    headers: {
                        "Content-Type": "application/json",
                        Authorization: `Bearer ${jwt}`,
                    },
                    body: rawBody,
                }),
            ),
        ).rejects.toMatchObject({ status: 403 });
    });
});
