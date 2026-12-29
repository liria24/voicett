import { defineHandler } from "vite-hub/server";

import {
    extractCloudflareAccessJwt,
    isPreviewRequest,
    resolvePreviewAccessConfig,
    verifyCloudflareAccessJwt,
} from "../utils/preview-access";
import { getRuntimeEnv } from "../utils/runtime-env";
import { extractPathnameFast, normalizeProbePathname } from "../utils/security/request";

const PREVIEW_DENY_HEADERS = {
    "Content-Type": "text/plain; charset=utf-8",
    "Cache-Control": "private, no-store",
    "CDN-Cache-Control": "no-store",
    "X-Robots-Tag": "noindex, nofollow, noarchive",
    "X-Content-Type-Options": "nosniff",
    "Referrer-Policy": "no-referrer",
} as const;

function isBlockedInPreview(pathname: string): boolean {
    const normalized = normalizeProbePathname(pathname).toLowerCase();
    return (
        normalized === "/mcp" ||
        normalized.startsWith("/mcp/") ||
        normalized === "/invite" ||
        normalized.startsWith("/invite/") ||
        normalized === "/overlay" ||
        normalized.startsWith("/overlay/") ||
        normalized === "/studio" ||
        normalized.startsWith("/studio/") ||
        normalized === "/api/studio" ||
        normalized.startsWith("/api/studio/") ||
        normalized === "/oauth" ||
        normalized.startsWith("/oauth/") ||
        normalized.startsWith("/api/auth/oauth2/") ||
        normalized.startsWith("/api/invite/") ||
        normalized.startsWith("/api/internal/") ||
        normalized === "/.well-known/oauth-authorization-server" ||
        normalized.startsWith("/.well-known/oauth-authorization-server/") ||
        normalized === "/.well-known/openid-configuration" ||
        normalized.startsWith("/.well-known/openid-configuration/") ||
        normalized === "/.well-known/oauth-protected-resource" ||
        normalized.startsWith("/.well-known/oauth-protected-resource/")
    );
}

/**
 * Defense-in-depth fail-closed guard for Cloudflare Workers Preview environments.
 * Runs before every route when `VOICETT_ENV=preview` or served on a `*.workers.dev` host:
 * 1. Always strips search indexing and public edge caching.
 * 2. Blocks OAuth/MCP/Invite/Overlay surfaces that must never operate on preview deployments.
 * 3. Cryptographically verifies the Cloudflare Access RS256 JWT (`Cf-Access-Jwt-Assertion` or
 *    `CF_Authorization`) so previews remain locked down even if an edge Access policy were ever
 *    misconfigured or temporarily removed.
 */
export default defineHandler(async (event) => {
    const env = getRuntimeEnv(event);
    if (!isPreviewRequest(env, event.req.url)) {
        return;
    }

    event.res.headers.set("X-Robots-Tag", "noindex, nofollow, noarchive");
    event.res.headers.set("Cache-Control", "private, no-store");
    event.res.headers.set("CDN-Cache-Control", "no-store");
    event.res.headers.set("Referrer-Policy", "no-referrer");

    const pathname = extractPathnameFast(event.req.url);
    if (isBlockedInPreview(pathname)) {
        return new Response("Forbidden in preview environment", {
            status: 403,
            headers: PREVIEW_DENY_HEADERS,
        });
    }

    const accessConfig = resolvePreviewAccessConfig(env);
    if (!accessConfig) {
        return new Response("Preview access protection is not configured", {
            status: 403,
            headers: PREVIEW_DENY_HEADERS,
        });
    }

    const jwt = extractCloudflareAccessJwt(event.req.headers);
    if (!jwt) {
        return new Response("Cloudflare Access authentication required", {
            status: 403,
            headers: PREVIEW_DENY_HEADERS,
        });
    }

    const verified = await verifyCloudflareAccessJwt(jwt, accessConfig);
    if (!verified.ok) {
        return new Response("Forbidden", {
            status: 403,
            headers: PREVIEW_DENY_HEADERS,
        });
    }

    event.res.headers.set("X-Voicett-Preview", "1");
    return;
});
