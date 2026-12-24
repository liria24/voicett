import { executeD1QueryBatch } from "../d1";
import type { D1DatabaseLike, VoicettDatabase } from "../d1";
import { knownOriginBatchKey, observeKnownOriginsBatch } from "../security-store";
import type { BatchOriginObservationInput, SecurityMonitorStateRow } from "../security-store";
import type { TriggerFn } from "./types";

const RATE_LIMIT_SPIKE_THRESHOLD = 20;
const RATE_LIMIT_SCAN_WINDOW_MS = 65_000;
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

export async function checkBetterAuthTables(
    db: D1DatabaseLike,
    appDb: VoicettDatabase,
    state: SecurityMonitorStateRow,
    nowMs: number,
    nowSec: number,
    trigger: TriggerFn,
): Promise<boolean> {
    let changed = false;
    const isBootstrap = state.baseline_initialized === 0;
    const prevBoundary = sessionBoundaryCursors.get(db);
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
    const rateLimitStmt = db
        .prepare(
            `SELECT key, count, last_request
             FROM rate_limit
             WHERE last_request >= ? AND count >= ?
             ORDER BY count DESC
             LIMIT 20`,
        )
        .bind(rateLimitCutoff, RATE_LIMIT_SPIKE_THRESHOLD);

    let sessions: SessionRow[];
    let clients: OAuthClientRow[];
    let rateLimits: RateLimitRow[];

    try {
        const [sessRows, cliRows, rlRows] = await executeD1QueryBatch(db, [
            sessionStmt,
            clientStmt,
            rateLimitStmt,
        ]);
        sessions = (sessRows as SessionRow[] | undefined) ?? [];
        clients = (cliRows as OAuthClientRow[] | undefined) ?? [];
        rateLimits = (rlRows as RateLimitRow[] | undefined) ?? [];
    } catch {
        return false;
    }

    const initialSessionBatchFull = sessions.length >= AUTH_SCAN_BATCH_LIMIT;
    const initialClientBatchFull = clients.length >= AUTH_SCAN_BATCH_LIMIT;

    // Drain any remaining same-millisecond tie rows when the initial 50-row batch is saturated.
    let sameMsSaturated = false;
    if (initialSessionBatchFull && sessions.length > 0) {
        const lastInitial = sessions.at(-1);
        const tieMs =
            lastInitial &&
            typeof lastInitial.created_at === "number" &&
            Number.isFinite(lastInitial.created_at)
                ? lastInitial.created_at
                : null;
        if (tieMs !== null && lastInitial) {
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
                        sameMsSaturated = true;
                    }
                } catch {
                    break;
                }
            }
        }
    }

    const toSafeCreatedMs = (raw: number | null | undefined): number =>
        typeof raw === "number" && Number.isFinite(raw) ? raw : 0;

    // Filter out sessions already processed at the exact cursor boundary millisecond.
    const boundaryIds =
        prevBoundary && prevBoundary.ms === state.last_session_created_at_ms
            ? prevBoundary.ids
            : null;
    const newSessions = sessions.filter((sess) => {
        const createdMs = toSafeCreatedMs(sess.created_at);
        if (
            boundaryIds &&
            createdMs === state.last_session_created_at_ms &&
            boundaryIds.has(sess.id)
        ) {
            return false;
        }
        return true;
    });

    // Only finalize bootstrap once all pre-existing history fits within the batch limit.
    if (isBootstrap && !initialSessionBatchFull && !initialClientBatchFull) {
        state.baseline_initialized = 1;
        changed = true;
    }

    // Advance cursors and update per-isolate boundary deduplication state.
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
                    severity: hasExternalRedirect ? "high" : "medium",
                    title: `New MCP OAuth client registered (${client.name || client.client_id})`,
                    description: hasExternalRedirect
                        ? "Dynamic Client Registration created a new OAuth client with a non-localhost redirect URI."
                        : "Dynamic Client Registration created a new MCP OAuth client.",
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

    for (const rl of rateLimits) {
        await trigger(
            {
                fingerprint: `auth:rate_limit:${rl.key.slice(0, 80)}`,
                category: "unauthorized_access",
                severity: rl.count >= 50 ? "high" : "medium",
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

    return changed;
}
