import type {
    AdminSecuritySnapshot,
    AdminSecuritySummaryResponse,
    GoAdminSecurityResponse,
    SecurityIncidentStatusFilter,
} from "../../../shared/types/security";
import {
    type D1DatabaseLike,
    type D1PreparedStatementLike,
    executeD1QueryBatch,
    executeD1WriteBatch,
    readD1Database,
} from "../d1";
import { setBoundedMapEntry } from "../edge-cache";
import type { EnvRecord } from "../env";
import { fetchVoicettSecurity, VoicettApiError } from "../voicett-client";
import {
    aggregateCounts,
    buildMonitorHealth,
    emptyIncidentCounts,
    emptyMonitorState,
    mapEventRow,
    mapIncidentRow,
    mapOriginRow,
    normalizeMonitorStateRow,
    toIso,
} from "./config-mappers";
import {
    type CountRow,
    invalidateSecuritySnapshotCache,
    type KnownOriginDbRow,
    type SecurityEventDbRow,
    type SecurityIncidentDbRow,
    type SecurityMonitorStateRow,
    securitySnapshotCache,
} from "./types";

const EVENT_RETENTION_SECONDS = 30 * 86400;
const RESOLVED_INCIDENT_RETENTION_SECONDS = 180 * 86400;
const UNTRUSTED_ORIGIN_RETENTION_SECONDS = 180 * 86400;
const SNAPSHOT_CACHE_TTL_MS = 15_000;
const SUMMARY_SNAPSHOT_CACHE_TTL_MS = 30_000;
const MAX_SNAPSHOT_CACHE_ENTRIES = 16;

function buildIncidentFilterQuery(
    db: D1DatabaseLike,
    filter: SecurityIncidentStatusFilter,
    limit: number,
): D1PreparedStatementLike {
    if (filter === "active") {
        return db
            .prepare(
                `SELECT * FROM security_incidents
                 WHERE status IN ('open', 'acknowledged')
                 ORDER BY CASE severity WHEN 'critical' THEN 0 WHEN 'high' THEN 1 WHEN 'medium' THEN 2 ELSE 3 END ASC,
                          last_seen_at DESC
                 LIMIT ?`,
            )
            .bind(limit);
    }
    if (filter === "all") {
        return db
            .prepare(
                `SELECT * FROM security_incidents
                 ORDER BY last_seen_at DESC
                 LIMIT ?`,
            )
            .bind(limit);
    }
    return db
        .prepare(
            `SELECT * FROM security_incidents
             WHERE status = ?
             ORDER BY last_seen_at DESC
             LIMIT ?`,
        )
        .bind(filter, limit);
}

function emptySecuritySnapshot(
    env: EnvRecord,
    nowSec: number,
    statusFilter: SecurityIncidentStatusFilter,
    botSecurity: GoAdminSecurityResponse | null = null,
    botSecurityError?: string,
): AdminSecuritySnapshot {
    return {
        timestamp: toIso(nowSec),
        status_filter: statusFilter,
        counts: emptyIncidentCounts(),
        events_24h: 0,
        monitor: buildMonitorHealth(env, emptyMonitorState()),
        incidents: [],
        recent_events: [],
        known_origins: [],
        bot_security: botSecurity,
        ...(botSecurityError ? { bot_security_error: botSecurityError } : {}),
    };
}

export async function fetchOptionalBotSecurity(
    env: EnvRecord,
    options?: { includeBot?: boolean; refresh?: boolean },
): Promise<{ botSecurity: GoAdminSecurityResponse | null; botSecurityError?: string }> {
    if (options?.includeBot === false) {
        return { botSecurity: null };
    }
    try {
        const botSecurity = await fetchVoicettSecurity(env, { refresh: options?.refresh });
        return { botSecurity };
    } catch (err) {
        console.warn("[security-store] failed to fetch bot security", err);
        let botSecurityError = "Bot security metrics are temporarily unavailable.";
        if (err instanceof VoicettApiError) {
            if (err.status === 401 || err.status === 403) {
                botSecurityError = "Bot security endpoint rejected authentication.";
            } else if (err.status === 404) {
                botSecurityError = "Bot security endpoint is not available on this bot version.";
            } else if (err.status >= 500) {
                botSecurityError = "Bot security endpoint returned a server error.";
            } else {
                botSecurityError = "Unable to reach bot security endpoint.";
            }
        }
        return { botSecurity: null, botSecurityError };
    }
}

/**
 * Loads the security snapshot in a single D1 `db.batch()` round-trip, omitting
 * `security_events` / `security_known_origins` queries when not requested.
 */
export async function querySecuritySnapshot(
    env: EnvRecord,
    options?: {
        status?: SecurityIncidentStatusFilter;
        incidentLimit?: number;
        eventLimit?: number;
        includeEvents?: boolean;
        includeOrigins?: boolean;
        refresh?: boolean;
        botSecurity?: GoAdminSecurityResponse | null;
        botSecurityError?: string;
    },
): Promise<AdminSecuritySnapshot> {
    const nowMs = Date.now();
    const nowSec = Math.floor(nowMs / 1000);
    const statusFilter = options?.status ?? "active";
    const incidentLimit = Math.max(1, Math.min(200, Math.trunc(options?.incidentLimit ?? 100)));
    const includeEvents = options?.includeEvents !== false;
    const includeOrigins = options?.includeOrigins !== false;
    const eventLimit = Math.max(1, Math.min(200, Math.trunc(options?.eventLimit ?? 80)));

    const db = readD1Database(env);
    if (!db) {
        return emptySecuritySnapshot(
            env,
            nowSec,
            statusFilter,
            options?.botSecurity ?? null,
            options?.botSecurityError,
        );
    }

    const cacheKey = `${statusFilter}:${incidentLimit}:${includeEvents ? eventLimit : 0}:${includeOrigins ? 1 : 0}`;
    if (!options?.refresh) {
        const cached = securitySnapshotCache.get(cacheKey);
        if (cached && cached.expiresAtMs > nowMs) {
            return {
                ...cached.snapshot,
                bot_security: options?.botSecurity ?? null,
                ...(options?.botSecurityError
                    ? { bot_security_error: options.botSecurityError }
                    : {}),
            };
        }
    }

    const since24h = nowSec - 86400;
    const stmts: D1PreparedStatementLike[] = [
        db.prepare(
            `SELECT status, severity, COUNT(*) AS cnt FROM security_incidents GROUP BY status, severity`,
        ),
        db.prepare(`SELECT * FROM security_monitor_state WHERE id = 1`),
        buildIncidentFilterQuery(db, statusFilter, incidentLimit),
        db.prepare(`SELECT COUNT(*) AS cnt FROM security_events WHERE occurred_at >= ?`).bind(
            since24h,
        ),
    ];
    const eventsIdx = includeEvents ? stmts.length : -1;
    if (includeEvents) {
        stmts.push(
            db
                .prepare(`SELECT * FROM security_events ORDER BY occurred_at DESC, id DESC LIMIT ?`)
                .bind(eventLimit),
        );
    }
    const originsIdx = includeOrigins ? stmts.length : -1;
    if (includeOrigins) {
        stmts.push(
            db.prepare(
                `SELECT * FROM security_known_origins ORDER BY trusted DESC, last_seen_at DESC LIMIT 100`,
            ),
        );
    }

    try {
        const resultSets = await executeD1QueryBatch(db, stmts);

        const countRows = (resultSets[0] as CountRow[] | undefined) ?? [];
        const stateRow = (resultSets[1]?.[0] as SecurityMonitorStateRow | undefined) ?? null;
        const incidentRows = (resultSets[2] as SecurityIncidentDbRow[] | undefined) ?? [];
        const eventCountRow = (resultSets[3]?.[0] as { cnt?: number } | undefined) ?? null;
        const eventRows =
            eventsIdx >= 0 ? ((resultSets[eventsIdx] as SecurityEventDbRow[] | undefined) ?? []) : [];
        const originRows =
            originsIdx >= 0 ? ((resultSets[originsIdx] as KnownOriginDbRow[] | undefined) ?? []) : [];

        const baseSnapshot: AdminSecuritySnapshot = {
            timestamp: toIso(nowSec),
            status_filter: statusFilter,
            counts: aggregateCounts(countRows),
            events_24h: Number(eventCountRow?.cnt ?? 0),
            monitor: buildMonitorHealth(env, normalizeMonitorStateRow(stateRow, emptyMonitorState())),
            incidents: incidentRows.map(mapIncidentRow),
            recent_events: eventRows.map(mapEventRow),
            known_origins: originRows.map(mapOriginRow),
            bot_security: null,
        };

        const ttlMs =
            !includeEvents && !includeOrigins
                ? SUMMARY_SNAPSHOT_CACHE_TTL_MS
                : SNAPSHOT_CACHE_TTL_MS;
        setBoundedMapEntry(
            securitySnapshotCache,
            cacheKey,
            { snapshot: baseSnapshot, expiresAtMs: nowMs + ttlMs },
            MAX_SNAPSHOT_CACHE_ENTRIES,
        );

        return {
            ...baseSnapshot,
            bot_security: options?.botSecurity ?? null,
            ...(options?.botSecurityError ? { bot_security_error: options.botSecurityError } : {}),
        };
    } catch (err) {
        console.warn("[security-store] failed to query security snapshot", err);
        return emptySecuritySnapshot(
            env,
            nowSec,
            statusFilter,
            options?.botSecurity ?? null,
            options?.botSecurityError,
        );
    }
}

export async function querySecuritySummary(
    env: EnvRecord,
    options?: {
        limit?: number;
        botSecurity?: GoAdminSecurityResponse | null;
        botSecurityError?: string;
    },
): Promise<AdminSecuritySummaryResponse> {
    const snap = await querySecuritySnapshot(env, {
        status: "active",
        incidentLimit: options?.limit ?? 10,
        includeEvents: false,
        includeOrigins: false,
        botSecurity: options?.botSecurity,
        botSecurityError: options?.botSecurityError,
    });
    return {
        timestamp: snap.timestamp,
        counts: snap.counts,
        events_24h: snap.events_24h,
        monitor: snap.monitor,
        top_open_incidents: snap.incidents,
        bot_security: snap.bot_security,
        ...(snap.bot_security_error ? { bot_security_error: snap.bot_security_error } : {}),
    };
}

export async function pruneExpiredSecurityRows(
    db: D1DatabaseLike,
    nowSec = Math.floor(Date.now() / 1000),
): Promise<void> {
    const eventCutoff = nowSec - EVENT_RETENTION_SECONDS;
    const incidentCutoff = nowSec - RESOLVED_INCIDENT_RETENTION_SECONDS;
    const originCutoff = nowSec - UNTRUSTED_ORIGIN_RETENTION_SECONDS;
    const stmts: D1PreparedStatementLike[] = [
        db.prepare(`DELETE FROM security_events WHERE occurred_at < ?`).bind(eventCutoff),
        db
            .prepare(
                `DELETE FROM security_incidents
                 WHERE status IN ('resolved', 'false_positive')
                   AND resolved_at IS NOT NULL
                   AND resolved_at < ?`,
            )
            .bind(incidentCutoff),
        db
            .prepare(
                `DELETE FROM security_incidents
                 WHERE status IN ('resolved', 'false_positive')
                   AND resolved_at IS NULL
                   AND last_seen_at < ?`,
            )
            .bind(incidentCutoff),
        db
            .prepare(
                `DELETE FROM security_known_origins
                 WHERE trusted = 0
                   AND last_seen_at < ?`,
            )
            .bind(originCutoff),
    ];
    try {
        await executeD1WriteBatch(db, stmts);
        invalidateSecuritySnapshotCache();
    } catch {
        // Degrade gracefully when security tables are not yet migrated.
    }
}
