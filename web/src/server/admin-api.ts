import { type CloudContext, defineHandler } from "void";
import type { OwnerProfile } from "../types/dashboard";
import type { EnvRecord } from "./env";
import { OwnerForbiddenError, requireOwner } from "./owner";
import { VoicettApiError } from "./voicett-client";

export interface AdminApiContext {
    c: CloudContext;
    env: EnvRecord;
    owner: OwnerProfile;
    refresh: boolean;
}

export interface AdminApiErrorFallback {
    error: string;
    message: string;
}

/**
 * Wraps admin API route handlers with uniform owner verification, `private, no-store` cache
 * headers, `?refresh=1` parsing, and consistent upstream error mapping.
 */
export function defineAdminApiHandler(
    fn: (ctx: AdminApiContext) => Promise<Response>,
    fallbackError?: AdminApiErrorFallback,
) {
    return defineHandler(async (c) => {
        let owner: OwnerProfile;
        try {
            owner = await requireOwner(c);
        } catch (err) {
            if (err instanceof OwnerForbiddenError) {
                return c.json({ error: "forbidden", message: err.message }, 403);
            }
            throw err;
        }

        const env = c.env as unknown as EnvRecord;
        const refreshParam = c.req.query("refresh");
        const refresh = refreshParam === "1" || refreshParam === "true";

        try {
            c.header("Cache-Control", "private, no-store");
            return await fn({ c, env, owner, refresh });
        } catch (err) {
            if (!fallbackError) {
                throw err;
            }
            const status = err instanceof VoicettApiError ? 502 : 500;
            return c.json(
                {
                    error: fallbackError.error,
                    message: fallbackError.message,
                },
                status,
            );
        }
    });
}
