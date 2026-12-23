import { requireAuth } from "vite-hub/auth/server";
import { defineHandler, HTTPError, type H3Event } from "vite-hub/server";
import type { OwnerProfile } from "../../shared/types/dashboard";
import type { EnvRecord } from "./env";
import { isBotOwner } from "./owner";
import { getRuntimeEnv, scheduleWaitUntil } from "./runtime-env";
import { VoicettApiError } from "./voicett-client";

export interface AdminApiContext {
    event: H3Event;
    env: EnvRecord;
    owner: OwnerProfile;
    refresh: boolean;
    query: URLSearchParams;
}

export interface AdminApiErrorFallback {
    error: string;
    message: string;
}

function readUserDiscordId(user: Record<string, unknown>): string {
    const raw = user.discordId;
    if (typeof raw === "string" && raw.trim().length > 0) {
        return raw.trim();
    }
    // Fallback: extract snowflake prefix from synthetic `<id>@users.discord.invalid` email.
    const email = typeof user.email === "string" ? user.email : "";
    const match = /^(\d{17,22})@users\.discord\.invalid$/i.exec(email);
    return match?.[1] ?? "";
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
        if (candidate === "*" || candidate === etag || candidate.replace(/^W\//, "") === normalizedTarget) {
            return true;
        }
    }
    return false;
}

/**
 * Wraps admin API route handlers with uniform session + Discord bot owner verification,
 * `private, no-cache` + weak `ETag` (304 on GET) or `private, no-store` (mutations),
 * `?refresh=1` parsing, and consistent upstream error mapping.
 */
export function defineAdminApiHandler<T>(
    fn: (ctx: AdminApiContext) => Promise<T>,
    fallbackError?: AdminApiErrorFallback,
) {
    return defineHandler(async (event) => {
        const { user } = await requireAuth(event);
        const env = getRuntimeEnv(event);
        const discordId = readUserDiscordId(user as Record<string, unknown>);
        if (
            !discordId ||
            !(await isBotOwner(env, discordId, {
                waitUntil: (promise) => scheduleWaitUntil(event, promise),
            }))
        ) {
            throw new HTTPError({
                status: 403,
                message: "This account does not have bot owner access.",
                data: {
                    error: "forbidden",
                    message: "This account does not have bot owner access.",
                },
            });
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
            const payload = await fn({ event, env, owner, refresh, query });
            if (!isGet || payload instanceof Response || payload === undefined) {
                return payload;
            }
            const serialized = JSON.stringify(payload);
            const etag = computeWeakJsonEtag(serialized);
            event.res.headers.set("ETag", etag);
            if (!refresh && etagMatchesHeader(event.req.headers.get("if-none-match"), etag)) {
                return new Response(null, {
                    status: 304,
                    headers: {
                        "Cache-Control": "private, no-cache",
                        ETag: etag,
                    },
                });
            }
            return new Response(serialized, {
                status: 200,
                headers: {
                    "Content-Type": "application/json; charset=utf-8",
                    "Cache-Control": "private, no-cache",
                    ETag: etag,
                },
            });
        } catch (err) {
            if (err instanceof HTTPError) {
                throw err;
            }
            if (!fallbackError) {
                throw err;
            }
            const status = err instanceof VoicettApiError ? 502 : 500;
            throw new HTTPError({
                status,
                message: fallbackError.message,
                data: {
                    error: fallbackError.error,
                    message: fallbackError.message,
                },
            });
        }
    });
}
