import type { CloudContext } from "void";
import { defer } from "void";
import type { OwnerProfile } from "../types/dashboard";
import type { EnvRecord } from "./env";
import { OwnerForbiddenError, requireOwner } from "./owner";
import { acquireVoicettAuthToken } from "./voicett-client";

export type AdminPageAuthResult =
    | { ok: true; owner: OwnerProfile; env: EnvRecord }
    | { ok: false; response: Response };

/**
 * Verifies owner authentication for admin pages, redirects unauthenticated/non-owner users,
 * and populates Void's `shared.owner` so the persistent `pages/admin/layout.vue` sidebar renders
 * without remounting across tab transitions.
 */
export async function requireAdminPageOwner(c: CloudContext): Promise<AdminPageAuthResult> {
    try {
        const owner = await requireOwner(c, { throwRedirect: "/login" });
        c.set("shared", { owner });
        return {
            ok: true,
            owner,
            env: c.env as unknown as EnvRecord,
        };
    } catch (err) {
        if (err instanceof OwnerForbiddenError) {
            return {
                ok: false,
                response: c.redirect("/login?error=forbidden"),
            };
        }
        throw err;
    }
}

/**
 * Shares a single OIDC token mint across all deferred Voicett calls on a page load.
 * If minting fails, propagates the failure cleanly instead of re-triggering mint storms.
 */
export function createVoicettDefer(env: EnvRecord) {
    const tokenResultPromise: Promise<{ token: string } | { error: unknown }> =
        acquireVoicettAuthToken(env).then(
            (token) => ({ token }),
            (error: unknown) => ({ error }),
        );

    return {
        deferStrict<T>(fn: (token: string) => Promise<T>, onError: (error: unknown) => T) {
            return defer(async () => {
                const tokenResult = await tokenResultPromise;
                if ("error" in tokenResult) {
                    return onError(tokenResult.error);
                }
                return fn(tokenResult.token);
            });
        },
        deferNullable<T>(fn: (token: string) => Promise<T>) {
            return defer(async () => {
                const tokenResult = await tokenResultPromise;
                if ("error" in tokenResult) {
                    return null;
                }
                return fn(tokenResult.token).catch(() => null);
            });
        },
    };
}
