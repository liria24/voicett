import { requireAuth } from "vite-hub/auth/server";
import { defineHandler, HTTPError, type H3Event } from "vite-hub/server";
import type { OwnerProfile } from "../../shared/types/dashboard";
import type { EnvRecord } from "./env";
import { isBotOwner } from "./owner";
import { getRuntimeEnv } from "./runtime-env";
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
 * Wraps admin API route handlers with uniform session + Discord bot owner verification,
 * `private, no-store` cache headers, `?refresh=1` parsing, and consistent upstream error mapping.
 */
export function defineAdminApiHandler<T>(
    fn: (ctx: AdminApiContext) => Promise<T>,
    fallbackError?: AdminApiErrorFallback,
) {
    return defineHandler(async (event) => {
        const { user } = await requireAuth(event);
        const env = getRuntimeEnv(event);
        const discordId = readUserDiscordId(user as Record<string, unknown>);
        if (!discordId || !(await isBotOwner(env, discordId))) {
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

        event.res.headers.set("Cache-Control", "private, no-store");

        try {
            return await fn({ event, env, owner, refresh, query });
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
