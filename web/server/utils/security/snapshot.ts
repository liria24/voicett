import { and, desc, eq, gte, inArray, isNotNull, isNull, lt, sql } from "drizzle-orm";

import type {
    AdminSecuritySnapshot,
    AdminSecuritySummaryResponse,
    GoAdminSecurityResponse,
    SecurityIncidentStatusFilter,
} from "../../../shared/types/security";
import { PERMANENT_FP_FINGERPRINT_PREFIXES } from "../../../shared/utils/security-suppression";
import {
    securityEvents,
    securityIncidents,
    securityKnownOrigins,
    securityMonitorState,
} from "../../databases/default";
import { resolveAppDatabase, toAppDatabase } from "../d1";
import type { VoicettDatabase, VoicettDatabaseInput } from "../d1";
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
    invalidateSecuritySnapshotCache,
    securityCountsCache,
    securitySnapshotCache,
} from "./types";
import type {
    CountRow,
    KnownOriginDbRow,
    SecurityEventDbRow,
    SecurityIncidentCountsResult,
    SecurityIncidentDbRow,
    SecurityMonitorStateDbRow,
} from "./types";

const EVENT_RETENTION_SECONDS = 30 * 86400;
const RESOLVED_INCIDENT_RETENTION_SECONDS = 180 * 86400;
const UNTRUSTED_ORIGIN_RETENTION_SECONDS = 180 * 86400;
const SNAPSHOT_CACHE_TTL_MS = 15_000;
const SUMMARY_SNAPSHOT_CACHE_TTL_MS = 30_000;
const MAX_SNAPSHOT_CACHE_ENTRIES = 16;

function buildIncidentFilterQuery(
    db: VoicettDatabase,
    filter: SecurityIncidentStatusFilter,
    limit: number,
) {
    if (filter === "active") {
        return db
            .select()
            .from(securityIncidents)
            .where(inArray(securityIncidents.status, ["open", "acknowledged"]))
            .orderBy(
                sql`CASE ${securityIncidents.severity} WHEN 'critical' THEN 0 WHEN 'high' THEN 1 WHEN 'medium' THEN 2 ELSE 3 END ASC`,
                desc(securityIncidents.lastSeenAt),
            )
            .limit(limit);
    }
    if (filter === "all") {
        return db
            .select()
            .from(securityIncidents)
            .orderBy(desc(securityIncidents.lastSeenAt))
            .limit(limit);
    }
    return db
        .select()
        .from(securityIncidents)
        .where(eq(securityIncidents.status, filter))
        .orderBy(desc(securityIncidents.lastSeenAt))
        .limit(limit);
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

    const db = resolveAppDatabase(env);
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
    const countsQuery = db
        .select({
            status: securityIncidents.status,
            severity: securityIncidents.severity,
            cnt: sql<number>`COUNT(*)`.as("cnt"),
        })
        .from(securityIncidents)
        .groupBy(securityIncidents.status, securityIncidents.severity);
    const stateQuery = db
        .select()
        .from(securityMonitorState)
        .where(eq(securityMonitorState.id, 1))
        .limit(1);
    const incidentsQuery = buildIncidentFilterQuery(db, statusFilter, incidentLimit);
    const eventCountQuery = db
        .select({ cnt: sql<number>`COUNT(*)`.as("cnt") })
        .from(securityEvents)
        .where(gte(securityEvents.occurredAt, since24h));
    const eventsQuery = db
        .select()
        .from(securityEvents)
        .orderBy(desc(securityEvents.occurredAt), desc(securityEvents.id))
        .limit(eventLimit);
    const originsQuery = db
        .select()
        .from(securityKnownOrigins)
        .orderBy(desc(securityKnownOrigins.trusted), desc(securityKnownOrigins.lastSeenAt))
        .limit(100);

    try {
        let countRows: CountRow[];
        let stateRows: SecurityMonitorStateDbRow[];
        let incidentRows: SecurityIncidentDbRow[];
        let eventCountRows: Array<{ cnt: number }>;
        let eventRows: SecurityEventDbRow[] = [];
        let originRows: KnownOriginDbRow[] = [];

        if (includeEvents && includeOrigins) {
            [countRows, stateRows, incidentRows, eventCountRows, eventRows, originRows] =
                await db.batch([
                    countsQuery,
                    stateQuery,
                    incidentsQuery,
                    eventCountQuery,
                    eventsQuery,
                    originsQuery,
                ]);
        } else if (includeEvents) {
            [countRows, stateRows, incidentRows, eventCountRows, eventRows] = await db.batch([
                countsQuery,
                stateQuery,
                incidentsQuery,
                eventCountQuery,
                eventsQuery,
            ]);
        } else if (includeOrigins) {
            [countRows, stateRows, incidentRows, eventCountRows, originRows] = await db.batch([
                countsQuery,
                stateQuery,
                incidentsQuery,
                eventCountQuery,
                originsQuery,
            ]);
        } else {
            [countRows, stateRows, incidentRows, eventCountRows] = await db.batch([
                countsQuery,
                stateQuery,
                incidentsQuery,
                eventCountQuery,
            ]);
        }

        const stateRow = stateRows[0] ?? null;
        const eventCountRow = eventCountRows[0] ?? null;

        const baseSnapshot: AdminSecuritySnapshot = {
            timestamp: toIso(nowSec),
            status_filter: statusFilter,
            counts: aggregateCounts(countRows),
            events_24h: Number(eventCountRow?.cnt ?? 0),
            monitor: buildMonitorHealth(
                env,
                normalizeMonitorStateRow(stateRow, emptyMonitorState()),
            ),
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
        securityCountsCache.entry = {
            result: {
                timestamp: baseSnapshot.timestamp,
                counts: baseSnapshot.counts,
            },
            expiresAtMs: nowMs + ttlMs,
        };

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

/**
 * Lightweight counts-only reader for sidebar badges. Reuses any fresh snapshot/counts cache entry
 * when available, runs only a single `GROUP BY` query on cache miss, and returns `null` when D1
 * is unavailable or errors so callers never overwrite active badge counts with a fabricated `0`.
 */
export async function querySecurityIncidentCounts(
    env: EnvRecord,
    options?: { refresh?: boolean },
): Promise<SecurityIncidentCountsResult | null> {
    const nowMs = Date.now();
    const nowSec = Math.floor(nowMs / 1000);
    const db = resolveAppDatabase(env);
    if (!db) {
        return null;
    }

    if (!options?.refresh) {
        const cachedCounts = securityCountsCache.entry;
        if (cachedCounts && cachedCounts.expiresAtMs > nowMs) {
            return cachedCounts.result;
        }
        let freshestSnapshot: {
            timestamp: string;
            counts: AdminSecuritySnapshot["counts"];
            expiresAtMs: number;
        } | null = null;
        for (const entry of securitySnapshotCache.values()) {
            if (
                entry.expiresAtMs > nowMs &&
                (!freshestSnapshot || entry.expiresAtMs > freshestSnapshot.expiresAtMs)
            ) {
                freshestSnapshot = {
                    timestamp: entry.snapshot.timestamp,
                    counts: entry.snapshot.counts,
                    expiresAtMs: entry.expiresAtMs,
                };
            }
        }
        if (freshestSnapshot) {
            return {
                timestamp: freshestSnapshot.timestamp,
                counts: freshestSnapshot.counts,
            };
        }
    }

    try {
        const countRows = await db
            .select({
                status: securityIncidents.status,
                severity: securityIncidents.severity,
                cnt: sql<number>`COUNT(*)`.as("cnt"),
            })
            .from(securityIncidents)
            .groupBy(securityIncidents.status, securityIncidents.severity);
        const result: SecurityIncidentCountsResult = {
            timestamp: toIso(nowSec),
            counts: aggregateCounts(countRows),
        };
        securityCountsCache.entry = {
            result,
            expiresAtMs: nowMs + SUMMARY_SNAPSHOT_CACHE_TTL_MS,
        };
        return result;
    } catch (err) {
        console.warn("[security-store] failed to query security incident counts", err);
        return null;
    }
}

export async function pruneExpiredSecurityRows(
    db: VoicettDatabaseInput,
    nowSec = Math.floor(Date.now() / 1000),
): Promise<void> {
    const appDb = toAppDatabase(db);
    const eventCutoff = nowSec - EVENT_RETENTION_SECONDS;
    const incidentCutoff = nowSec - RESOLVED_INCIDENT_RETENTION_SECONDS;
    const originCutoff = nowSec - UNTRUSTED_ORIGIN_RETENTION_SECONDS;
    const nonPermanentFpGuards = PERMANENT_FP_FINGERPRINT_PREFIXES.map(
        (prefix) =>
            sql`SUBSTR(LOWER(${securityIncidents.fingerprint}), 1, ${prefix.length}) != ${prefix}`,
    );

    try {
        await appDb.batch([
            appDb.delete(securityEvents).where(lt(securityEvents.occurredAt, eventCutoff)),
            appDb
                .delete(securityIncidents)
                .where(
                    and(
                        eq(securityIncidents.status, "resolved"),
                        isNotNull(securityIncidents.resolvedAt),
                        lt(securityIncidents.resolvedAt, incidentCutoff),
                    ),
                ),
            appDb
                .delete(securityIncidents)
                .where(
                    and(
                        eq(securityIncidents.status, "resolved"),
                        isNull(securityIncidents.resolvedAt),
                        lt(securityIncidents.lastSeenAt, incidentCutoff),
                    ),
                ),
            appDb
                .delete(securityIncidents)
                .where(
                    and(
                        eq(securityIncidents.status, "false_positive"),
                        isNotNull(securityIncidents.resolvedAt),
                        lt(securityIncidents.resolvedAt, incidentCutoff),
                        ...nonPermanentFpGuards,
                    ),
                ),
            appDb
                .delete(securityIncidents)
                .where(
                    and(
                        eq(securityIncidents.status, "false_positive"),
                        isNull(securityIncidents.resolvedAt),
                        lt(securityIncidents.lastSeenAt, incidentCutoff),
                        ...nonPermanentFpGuards,
                    ),
                ),
            appDb
                .delete(securityKnownOrigins)
                .where(
                    and(
                        eq(securityKnownOrigins.trusted, 0),
                        lt(securityKnownOrigins.lastSeenAt, originCutoff),
                    ),
                ),
        ]);
        invalidateSecuritySnapshotCache();
    } catch {
        // Degrade gracefully when security tables are not yet migrated.
    }
}
