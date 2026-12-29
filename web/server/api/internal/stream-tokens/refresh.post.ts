import { defineHandler, HTTPError } from "vite-hub/server";

import { resolveAppDatabase } from "../../../utils/d1";
import { requireBotSyncBoundRequest } from "../../../utils/internal-jwt";
import {
    isStreamOAuthProvider,
    refreshStreamOAuthToken,
    StreamTokenError,
} from "../../../utils/stream-tokens";

/**
 * Internal endpoint called by the Go voicett backend prior to Twitch EventSub WS connect
 * or YouTube LiveChat polling to fetch/refresh a fresh broadcaster access token via D1 CAS (H4).
 * Authenticated via Go's short-lived ES256 JWT (`sub = "stream-token-refresh"`, max 60s TTL)
 * bound to SHA-256 of the raw request body (`bh`) with cross-isolate D1 `jti` replay protection (H-2).
 */
export default defineHandler(async (event) => {
    event.res.headers.set("Cache-Control", "private, no-store");
    event.res.headers.set("Referrer-Policy", "no-referrer");

    const { env, body } = await requireBotSyncBoundRequest(event, "stream-token-refresh", {
        maxTtlSec: 60,
    });
    if (!isStreamOAuthProvider(body.provider)) {
        throw new HTTPError({
            status: 400,
            message: 'provider must be "twitch" or "google".',
        });
    }

    const accountId =
        typeof body.account_id === "string" && body.account_id.trim().length > 0
            ? body.account_id.trim()
            : undefined;
    const providerAccountId =
        typeof body.provider_account_id === "string" && body.provider_account_id.trim().length > 0
            ? body.provider_account_id.trim()
            : undefined;
    if (body.provider !== "google" && !accountId && !providerAccountId) {
        throw new HTTPError({
            status: 400,
            message: "account_id or provider_account_id is required.",
        });
    }
    const expectedUserId =
        typeof body.expected_user_id === "string" ? body.expected_user_id.trim() : "";
    if (!expectedUserId) {
        throw new HTTPError({
            status: 400,
            message: "expected_user_id is required.",
        });
    }
    const force = body.force === true;

    const db = resolveAppDatabase(env);
    if (!db) {
        throw new HTTPError({ status: 503, message: "Database binding is not available." });
    }

    try {
        const result = await refreshStreamOAuthToken(
            env,
            db,
            {
                provider: body.provider,
                accountId,
                providerAccountId,
                expectedUserId,
                force,
            },
            { event },
        );
        return {
            account_id: result.accountId,
            provider: result.provider,
            provider_account_id: result.providerAccountId,
            access_token: result.accessToken,
            expires_at: result.expiresAt,
            scopes: result.scopes,
            token_version: result.tokenVersion,
            refreshed: result.refreshed,
        };
    } catch (err) {
        if (err instanceof StreamTokenError) {
            throw new HTTPError({
                status: err.status,
                message: err.message,
                data: { error: err.code, message: err.message },
            });
        }
        throw err;
    }
});
