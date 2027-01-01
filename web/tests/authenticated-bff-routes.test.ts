import type { H3Event } from "vite-hub/server";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";

import adminBadgesHandler from "../server/api/admin/badges.get";
import adminBansGetHandler from "../server/api/admin/bans.get";
import adminBansPostHandler from "../server/api/admin/bans.post";
import adminBanDeleteHandler from "../server/api/admin/bans/[id].delete";
import adminFeedbackDeleteHandler from "../server/api/admin/feedback/[id].delete";
import adminFeedbackIssueHandler from "../server/api/admin/feedback/issue.post";
import adminFlagPutHandler from "../server/api/admin/flags/[key].put";
import adminOverviewHandler from "../server/api/admin/overview.get";
import internalChangelogPostPublishHandler from "../server/api/internal/changelog/post-publish.post";
import liveBootstrapGetHandler from "../server/api/live/bootstrap.get";
import liveConsentPostHandler from "../server/api/live/consent.post";
import liveMeGetHandler from "../server/api/live/me.get";
import liveWorkspacesGetHandler from "../server/api/live/workspaces.get";
import liveWorkspaceDeleteHandler from "../server/api/live/workspaces/[id].delete";
import liveWorkspaceBundleGetHandler from "../server/api/live/workspaces/[id]/bundle.get";
import liveSessionsGetHandler from "../server/api/live/workspaces/[id]/sessions.get";
import liveSessionsPostHandler from "../server/api/live/workspaces/[id]/sessions.post";
import liveSessionRotatePostHandler from "../server/api/live/workspaces/[id]/sessions/[sid]/rotate-token.post";
import type { EnvRecord } from "../server/utils/env";
import { resetInternalJwtCachesForTest, sha256HexUtf8 } from "../server/utils/internal-jwt";
import { clearLiveAuthCacheForTest } from "../server/utils/live-delegation";
import { resetOwnerCacheForTest } from "../server/utils/owner";
import { setVerifiedRequestOwner } from "../server/utils/owner-boundary";
import {
    querySecuritySnapshot,
    resetSecuritySnapshotCacheForTest,
    upsertSecurityIncident,
} from "../server/utils/security-store";
import { resetVoicettCacheForTest } from "../server/utils/voicett-client";
import { LEGAL_CONSENT_VERSION } from "../shared/content/legal";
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

describe("Authenticated BFF API route wiring (/api/admin, /api/live, /api/internal)", () => {
    beforeEach(() => {
        resetOwnerCacheForTest();
        resetVoicettCacheForTest();
        resetSecuritySnapshotCacheForTest();
        clearLiveAuthCacheForTest();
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

    test("/api/live/* forwards Live OIDC + ES256 Actor JWT for non-Discord streamer users and validates workspace IDs", async () => {
        const { db } = openMigratedTestD1();
        const { privateKeyPem } = await generateEs256KeyPair();
        const env: EnvRecord = {
            DB: db,
            VOICETT_API_BASE_URL: "https://api.voicett.internal",
            VOICETT_LIVE_OIDC: {
                getToken: async () => "live-oidc-jwt",
            },
            LIVE_DELEGATION_PRIVATE_KEY: privateKeyPem,
            LIVE_DELEGATION_KEY_ID: "live-k1",
        };
        mockGetRuntimeEnv.mockReturnValue(env);
        mockRequireAuth.mockResolvedValue({
            user: { id: "u_twitch_only", name: "Streamer", image: null },
        });

        let lastHeaders: Headers | null = null;
        vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
            const url = new URL(String(input));
            lastHeaders = new Headers(init?.headers);
            if (url.pathname === "/v1/live/workspaces") {
                return new Response(JSON.stringify({ workspaces: [] }), { status: 200 });
            }
            if (
                url.pathname === "/v1/live/workspaces/ws_0123456789abcdef" &&
                (init?.method ?? "GET") === "DELETE"
            ) {
                return new Response(JSON.stringify({ ok: true }), { status: 200 });
            }
            if (
                url.pathname ===
                "/v1/live/workspaces/ws_0123456789abcdef/sessions/sess_0123456789abcdef/rotate-token"
            ) {
                return new Response(
                    JSON.stringify({
                        session_id: "sess_0123456789abcdef",
                        workspace_id: "ws_0123456789abcdef",
                        status: "active",
                        speaker_mode: "fixed",
                        role_voices_json: "{}",
                        caption_enabled: false,
                        credit_badge_enabled: true,
                        updated_at: "2026-12-31T00:00:00Z",
                        obs_token: "fresh_token_after_rotate",
                    }),
                    { status: 200 },
                );
            }
            if (url.pathname === "/v1/live/workspaces/ws_0123456789abcdef/sessions") {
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

        // GET /api/live/me exposes requires_reconsent: true before acceptance.
        const meBefore = await liveMeGetHandler(
            makeEvent({ url: "https://voicett.liria.me/api/live/me" }),
        );
        expect(meBefore.legal_consent.requires_reconsent).toBe(true);
        expect(meBefore.legal_consent.current_version).toBe(LEGAL_CONSENT_VERSION);

        const wsList = await liveWorkspacesGetHandler(
            makeEvent({ url: "https://voicett.liria.me/api/live/workspaces" }),
        );
        expect(wsList).toEqual({ workspaces: [] });
        expect(lastHeaders!.get("authorization")).toBe("Bearer live-oidc-jwt");
        expect(lastHeaders!.get("x-voicett-actor-token")?.split(".")).toHaveLength(3);

        // Mutating POST routes fail closed with 403 legal_reconsent_required before consent.
        await expect(
            liveSessionsPostHandler(
                makeEvent({
                    url: "https://voicett.liria.me/api/live/workspaces/ws_0123456789abcdef/sessions",
                    method: "POST",
                    headers: { "Content-Type": "application/json" },
                    body: JSON.stringify({ label: "OBS #1" }),
                    params: { id: "ws_0123456789abcdef" },
                }),
            ),
        ).rejects.toMatchObject({
            status: 403,
            data: { error: "legal_reconsent_required", current_version: LEGAL_CONSENT_VERSION },
        });

        // Compromised OBS token rotation MUST stay unobstructed even before re-consent.
        const rotatedBeforeConsent = await liveSessionRotatePostHandler(
            makeEvent({
                url: "https://voicett.liria.me/api/live/workspaces/ws_0123456789abcdef/sessions/sess_0123456789abcdef/rotate-token",
                method: "POST",
                params: { id: "ws_0123456789abcdef", sid: "sess_0123456789abcdef" },
            }),
        );
        expect(rotatedBeforeConsent.obs_token).toBe("fresh_token_after_rotate");

        // Opt-out workspace DELETE MUST stay unobstructed even before re-consent.
        const deletedBeforeConsent = await liveWorkspaceDeleteHandler(
            makeEvent({
                url: "https://voicett.liria.me/api/live/workspaces/ws_0123456789abcdef",
                method: "DELETE",
                params: { id: "ws_0123456789abcdef" },
            }),
        );
        expect(deletedBeforeConsent).toEqual({ ok: true });

        // Outdated version sent to POST /api/live/consent rejects with 409 mismatch.
        await expect(
            liveConsentPostHandler(
                makeEvent({
                    url: "https://voicett.liria.me/api/live/consent",
                    method: "POST",
                    headers: { "Content-Type": "application/json" },
                    body: JSON.stringify({ version: "2020-01-01" }),
                }),
            ),
        ).rejects.toMatchObject({
            status: 409,
            data: { error: "consent_version_mismatch", current_version: LEGAL_CONSENT_VERSION },
        });

        // Accepting the current version records consent in D1 and unlocks mutating Live routes.
        const accepted = await liveConsentPostHandler(
            makeEvent({
                url: "https://voicett.liria.me/api/live/consent",
                method: "POST",
                headers: { "Content-Type": "application/json" },
                body: JSON.stringify({ version: LEGAL_CONSENT_VERSION }),
            }),
        );
        expect(accepted.legal_consent.requires_reconsent).toBe(false);
        expect(accepted.legal_consent.accepted_version).toBe(LEGAL_CONSENT_VERSION);

        // Invalid workspace ID fails with 400 before reaching Go.
        await expect(
            liveSessionsPostHandler(
                makeEvent({
                    url: "https://voicett.liria.me/api/live/workspaces/discord:123/sessions",
                    method: "POST",
                    headers: { "Content-Type": "application/json" },
                    body: JSON.stringify({ label: "OBS" }),
                    params: { id: "discord:123" },
                }),
            ),
        ).rejects.toMatchObject({ status: 400 });

        // Valid workspace ID creates OBS session cleanly after consent.
        const created = await liveSessionsPostHandler(
            makeEvent({
                url: "https://voicett.liria.me/api/live/workspaces/ws_0123456789abcdef/sessions",
                method: "POST",
                headers: { "Content-Type": "application/json" },
                body: JSON.stringify({ label: "OBS #1" }),
                params: { id: "ws_0123456789abcdef" },
            }),
        );
        expect(created.session_id).toBe("sess_0123456789abcdef");
    });

    test("/api/live/bootstrap and /bundle aggregate profile, workspaces, and details with strict privacy headers and zero token leakage", async () => {
        const { db } = openMigratedTestD1();
        const { privateKeyPem } = await generateEs256KeyPair();
        const env: EnvRecord = {
            DB: db,
            VOICETT_API_BASE_URL: "https://api.voicett.internal",
            VOICETT_LIVE_OIDC: {
                getToken: async () => "live-oidc-jwt",
            },
            LIVE_DELEGATION_PRIVATE_KEY: privateKeyPem,
            LIVE_DELEGATION_KEY_ID: "live-k1",
            AUTH_TWITCH_CLIENT_ID: "tw_id",
            AUTH_TWITCH_CLIENT_SECRET: "tw_sec",
        };
        mockGetRuntimeEnv.mockReturnValue(env);
        mockRequireAuth.mockResolvedValue({
            user: { id: "u_bootstrap", name: "Streamer", image: null },
        });

        let workspaceRows: Array<Record<string, unknown>> = [];
        let workspacesSuspended = false;
        vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
            const url = new URL(String(input));
            if (url.pathname === "/v1/live/workspaces") {
                if (workspacesSuspended) {
                    return new Response(
                        JSON.stringify({
                            error: "account_suspended",
                            message: "Account suspended.",
                        }),
                        { status: 403 },
                    );
                }
                return new Response(JSON.stringify({ workspaces: workspaceRows }), { status: 200 });
            }
            if (
                url.pathname === "/v1/live/workspaces/ws_0123456789abcdef/sessions" ||
                url.pathname === "/v1/live/workspaces/ws_fedcba9876543210/sessions"
            ) {
                const wsId = url.pathname.split("/")[4]!;
                return new Response(
                    JSON.stringify({
                        sessions: [
                            {
                                session_id:
                                    wsId === "ws_0123456789abcdef"
                                        ? "sess_0123456789abcdef"
                                        : "sess_fedcba9876543210",
                                workspace_id: wsId,
                                status: "idle",
                                speaker_mode: "fixed",
                                role_voices_json: "{}",
                                caption_enabled: false,
                                credit_badge_enabled: false,
                                updated_at: "2026-12-31T00:00:00Z",
                                obs_token: "must_be_stripped_on_read",
                            },
                        ],
                    }),
                    { status: 200 },
                );
            }
            if (
                url.pathname === "/v1/live/workspaces/ws_0123456789abcdef/bindings" ||
                url.pathname === "/v1/live/workspaces/ws_fedcba9876543210/bindings"
            ) {
                const wsId = url.pathname.split("/")[4]!;
                return new Response(
                    JSON.stringify({
                        bindings: [
                            {
                                binding_id: wsId === "ws_0123456789abcdef" ? 1 : 2,
                                workspace_id: wsId,
                                platform: "twitch",
                                external_id: "123456",
                                role: "source",
                                enabled: true,
                                config_json: "{}",
                                has_api_key: false,
                                updated_at: "2026-12-31T00:00:00Z",
                            },
                        ],
                    }),
                    { status: 200 },
                );
            }
            if (
                url.pathname === "/v1/live/workspaces/ws_0123456789abcdef/dict" ||
                url.pathname === "/v1/live/workspaces/ws_fedcba9876543210/dict"
            ) {
                return new Response(JSON.stringify({ entries: [] }), { status: 200 });
            }
            if (
                url.pathname === "/v1/live/workspaces/ws_0123456789abcdef/status" ||
                url.pathname === "/v1/live/workspaces/ws_fedcba9876543210/status"
            ) {
                const wsId = url.pathname.split("/")[4]!;
                return new Response(
                    JSON.stringify({
                        workspace_id: wsId,
                        sessions: [],
                        sources: [],
                    }),
                    { status: 200 },
                );
            }
            return new Response("not found", { status: 404 });
        });

        // 0 workspaces -> empty bundle, strict privacy headers.
        const emptyEvent = makeEvent({ url: "https://voicett.liria.me/api/live/bootstrap" });
        const emptyBootstrap = await liveBootstrapGetHandler(emptyEvent);
        expect(emptyBootstrap.workspaces).toEqual([]);
        expect(emptyBootstrap.active_workspace_id).toBe("");
        expect(emptyBootstrap.bundle).toBeNull();
        expect(emptyBootstrap.profile.providers_enabled).toEqual({ twitch: true, google: false });
        expect(emptyEvent.res.headers.get("cache-control")).toBe("private, no-store");
        expect(emptyEvent.res.headers.get("referrer-policy")).toBe("no-referrer");
        expect(emptyEvent.res.headers.get("x-robots-tag")).toBe("noindex, nofollow");

        // Non-empty workspaces -> returns active workspace bundle and strips any obs_token.
        workspaceRows = [
            {
                workspace_id: "ws_0123456789abcdef",
                name: "メイン配信",
                kind: "stream_channel",
                default_provider: "voicevox",
                default_voice_id: "mei_normal",
                default_style_id: 3,
                speed_scale: 1.15,
                volume_percent: 100,
                max_chars: 60,
                locale: "ja",
                policy_json: "{}",
                updated_at: "2026-12-31T00:00:00Z",
            },
            {
                workspace_id: "ws_fedcba9876543210",
                name: "サブ配信",
                kind: "stream_channel",
                default_provider: "chibi",
                default_voice_id: "mio",
                default_style_id: 3,
                speed_scale: 1.15,
                volume_percent: 100,
                max_chars: 60,
                locale: "ja",
                policy_json: "{}",
                updated_at: "2026-12-30T00:00:00Z",
            },
        ];
        const populatedBootstrap = await liveBootstrapGetHandler(
            makeEvent({ url: "https://voicett.liria.me/api/live/bootstrap" }),
        );
        expect(populatedBootstrap.active_workspace_id).toBe("ws_0123456789abcdef");
        expect(populatedBootstrap.workspaces[0]?.name).toBe("メイン配信");
        expect(populatedBootstrap.bundle?.sessions).toHaveLength(1);
        expect(populatedBootstrap.bundle?.sessions[0]?.obs_token).toBeUndefined();
        expect(populatedBootstrap.bundle?.bindings).toHaveLength(1);

        // ?workspace_id= selects a matching owned workspace and falls back to the first on unknown IDs.
        const selectedSecond = await liveBootstrapGetHandler(
            makeEvent({
                url: "https://voicett.liria.me/api/live/bootstrap?workspace_id=ws_fedcba9876543210",
            }),
        );
        expect(selectedSecond.active_workspace_id).toBe("ws_fedcba9876543210");
        expect(selectedSecond.bundle?.workspace_id).toBe("ws_fedcba9876543210");
        expect(selectedSecond.bundle?.sessions[0]?.obs_token).toBeUndefined();

        const unknownFallback = await liveBootstrapGetHandler(
            makeEvent({
                url: "https://voicett.liria.me/api/live/bootstrap?workspace_id=ws_other_user_000000",
            }),
        );
        expect(unknownFallback.active_workspace_id).toBe("ws_0123456789abcdef");

        // /bundle aggregates the 4 endpoints and validates workspace ID format.
        const bundleRes = await liveWorkspaceBundleGetHandler(
            makeEvent({
                url: "https://voicett.liria.me/api/live/workspaces/ws_0123456789abcdef/bundle",
                params: { id: "ws_0123456789abcdef" },
            }),
        );
        expect(bundleRes.workspace_id).toBe("ws_0123456789abcdef");
        expect(bundleRes.sessions[0]?.obs_token).toBeUndefined();

        // GET /sessions also strips obs_token defensively.
        const sessionsRes = await liveSessionsGetHandler(
            makeEvent({
                url: "https://voicett.liria.me/api/live/workspaces/ws_0123456789abcdef/sessions",
                params: { id: "ws_0123456789abcdef" },
            }),
        );
        expect(sessionsRes.sessions).toHaveLength(1);
        expect(sessionsRes.sessions[0]?.obs_token).toBeUndefined();

        await expect(
            liveWorkspaceBundleGetHandler(
                makeEvent({
                    url: "https://voicett.liria.me/api/live/workspaces/discord:123/bundle",
                    params: { id: "discord:123" },
                }),
            ),
        ).rejects.toMatchObject({ status: 400 });

        // 403 account_suspended from Go propagates cleanly through /api/live/bootstrap.
        workspacesSuspended = true;
        await expect(
            liveBootstrapGetHandler(
                makeEvent({ url: "https://voicett.liria.me/api/live/bootstrap" }),
            ),
        ).rejects.toMatchObject({
            status: 403,
            data: { error: "account_suspended" },
        });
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

    test("/api/admin/bans validates payloads strictly and /api/admin/feedback/[id] deletes Go entry + D1 link", async () => {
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
                "INSERT INTO feedback_issues (feedback_id, repo, issue_number, issue_url, issue_title, created_at) VALUES (?, ?, ?, ?, ?, ?)",
            )
            .run(
                42,
                "liria24/voicett",
                101,
                "https://github.com/liria24/voicett/issues/101",
                "Bug report #42",
                Math.floor(nowMs / 1000),
            );

        const env: EnvRecord = {
            DB: db,
            OWNER_USER_IDS: OWNER_DISCORD_ID,
            VOICETT_API_BASE_URL: "https://api.voicett.internal",
            VOICETT_OIDC: { getToken: async () => "oidc-admin-jwt" },
        };
        mockGetRuntimeEnv.mockReturnValue(env);
        mockRequireAuth.mockResolvedValue({
            user: { id: "u_owner", name: "Owner", discordId: OWNER_DISCORD_ID },
        });

        const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
            const url = new URL(String(input));
            const method = (init?.method ?? "GET").toUpperCase();
            if (url.pathname === "/v1/admin/bans" && method === "GET") {
                return new Response(
                    JSON.stringify({
                        timestamp: "2026-12-31T00:00:00Z",
                        target_type: "all",
                        include_expired: false,
                        total: 0,
                        items: [],
                    }),
                    { status: 200 },
                );
            }
            if (url.pathname === "/v1/admin/bans" && method === "POST") {
                return new Response(
                    JSON.stringify({
                        timestamp: "2026-12-31T00:00:00Z",
                        item: {
                            id: 7,
                            target_type: "discord_user",
                            subject_key: "du_0123456789abcdef",
                            scope: "feedback",
                            reason: "spam",
                            created_by: "Owner",
                            created_at: "2026-12-31T00:00:00Z",
                            expired: false,
                        },
                        disconnected_sessions: 0,
                    }),
                    { status: 201 },
                );
            }
            if (url.pathname === "/v1/admin/bans/7" && method === "DELETE") {
                return new Response(JSON.stringify({ deleted: true, id: 7 }), { status: 200 });
            }
            if (url.pathname === "/v1/admin/feedback/42" && method === "DELETE") {
                return new Response(
                    JSON.stringify({
                        deleted: true,
                        id: 42,
                        counts: { open: 0, resolved: 0, total: 0 },
                    }),
                    { status: 200 },
                );
            }
            return new Response("not found", { status: 404 });
        });

        const makeOwnerEvent = (opts: Parameters<typeof makeEvent>[0]) => {
            const ev = makeEvent(opts);
            setVerifiedRequestOwner(ev, { userId: "u_owner", discordId: OWNER_DISCORD_ID });
            return ev;
        };

        // GET /api/admin/bans returns a 200 JSON Response with ETag.
        const listedRes = await adminBansGetHandler(
            makeOwnerEvent({ url: "https://voicett.liria.me/api/admin/bans" }),
        );
        if (!(listedRes instanceof Response)) {
            throw new Error("Expected Response with ETag from GET /api/admin/bans");
        }
        expect(listedRes.status).toBe(200);
        expect(listedRes.headers.get("etag")).toBeTruthy();
        const listed = await listedRes.json<{ total: number }>();
        expect(listed.total).toBe(0);

        // POST /api/admin/bans rejects bad subject_key prefix, >300-char reason, and duration_seconds=0 before reaching Go.
        await expect(
            adminBansPostHandler(
                makeOwnerEvent({
                    url: "https://voicett.liria.me/api/admin/bans",
                    method: "POST",
                    headers: { "Content-Type": "application/json" },
                    body: JSON.stringify({
                        target_type: "discord_user",
                        subject_key: "dg_0123456789abcdef",
                    }),
                }),
            ),
        ).rejects.toMatchObject({ status: 400, data: { error: "invalid_subject_key" } });

        await expect(
            adminBansPostHandler(
                makeOwnerEvent({
                    url: "https://voicett.liria.me/api/admin/bans",
                    method: "POST",
                    headers: { "Content-Type": "application/json" },
                    body: JSON.stringify({
                        target_type: "discord_user",
                        subject_key: "du_0123456789abcdef",
                        reason: "a".repeat(301),
                    }),
                }),
            ),
        ).rejects.toMatchObject({ status: 400, data: { error: "invalid_reason" } });

        await expect(
            adminBansPostHandler(
                makeOwnerEvent({
                    url: "https://voicett.liria.me/api/admin/bans",
                    method: "POST",
                    headers: { "Content-Type": "application/json" },
                    body: JSON.stringify({
                        target_type: "discord_user",
                        subject_key: "du_0123456789abcdef",
                        duration_seconds: 0,
                    }),
                }),
            ),
        ).rejects.toMatchObject({ status: 400, data: { error: "invalid_duration" } });

        // Valid POST and DELETE /api/admin/bans/[id] succeed.
        const pending: Promise<unknown>[] = [];
        const created = await adminBansPostHandler(
            makeOwnerEvent({
                url: "https://voicett.liria.me/api/admin/bans",
                method: "POST",
                headers: { "Content-Type": "application/json" },
                body: JSON.stringify({
                    target_type: "discord_user",
                    subject_key: "du_0123456789abcdef",
                    scope: "feedback",
                    reason: "spam",
                    duration_seconds: 86_400,
                }),
                pendingWaitUntil: pending,
            }),
        );
        expect(created).toMatchObject({ item: { id: 7 } });

        const unbanned = await adminBanDeleteHandler(
            makeOwnerEvent({
                url: "https://voicett.liria.me/api/admin/bans/7",
                method: "DELETE",
                params: { id: "7" },
                pendingWaitUntil: pending,
            }),
        );
        expect(unbanned).toMatchObject({ deleted: true });

        // DELETE /api/admin/feedback/42 removes Go feedback AND cleans up D1 feedback_issues row.
        const deletedFb = await adminFeedbackDeleteHandler(
            makeOwnerEvent({
                url: "https://voicett.liria.me/api/admin/feedback/42",
                method: "DELETE",
                params: { id: "42" },
                pendingWaitUntil: pending,
            }),
        );
        expect(deletedFb).toMatchObject({ deleted: true });
        await Promise.all(pending);

        const remainingLinks = sqlite
            .prepare("SELECT COUNT(*) AS cnt FROM feedback_issues WHERE feedback_id = 42")
            .get() as { cnt: number };
        expect(remainingLinks.cnt).toBe(0);
        expect(fetchSpy).toHaveBeenCalled();
    });
});
