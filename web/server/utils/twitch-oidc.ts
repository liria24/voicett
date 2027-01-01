export const TWITCH_ID_TOKEN_CLAIMS_JSON = JSON.stringify({
    id_token: {
        preferred_username: null,
        picture: null,
    },
});

const TWITCH_OAUTH_INIT_PATHS = new Set(["/sign-in/social", "/link-social"]);

/**
 * Builds a patched request body overriding Better Auth's Twitch OIDC `claims` authorization
 * parameter via `additionalParams.claims`, or returns `null` when the request is untouched.
 *
 * Better Auth 1.7.x unconditionally merges `email` and `email_verified` into `claims.id_token`
 * inside `createAuthorizationURL` whenever `claims` is configured. Because voicett intentionally
 * omits `user:read:email` (privacy boundary M-2), Twitch rejects that request with
 * `insufficient_scope`. Injecting `additionalParams.claims` overwrites the query parameter after
 * `claims` is built so Twitch only returns `preferred_username` and `picture`.
 */
export function buildTwitchOidcClaimsBodyOverride(
    path: string,
    body: unknown,
): Record<string, unknown> | null {
    if (!TWITCH_OAUTH_INIT_PATHS.has(path) || !body || typeof body !== "object") {
        return null;
    }
    const record = body as Record<string, unknown>;
    const provider =
        typeof record.provider === "string" ? record.provider.trim().toLowerCase() : "";
    if (provider !== "twitch") {
        return null;
    }
    const existingAdditional =
        record.additionalParams &&
        typeof record.additionalParams === "object" &&
        !Array.isArray(record.additionalParams)
            ? (record.additionalParams as Record<string, unknown>)
            : {};

    return {
        ...record,
        additionalParams: {
            ...existingAdditional,
            claims: TWITCH_ID_TOKEN_CLAIMS_JSON,
        },
    };
}
