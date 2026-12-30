import { requireAuth } from "vite-hub/auth/server";
import { defineHandler, HTTPError } from "vite-hub/server";
import type { H3Event } from "vite-hub/server";

import type { OwnerProfile } from "../../shared/types/dashboard";
import { isRecord } from "./env";
import type { EnvRecord } from "./env";
import { getVerifiedRequestOwner, verifyAuthoritativeBotOwner } from "./owner-boundary";
import { createWaitUntil, getRuntimeEnv, scheduleWaitUntil } from "./runtime-env";
import { recordSecurityEvent, scheduleSecurityIncident } from "./security-store";
import {
    AUTH_401_BURST_THRESHOLD,
    classifyAuth401BurstSeverity,
    extractPathnameFast,
    extractRequestNetworkInfo,
    securityBurstTracker,
    shouldSampleBurstIncident,
} from "./security/request";
import { VoicettApiError } from "./voicett-client";

const ADMIN_401_WINDOW_MS = 5 * 60_000;
const POSITIVE_INT_STRING_RE = /^[1-9]\d*$/;

/**
 * Constructs a standardized JSON `HTTPError` with matching top-level and `data` error fields.
 */
export function createAdminHttpError(
    status: number,
    error: string,
    message: string,
    extra?: Record<string, unknown>,
): HTTPError {
    return new HTTPError({
        status,
        message,
        data: {
            error,
            message,
            ...extra,
        },
    });
}

/**
 * Strictly parses a positive safe integer from a JSON number or canonical base-10 numeric string.
 * Rejects booleans (`true`), arrays (`[1]`), floats (`1.9`), leading zeros (`"01"`), and `<= 0`.
 */
export function parsePositiveSafeInt(raw: unknown): number | null {
    if (typeof raw === "number") {
        return Number.isSafeInteger(raw) && raw > 0 ? raw : null;
    }
    if (typeof raw === "string") {
        const trimmed = raw.trim();
        if (!POSITIVE_INT_STRING_RE.test(trimmed)) {
            return null;
        }
        const parsed = Number(trimmed);
        return Number.isSafeInteger(parsed) && parsed > 0 ? parsed : null;
    }
    return null;
}

/**
 * Parses a positive safe integer or throws a standardized HTTP 400 `HTTPError`.
 */
export function requirePositiveSafeInt(raw: unknown, errorCode: string, message: string): number {
    const id = parsePositiveSafeInt(raw);
    if (id === null) {
        throw createAdminHttpError(400, errorCode, message);
    }
    return id;
}

export interface AdminApiContext {
    event: H3Event;
    env: EnvRecord;
    owner: OwnerProfile;
    refresh: boolean;
    query: URLSearchParams;
    waitUntil: (promise: Promise<unknown>) => void;
}

export interface AdminApiErrorFallback {
    error: string;
    message: string;
}

/**
 * Shared JSON object body parser for mutation admin API endpoints.
 */
export async function readJsonObjectBody(event: H3Event): Promise<Record<string, unknown>> {
    let body: unknown;
    try {
        body = await event.req.json();
    } catch {
        throw createAdminHttpError(400, "invalid_json", "Request body must be valid JSON.");
    }
    if (!isRecord(body)) {
        throw createAdminHttpError(400, "invalid_body", "Expected JSON object.");
    }
    return body;
}

/**
 * Fast synchronous weak ETag generator (dual FNV-1a 32-bit) for JSON payloads so polling
 * endpoints can return 0-byte 304 Not Modified without async SubtleCrypto overhead.
 */
function computeWeakJsonEtag(serialized: string): string {
    let h1 = 0x811c9dc5;
    let h2 = 0x9e3779b9;
    for (let i = 0; i < serialized.length; i++) {
        const ch = serialized.charCodeAt(i);
        h1 ^= ch;
        h1 = Math.imul(h1, 0x01000193);
        h2 ^= ch + (i & 0xff);
        h2 = Math.imul(h2, 0x85ebca6b);
    }
    return `W/"${serialized.length.toString(36)}-${(h1 >>> 0).toString(36)}${(h2 >>> 0).toString(36)}"`;
}

function etagMatchesHeader(ifNoneMatch: string | null, etag: string): boolean {
    if (!ifNoneMatch) {
        return false;
    }
    const normalizedTarget = etag.replace(/^W\//, "");
    for (const part of ifNoneMatch.split(",")) {
        const candidate = part.trim();
        if (
            candidate === "*" ||
            candidate === etag ||
            candidate.replace(/^W\//, "") === normalizedTarget
        ) {
            return true;
        }
    }
    return false;
}

/**
 * Wraps admin API route handlers with uniform session + Discord bot owner verification,
 * lazy security telemetry (zero extra work on valid GETs), `private, no-cache` + weak `ETag`
 * (304 on GET) or `private, no-store` (mutations), `?refresh=1` parsing, and error mapping.
 */
export function defineAdminApiHandler<T>(
    fn: (ctx: AdminApiContext) => Promise<T>,
    fallbackError?: AdminApiErrorFallback,
) {
    return defineHandler(async (event) => {
        const env = getRuntimeEnv(event);

        let user: Awaited<ReturnType<typeof requireAuth>>["user"];
        try {
            const auth = await requireAuth(event);
            user = auth.user;
        } catch (authErr) {
            const net = extractRequestNetworkInfo(event);
            const ipKey = net.ipAddress ?? "unknown";
            const hits = securityBurstTracker.record(`admin_401:${ipKey}`, ADMIN_401_WINDOW_MS);
            if (shouldSampleBurstIncident(hits, AUTH_401_BURST_THRESHOLD)) {
                const severity = classifyAuth401BurstSeverity(hits);
                scheduleSecurityIncident(
                    event,
                    env,
                    {
                        fingerprint: `admin_api:401_burst:${ipKey}`,
                        category: "unauthorized_access",
                        severity,
                        title: `Unauthenticated /api/admin scan burst (${ipKey})`,
                        description: `Detected ${hits} unauthenticated requests to admin API endpoints from ${ipKey} within 5 minutes.`,
                        evidence: {
                            ip: net.ipAddress,
                            country: net.country,
                            asn: net.asn,
                            path: net.path,
                            user_agent: net.userAgent,
                            hits_5m: hits,
                        },
                    },
                    {
                        source: "admin_api",
                        eventType: "admin_unauthenticated_burst",
                        net,
                        summary: `Blocked ${hits} unauthenticated admin API requests from ${ipKey}`,
                    },
                );
            }
            throw authErr;
        }

        const waitUntil = createWaitUntil(event);
        const preverified = getVerifiedRequestOwner(event);
        const verified =
            preverified && preverified.userId === user.id && preverified.discordId
                ? { ok: true, discordId: preverified.discordId }
                : await verifyAuthoritativeBotOwner(env, user, { waitUntil });
        const discordId = verified.discordId;
        if (!verified.ok) {
            const net = extractRequestNetworkInfo(event);
            scheduleSecurityIncident(
                event,
                env,
                {
                    fingerprint: `admin_api:forbidden:${discordId || user.id}`,
                    category: "unauthorized_access",
                    severity: "high",
                    title: `Forbidden admin API access attempt (${discordId || user.id})`,
                    description: `Authenticated non-owner user attempted to access ${net.path ?? "/api/admin/*"} (${verified.reason ?? "forbidden"}).`,
                    evidence: {
                        user_id: user.id,
                        discord_id: discordId || undefined,
                        reason: verified.reason,
                        ip: net.ipAddress,
                        country: net.country,
                        path: net.path,
                    },
                },
                {
                    source: "admin_api",
                    eventType: "admin_forbidden",
                    actorId: discordId || user.id,
                    net,
                    summary: `Rejected non-owner access to ${net.path ?? "/api/admin/*"}`,
                },
            );
            throw createAdminHttpError(
                403,
                "forbidden",
                "This account does not have bot owner access.",
            );
        }

        const owner: OwnerProfile = {
            id: user.id,
            discordId,
            name: user.name,
            image: user.image ?? null,
        };

        const query = new URL(event.req.url).searchParams;
        const refreshParam = query.get("refresh");
        const refresh = refreshParam === "1" || refreshParam === "true";
        const isGet = event.req.method === "GET" || event.req.method === "HEAD";

        event.res.headers.set("Cache-Control", isGet ? "private, no-cache" : "private, no-store");

        try {
            const payload = await fn({ event, env, owner, refresh, query, waitUntil });
            if (!isGet) {
                const pathname = extractPathnameFast(event.req.url);
                if (pathname && !pathname.startsWith("/api/admin/security/")) {
                    const net = extractRequestNetworkInfo(event);
                    scheduleWaitUntil(
                        event,
                        recordSecurityEvent(env, {
                            source: "admin_api",
                            eventType: "admin_mutation",
                            severity: "info",
                            actorId: owner.discordId,
                            ipAddress: net.ipAddress,
                            country: net.country,
                            asn: net.asn,
                            userAgent: net.userAgent,
                            path: pathname,
                            summary: `${event.req.method} ${pathname} by owner ${owner.discordId}`,
                        }),
                    );
                }
            }
            if (!isGet || payload instanceof Response || payload === undefined) {
                return payload;
            }
            const serialized = JSON.stringify(payload);
            const etag = computeWeakJsonEtag(serialized);
            const headers = new Headers(event.res.headers);
            headers.set("Cache-Control", headers.get("Cache-Control") || "private, no-cache");
            headers.set("ETag", etag);
            if (!refresh && etagMatchesHeader(event.req.headers.get("if-none-match"), etag)) {
                headers.delete("Content-Type");
                headers.delete("Content-Length");
                return new Response(null, {
                    status: 304,
                    headers,
                });
            }
            headers.set("Content-Type", "application/json; charset=utf-8");
            return new Response(serialized, {
                status: 200,
                headers,
            });
        } catch (err) {
            if (err instanceof HTTPError) {
                throw err;
            }
            if (!fallbackError) {
                throw err;
            }
            const status = err instanceof VoicettApiError ? 502 : 500;
            throw createAdminHttpError(status, fallbackError.error, fallbackError.message);
        }
    });
}
