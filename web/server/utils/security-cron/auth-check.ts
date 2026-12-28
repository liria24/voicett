import { and, eq } from "drizzle-orm";

import type { SecurityIncidentSeverity } from "../../../shared/types/security";
import { securityKnownOrigins } from "../../databases/default";
import { executeD1QueryBatch } from "../d1";
import type { D1DatabaseLike, VoicettDatabase } from "../d1";
import { knownOriginBatchKey, observeKnownOriginsBatch } from "../security-store";
import type {
    BatchOriginObservationInput,
    ObservedKnownOriginResult,
    SecurityMonitorStateRow,
} from "../security-store";
import type { TriggerFn } from "./types";

const RATE_LIMIT_SPIKE_THRESHOLD = 20;
const RATE_LIMIT_HIGH_THRESHOLD = 50;
const RATE_LIMIT_GET_SESSION_TRUSTED_MEDIUM = 100;
const RATE_LIMIT_GET_SESSION_TRUSTED_HIGH = 300;
const RATE_LIMIT_GET_SESSION_UNTRUSTED_MEDIUM = 40;
const RATE_LIMIT_GET_SESSION_UNTRUSTED_HIGH = 100;
const RATE_LIMIT_SCAN_WINDOW_MS = 65_000;
const RATE_LIMIT_SCAN_LIMIT = 50;
const AUTH_SCAN_BATCH_LIMIT = 50;
const AUTH_SAME_MS_EXTRA_PAGES = 5;

interface SessionBoundaryCursor {
    ms: number;
    ids: Set<string>;
    saturated: boolean;
    lastId: string;
}

const sessionBoundaryCursors = new WeakMap<D1DatabaseLike, SessionBoundaryCursor>();

interface SessionRow {
    id: string;
    user_id: string;
    ip_address: string | null;
    user_agent: string | null;
    created_at: number | null;
}

interface OAuthClientRow {
    client_id: string;
    name: string | null;
    redirect_uris: string;
    created_at: number | null;
}

interface RateLimitRow {
    key: string;
    count: number;
    last_request: number;
}

function toSafeCreatedMs(raw: number | null | undefined): number {
    return typeof raw === "number" && Number.isFinite(raw) ? raw : 0;
}

function isLocalhostUri(uri: string): boolean {
    try {
        const parsed = new URL(uri);
        return (
            parsed.hostname === "localhost" ||
            parsed.hostname === "127.0.0.1" ||
            parsed.hostname === "::1" ||
            parsed.hostname === "[::1]"
        );
    } catch {
        return false;
    }
}

function parseRateLimitKey(rawKey: string): { ip: string | null; path: string } {
    const sepIdx = rawKey.indexOf("|");
    if (sepIdx < 0) {
        return { ip: null, path: rawKey.trim().toLowerCase() };
    }
    const ip = rawKey.slice(0, sepIdx).trim();
    const path = rawKey
        .slice(sepIdx + 1)
        .trim()
        .toLowerCase();
    return { ip: ip.length > 0 ? ip : null, path };
}

function isGetSessionRateLimitPath(path: string): boolean {
    const withoutQuery = (path.split(/[?#]/)[0] ?? path).replace(/\/+$/, "");
    return withoutQuery === "/get-session" || withoutQuery === "/api/auth/get-session";
}

function classifyRateLimitSpike(
    key: string,
    count: number,
    trustedOwnerIps: ReadonlySet<string>,
): SecurityIncidentSeverity | null {
    const { ip, path } = parseRateLimitKey(key);
    if (isGetSessionRateLimitPath(path)) {
        if (ip && trustedOwnerIps.has(ip.toLowerCase())) {
            if (count < RATE_LIMIT_GET_SESSION_TRUSTED_MEDIUM) {
                return null;
            }
            return count >= RATE_LIMIT_GET_SESSION_TRUSTED_HIGH ? "high" : "medium";
        }
        if (count < RATE_LIMIT_GET_SESSION_UNTRUSTED_MEDIUM) {
            return null;
        }
        return count >= RATE_LIMIT_GET_SESSION_UNTRUSTED_HIGH ? "high" : "medium";
    }
    if (count < RATE_LIMIT_SPIKE_THRESHOLD) {
        return null;
    }
    return count >= RATE_LIMIT_HIGH_THRESHOLD ? "high" : "medium";
}

function parseRedirectUris(raw: string): string[] {
    try {
        const parsed: unknown = JSON.parse(raw);
        if (Array.isArray(parsed)) {
            return parsed.filter((u): u is string => typeof u === "string" && u.trim().length > 0);
        }
    } catch {
        // Better Auth may store comma-separated strings in older schemas.
    }
    return raw
        .split(",")
        .map((s) => s.trim())
        .filter((s) => s.length > 0);
}

async function queryBetterAuthBatch(
    db: D1DatabaseLike,
    state: SecurityMonitorStateRow,
    prevBoundary: SessionBoundaryCursor | undefined,
    nowMs: number,
): Promise<{
    sessions: SessionRow[];
    clients: OAuthClientRow[];
    rateLimits: RateLimitRow[];
} | null> {
    const useCompositeCursor =
        prevBoundary !== undefined &&
        prevBoundary.saturated &&
        prevBoundary.ms === state.last_session_created_at_ms;

    const sessionStmt = useCompositeCursor
        ? db
              .prepare(
                  `SELECT id, user_id, ip_address, user_agent, created_at
                   FROM session
                   WHERE created_at > ? OR (created_at = ? AND id > ?)
                   ORDER BY created_at ASC, id ASC
                   LIMIT ?`,
              )
              .bind(
                  state.last_session_created_at_ms,
                  state.last_session_created_at_ms,
                  prevBoundary.lastId,
                  AUTH_SCAN_BATCH_LIMIT,
              )
        : db
              .prepare(
                  `SELECT id, user_id, ip_address, user_agent, created_at
                   FROM session
                   WHERE created_at >= ? OR created_at IS NULL
                   ORDER BY COALESCE(created_at, 0) ASC, id ASC
                   LIMIT ?`,
              )
              .bind(state.last_session_created_at_ms, AUTH_SCAN_BATCH_LIMIT);

    // Handle same-ms ties and NULL timestamps safely by excluding already-observed client_ids.
    const clientStmt = db
        .prepare(
            `SELECT oc.client_id, oc.name, oc.redirect_uris, oc.created_at
             FROM oauth_client oc
             WHERE (oc.created_at >= ? OR oc.created_at IS NULL)
               AND NOT EXISTS (
                   SELECT 1 FROM security_known_origins sko
                   WHERE sko.kind = 'oauth_client' AND sko.value = oc.client_id
               )
             ORDER BY COALESCE(oc.created_at, 0) ASC, oc.client_id ASC
             LIMIT ?`,
        )
        .bind(state.last_oauth_client_created_at_ms, AUTH_SCAN_BATCH_LIMIT);

    const rateLimitCutoff = nowMs - RATE_LIMIT_SCAN_WINDOW_MS;
    // Filter out benign 20..39 /get-session rows in SQL so they cannot fill the LIMIT slots
    // and starve genuine /sign-in/* or /oauth2/* brute-force spikes.
    const rateLimitStmt = db
        .prepare(
            `SELECT key, count, last_request
             FROM rate_limit
             WHERE last_request >= ?
               AND (
                   (
                       (LOWER(key) LIKE '%|/get-session'
                        OR LOWER(key) LIKE '%|/api/auth/get-session'
                        OR LOWER(key) = '/get-session'
                        OR LOWER(key) = '/api/auth/get-session')
                       AND count >= ?
                   )
                   OR (
                       LOWER(key) NOT LIKE '%|/get-session'
                       AND LOWER(key) NOT LIKE '%|/api/auth/get-session'
                       AND LOWER(key) != '/get-session'
                       AND LOWER(key) != '/api/auth/get-session'
                       AND count >= ?
                   )
               )
             ORDER BY count DESC
             LIMIT ?`,
        )
        .bind(
            rateLimitCutoff,
            RATE_LIMIT_GET_SESSION_UNTRUSTED_MEDIUM,
            RATE_LIMIT_SPIKE_THRESHOLD,
            RATE_LIMIT_SCAN_LIMIT,
        );

    try {
        const [sessRows, cliRows, rlRows] = await executeD1QueryBatch(db, [
            sessionStmt,
            clientStmt,
            rateLimitStmt,
        ]);
        return {
            sessions: (sessRows as SessionRow[] | undefined) ?? [],
            clients: (cliRows as OAuthClientRow[] | undefined) ?? [],
            rateLimits: (rlRows as RateLimitRow[] | undefined) ?? [],
        };
    } catch {
        return null;
    }
}

async function drainSameMsSessionTies(
    db: D1DatabaseLike,
    sessions: SessionRow[],
): Promise<boolean> {
    if (sessions.length < AUTH_SCAN_BATCH_LIMIT || sessions.length === 0) {
        return false;
    }
    const lastInitial = sessions.at(-1);
    const tieMs =
        lastInitial &&
        typeof lastInitial.created_at === "number" &&
        Number.isFinite(lastInitial.created_at)
            ? lastInitial.created_at
            : null;
    if (tieMs === null || !lastInitial) {
        return false;
    }

    let afterId = lastInitial.id;
    for (let page = 0; page < AUTH_SAME_MS_EXTRA_PAGES; page++) {
        try {
            const extra = await db
                .prepare(
                    `SELECT id, user_id, ip_address, user_agent, created_at
                     FROM session
                     WHERE created_at = ? AND id > ?
                     ORDER BY id ASC
                     LIMIT ?`,
                )
                .bind(tieMs, afterId, AUTH_SCAN_BATCH_LIMIT)
                .all<SessionRow>();
            const extraRows = extra.results ?? [];
            if (extraRows.length === 0) {
                break;
            }
            sessions.push(...extraRows);
            afterId = extraRows.at(-1)?.id ?? afterId;
            if (extraRows.length < AUTH_SCAN_BATCH_LIMIT) {
                break;
            }
            if (page === AUTH_SAME_MS_EXTRA_PAGES - 1) {
                return true;
            }
        } catch {
            break;
        }
    }
    return false;
}

function advanceSessionBoundaryCursor(
    db: D1DatabaseLike,
    state: SecurityMonitorStateRow,
    prevBoundary: SessionBoundaryCursor | undefined,
    sessions: readonly SessionRow[],
    sameMsSaturated: boolean,
): { newSessions: SessionRow[]; changed: boolean } {
    const boundaryIds =
        prevBoundary && prevBoundary.ms === state.last_session_created_at_ms
            ? prevBoundary.ids
            : null;
    const newSessions = sessions.filter((sess) => {
        const createdMs = toSafeCreatedMs(sess.created_at);
        return !(
            boundaryIds &&
            createdMs === state.last_session_created_at_ms &&
            boundaryIds.has(sess.id)
        );
    });

    let changed = false;
    let nextBoundaryMs = state.last_session_created_at_ms;
    const nextBoundaryIds = new Set<string>(
        prevBoundary && prevBoundary.ms === state.last_session_created_at_ms
            ? prevBoundary.ids
            : [],
    );
    let nextLastId =
        prevBoundary && prevBoundary.ms === state.last_session_created_at_ms
            ? prevBoundary.lastId
            : "";

    for (const sess of newSessions) {
        const createdMs = toSafeCreatedMs(sess.created_at);
        if (createdMs > nextBoundaryMs) {
            nextBoundaryMs = createdMs;
            nextBoundaryIds.clear();
            nextBoundaryIds.add(sess.id);
            nextLastId = sess.id;
            changed = true;
        } else if (createdMs === nextBoundaryMs) {
            nextBoundaryIds.add(sess.id);
            if (sess.id > nextLastId) {
                nextLastId = sess.id;
            }
        }
    }
    if (nextBoundaryMs > state.last_session_created_at_ms) {
        state.last_session_created_at_ms = nextBoundaryMs;
    }
    if (newSessions.length > 0) {
        sessionBoundaryCursors.set(db, {
            ms: state.last_session_created_at_ms,
            ids: nextBoundaryIds,
            saturated: sameMsSaturated || nextBoundaryIds.size >= AUTH_SCAN_BATCH_LIMIT,
            lastId: nextLastId,
        });
    }
    return { newSessions, changed };
}

async function alertUnrecognizedAuthOrigins(
    newSessions: readonly SessionRow[],
    clients: readonly OAuthClientRow[],
    originResults: ReadonlyMap<string, ObservedKnownOriginResult>,
    trigger: TriggerFn,
): Promise<void> {
    const alertedIps = new Set<string>();
    for (const sess of newSessions) {
        const ip = sess.ip_address?.trim();
        const ua = sess.user_agent?.trim();
        if (!ip || alertedIps.has(ip)) {
            continue;
        }
        const ipKey = knownOriginBatchKey("owner_ip", ip);
        const ipObs = ipKey ? originResults.get(ipKey) : undefined;
        if (!ipObs || !ipObs.isNew || ipObs.trusted) {
            continue;
        }
        alertedIps.add(ip);
        const uaKey = ua ? knownOriginBatchKey("owner_ua", ua.slice(0, 160)) : null;
        const uaObs = uaKey ? originResults.get(uaKey) : undefined;
        const isBothNew = uaObs !== undefined && uaObs.isNew && !uaObs.trusted;
        await trigger(
            {
                fingerprint: `auth:new_session_ip:${ip}`,
                category: "account_takeover",
                severity: isBothNew ? "high" : "medium",
                title: `New admin session from unrecognized IP (${ip})`,
                description: isBothNew
                    ? `An admin session was created from both a previously unseen IP (${ip}) and unseen User-Agent. Verify this login was legitimate.`
                    : `An admin session was created from a previously unseen IP address (${ip}).`,
                evidence: {
                    user_id: sess.user_id,
                    ip,
                    user_agent: ua,
                    new_user_agent: isBothNew,
                },
            },
            {
                source: "auth",
                eventType: "new_session_origin",
                actorId: sess.user_id,
                net: { ipAddress: ip, userAgent: ua },
            },
        );
    }

    const alertedClients = new Set<string>();
    for (const client of clients) {
        if (alertedClients.has(client.client_id)) {
            continue;
        }
        const clientKey = knownOriginBatchKey("oauth_client", client.client_id);
        const obs = clientKey ? originResults.get(clientKey) : undefined;
        if (!obs || !obs.isNew || obs.trusted) {
            continue;
        }
        alertedClients.add(client.client_id);
        const uris = parseRedirectUris(client.redirect_uris);
        const hasExternalRedirect = uris.some((uri) => !isLocalhostUri(uri));
        await trigger(
            {
                fingerprint: `oauth:new_client:${client.client_id}`,
                category: "mcp_abuse",
                severity: hasExternalRedirect ? "high" : "low",
                title: `New MCP OAuth client registered (${client.name || client.client_id})`,
                description: hasExternalRedirect
                    ? "Dynamic Client Registration created a new OAuth client with a non-localhost redirect URI."
                    : "Dynamic Client Registration created a new localhost-only MCP OAuth client.",
                evidence: {
                    client_id: client.client_id,
                    client_name: client.name ?? undefined,
                    redirect_uris: uris.join(", "),
                    external_redirect: hasExternalRedirect,
                },
            },
            {
                source: "mcp",
                eventType: "oauth_client_registered",
                actorId: client.client_id,
            },
        );
    }
}

async function alertAuthRateLimitSpikes(
    appDb: VoicettDatabase,
    rateLimits: readonly RateLimitRow[],
    trigger: TriggerFn,
): Promise<void> {
    if (rateLimits.length === 0) {
        return;
    }
    const trustedOwnerIps = new Set<string>();
    const trustedRows = await appDb
        .select({ value: securityKnownOrigins.value })
        .from(securityKnownOrigins)
        .where(and(eq(securityKnownOrigins.kind, "owner_ip"), eq(securityKnownOrigins.trusted, 1)))
        .catch(() => [] as Array<{ value: string }>);
    for (const row of trustedRows) {
        trustedOwnerIps.add(row.value.trim().toLowerCase());
    }

    for (const rl of rateLimits) {
        const severity = classifyRateLimitSpike(rl.key, rl.count, trustedOwnerIps);
        if (!severity) {
            continue;
        }
        await trigger(
            {
                fingerprint: `auth:rate_limit:${rl.key.slice(0, 80)}`,
                category: "unauthorized_access",
                severity,
                title: `Auth rate limit spike (${rl.count} hits)`,
                description: `Better Auth rate limiter recorded ${rl.count} requests for key "${rl.key}".`,
                evidence: {
                    rate_limit_key: rl.key,
                    count: rl.count,
                },
            },
            {
                source: "auth",
                eventType: "auth_rate_limit_spike",
            },
        );
    }
}

export async function checkBetterAuthTables(
    db: D1DatabaseLike,
    appDb: VoicettDatabase,
    state: SecurityMonitorStateRow,
    nowMs: number,
    nowSec: number,
    trigger: TriggerFn,
): Promise<boolean> {
    const isBootstrap = state.baseline_initialized === 0;
    const prevBoundary = sessionBoundaryCursors.get(db);
    const batch = await queryBetterAuthBatch(db, state, prevBoundary, nowMs);
    if (!batch) {
        return false;
    }

    const { sessions, clients, rateLimits } = batch;
    const initialSessionBatchFull = sessions.length >= AUTH_SCAN_BATCH_LIMIT;
    const initialClientBatchFull = clients.length >= AUTH_SCAN_BATCH_LIMIT;
    const sameMsSaturated = await drainSameMsSessionTies(db, sessions);

    let changed = false;
    // Only finalize bootstrap once all pre-existing history fits within the batch limit.
    if (isBootstrap && !initialSessionBatchFull && !initialClientBatchFull) {
        state.baseline_initialized = 1;
        changed = true;
    }

    const cursorRes = advanceSessionBoundaryCursor(
        db,
        state,
        prevBoundary,
        sessions,
        sameMsSaturated,
    );
    changed = changed || cursorRes.changed;
    const { newSessions } = cursorRes;

    for (const client of clients) {
        const createdMs = toSafeCreatedMs(client.created_at);
        if (createdMs > state.last_oauth_client_created_at_ms) {
            state.last_oauth_client_created_at_ms = createdMs;
            changed = true;
        }
    }

    // Batch & deduplicate all security_known_origins observations into a single D1 round-trip.
    const batchInputs: BatchOriginObservationInput[] = [];
    for (const sess of newSessions) {
        const ip = sess.ip_address?.trim();
        const ua = sess.user_agent?.trim();
        if (ip) {
            batchInputs.push({
                kind: "owner_ip",
                value: ip,
                label: isBootstrap ? "Initial baseline session" : undefined,
                trusted: isBootstrap,
                seedIfEmpty: !isBootstrap,
                nowSec,
            });
        }
        if (ua) {
            batchInputs.push({
                kind: "owner_ua",
                value: ua.slice(0, 160),
                label: isBootstrap ? "Initial baseline browser" : undefined,
                trusted: isBootstrap,
                seedIfEmpty: !isBootstrap,
                nowSec,
            });
        }
    }
    for (const client of clients) {
        batchInputs.push({
            kind: "oauth_client",
            value: client.client_id,
            label: client.name ?? (isBootstrap ? "Existing MCP client" : undefined),
            trusted: isBootstrap,
            seedIfEmpty: false,
            nowSec,
        });
    }

    const originResults = await observeKnownOriginsBatch(appDb, batchInputs);
    if (!isBootstrap) {
        await alertUnrecognizedAuthOrigins(newSessions, clients, originResults, trigger);
    }
    await alertAuthRateLimitSpikes(appDb, rateLimits, trigger);
    return changed;
}
