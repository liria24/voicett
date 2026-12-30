import { useAuth } from "vite-hub/auth/server";
import { defineHandler } from "vite-hub/server";

import { resolveRawD1Binding } from "../utils/d1";
import {
    classifyOwnerOnlyRoute,
    evaluateOwnerBoundaryRequest,
    lookupLiveD1SessionUser,
    setVerifiedRequestOwner,
    verifySignedSessionCookieToken,
} from "../utils/owner-boundary";
import { createWaitUntil, getRuntimeEnv } from "../utils/runtime-env";
import { scheduleSecurityIncident } from "../utils/security-store";
import { extractPathnameFast, extractRequestNetworkInfo } from "../utils/security/request";

const BOUNDARY_DENY_HEADERS = {
    "Cache-Control": "private, no-store",
    "CDN-Cache-Control": "no-store",
    "X-Robots-Tag": "noindex, nofollow",
    "Referrer-Policy": "no-referrer",
    "X-Content-Type-Options": "nosniff",
} as const;

const SESSION_COOKIE_HINTS = ["better-auth.session_token", "__Secure-better-auth.session_token"];

function hasBetterAuthSessionCookie(cookieHeader: string | null): boolean {
    if (!cookieHeader) {
        return false;
    }
    return cookieHeader.includes("session_token=");
}

/**
 * Layer-1 fail-closed Bot Owner security boundary middleware (C3).
 * Reads and verifies the signed Better Auth session cookie directly against live D1
 * (without triggering Better Auth's mutating policy hook), ensuring non-owner Studio sessions
 * receive a deterministic `403` + security incident across `/admin/**`, `/api/admin/**`,
 * `/mcp/**`, `/oauth/**`, and `/api/auth/oauth2/**` without deleting their Studio session (M-4).
 */
export default defineHandler(async (event) => {
    const pathname = extractPathnameFast(event.req.url);
    const routeKind = classifyOwnerOnlyRoute(pathname);
    if (!routeKind) {
        return;
    }

    const env = getRuntimeEnv(event);
    const cookieHeader = event.req.headers.get("cookie");
    let sessionUser: Record<string, unknown> | null = null;
    let liveDiscordId: string | null | undefined;
    let sessionLookupFailed = false;

    if (hasBetterAuthSessionCookie(cookieHeader)) {
        try {
            const auth = useAuth(event);
            const ctx = await auth.$context;
            const cookieNames = Array.from(
                new Set([ctx.authCookies.sessionToken.name, ...SESSION_COOKIE_HINTS]),
            );
            const verifiedToken = await verifySignedSessionCookieToken(
                cookieHeader,
                cookieNames,
                ctx.secret,
            );
            if (verifiedToken) {
                const d1 = resolveRawD1Binding(env);
                if (!d1) {
                    sessionLookupFailed = true;
                } else {
                    const liveUser = await lookupLiveD1SessionUser(d1, verifiedToken);
                    if (liveUser) {
                        sessionUser = {
                            id: liveUser.id,
                            discordId: liveUser.discordId ?? undefined,
                        };
                        liveDiscordId = liveUser.discordId;
                    }
                }
            }
        } catch {
            sessionLookupFailed = true;
        }
    }

    const decision = await evaluateOwnerBoundaryRequest({
        pathname,
        env,
        sessionUser,
        liveDiscordId,
        sessionLookupFailed,
        forceRefresh: routeKind === "oauth_api" || routeKind === "oauth_page",
        waitUntil: createWaitUntil(event),
    });

    if (decision.action === "allow") {
        if (decision.verifiedOwner) {
            setVerifiedRequestOwner(event, decision.verifiedOwner);
        }
        return;
    }

    const net = extractRequestNetworkInfo(event);
    const userId = typeof sessionUser?.id === "string" ? sessionUser.id : undefined;
    const actorId = decision.discordId || userId || net.ipAddress || "anonymous";
    if (decision.status === 403) {
        scheduleSecurityIncident(
            event,
            env,
            {
                fingerprint: `owner_boundary:403:${decision.routeKind}:${actorId}`,
                category: "unauthorized_access",
                severity: "high",
                title: `Non-owner blocked at owner boundary (${decision.routeKind})`,
                description: `Blocked non-owner access to ${pathname} (${decision.reason}).`,
                evidence: {
                    route_kind: decision.routeKind,
                    reason: decision.reason,
                    user_id: userId,
                    discord_id: decision.discordId || undefined,
                    path: pathname,
                    ip: net.ipAddress,
                    country: net.country,
                },
            },
            {
                source: "auth",
                eventType: "owner_boundary_denied",
                actorId,
                net,
                path: pathname,
                summary: `Rejected non-owner request to ${pathname} (${decision.reason})`,
            },
        );
    }

    const isApi = routeKind === "admin_api" || routeKind === "mcp" || routeKind === "oauth_api";
    if (isApi) {
        return Response.json(
            {
                error: decision.status === 401 ? "unauthorized" : "forbidden",
                message:
                    decision.status === 401
                        ? "Authentication is required."
                        : "Only voicett bot owners can access this resource.",
            },
            {
                status: decision.status,
                headers: BOUNDARY_DENY_HEADERS,
            },
        );
    }

    return new Response("Forbidden: bot owner access required.", {
        status: decision.status,
        headers: {
            ...BOUNDARY_DENY_HEADERS,
            "Content-Type": "text/plain; charset=utf-8",
        },
    });
});
