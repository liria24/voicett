import type { SecurityOriginKind } from "../../../shared/types/security";
import {
    type D1DatabaseLike,
    type D1PreparedStatementLike,
    readD1Database,
} from "../d1";
import type { EnvRecord } from "../env";
import type { FetchLike } from "../voicett/transport";
import type { RequestNetworkInfo } from "../security-request";
import {
    clampString,
    emptyMonitorState,
    normalizeMonitorStateRow,
    readAllowedCountries,
} from "./config-mappers";
import {
    recordSecurityEvent,
    reportSecurityIncident,
    upsertSecurityIncident,
} from "./incidents";
import {
    type BatchOriginObservationInput,
    invalidateSecuritySnapshotCache,
    type ObservedKnownOriginResult,
    type ObserveKnownOriginOptions,
    type SecurityMonitorStateRow,
} from "./types";

export async function readSecurityMonitorState(
    db: D1DatabaseLike,
): Promise<SecurityMonitorStateRow> {
    const fallback = emptyMonitorState();
    try {
        const row = await db
            .prepare(`SELECT * FROM security_monitor_state WHERE id = 1`)
            .first<SecurityMonitorStateRow>();
        return normalizeMonitorStateRow(row, fallback);
    } catch {
        return fallback;
    }
}

export async function writeSecurityMonitorState(
    db: D1DatabaseLike,
    state: SecurityMonitorStateRow,
): Promise<void> {
    await db
        .prepare(
            `INSERT INTO security_monitor_state (
                id, baseline_initialized, last_session_created_at_ms,
                last_oauth_client_created_at_ms,
                last_go_poll_at, last_go_boot_id, last_go_counters_json,
                last_infra_check_at, last_sc_check_at, last_feedback_scan_id,
                consecutive_down_minutes, consecutive_disconnected_minutes
            ) VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
            ON CONFLICT(id) DO UPDATE SET
                baseline_initialized = excluded.baseline_initialized,
                last_session_created_at_ms = excluded.last_session_created_at_ms,
                last_oauth_client_created_at_ms = excluded.last_oauth_client_created_at_ms,
                last_go_poll_at = excluded.last_go_poll_at,
                last_go_boot_id = excluded.last_go_boot_id,
                last_go_counters_json = excluded.last_go_counters_json,
                last_infra_check_at = excluded.last_infra_check_at,
                last_sc_check_at = excluded.last_sc_check_at,
                last_feedback_scan_id = excluded.last_feedback_scan_id,
                consecutive_down_minutes = excluded.consecutive_down_minutes,
                consecutive_disconnected_minutes = excluded.consecutive_disconnected_minutes`,
        )
        .bind(
            state.baseline_initialized,
            state.last_session_created_at_ms,
            state.last_oauth_client_created_at_ms,
            state.last_go_poll_at,
            state.last_go_boot_id,
            state.last_go_counters_json,
            state.last_infra_check_at,
            state.last_sc_check_at,
            state.last_feedback_scan_id,
            state.consecutive_down_minutes,
            state.consecutive_disconnected_minutes,
        )
        .run();
}

export function knownOriginBatchKey(kind: SecurityOriginKind, rawValue: string): string | null {
    const clean = clampString(rawValue, 160);
    return clean ? `${kind}\0${clean}` : null;
}

function buildObserveKnownOriginStmt(
    db: D1DatabaseLike,
    kind: SecurityOriginKind,
    cleanValue: string,
    options?: ObserveKnownOriginOptions,
): D1PreparedStatementLike {
    const nowSec = options?.nowSec ?? Math.floor(Date.now() / 1000);
    const label = clampString(options?.label, 120);
    const trustedVal = options?.trusted ? 1 : 0;
    const seedIfEmptyVal = options?.seedIfEmpty ? 1 : 0;

    return db
        .prepare(
            `INSERT INTO security_known_origins (
                kind, value, label, first_seen_at, last_seen_at, seen_count, trusted
            ) VALUES (
                ?, ?, ?, ?, ?, 1,
                CASE
                    WHEN ? = 1 THEN 1
                    WHEN ? = 1 AND NOT EXISTS (
                        SELECT 1 FROM security_known_origins WHERE kind = ? LIMIT 1
                    ) THEN 1
                    ELSE 0
                END
            )
            ON CONFLICT(kind, value) DO UPDATE SET
                last_seen_at = excluded.last_seen_at,
                seen_count = security_known_origins.seen_count + 1,
                label = COALESCE(excluded.label, security_known_origins.label),
                trusted = MAX(security_known_origins.trusted, excluded.trusted)
            RETURNING seen_count, trusted`,
        )
        .bind(kind, cleanValue, label, nowSec, nowSec, trustedVal, seedIfEmptyVal, kind);
}

/**
 * Atomic 1-round-trip origin observation using INSERT ... ON CONFLICT DO UPDATE RETURNING.
 * When `seedIfEmpty` is true and no rows exist yet for `kind`, the first observed value is
 * seeded as `trusted = 1` baseline (preventing false account-takeover alerts on first sign-in).
 */
export async function observeKnownOrigin(
    db: D1DatabaseLike,
    kind: SecurityOriginKind,
    rawValue: string,
    options?: ObserveKnownOriginOptions,
): Promise<ObservedKnownOriginResult> {
    const value = clampString(rawValue, 160);
    if (!value) {
        return { isNew: false, trusted: false, seededBaseline: false };
    }
    const trustedVal = options?.trusted ? 1 : 0;

    try {
        const row = await buildObserveKnownOriginStmt(db, kind, value, options).first<{
            seen_count: number;
            trusted: number;
        }>();

        if (!row) {
            return { isNew: false, trusted: trustedVal === 1, seededBaseline: false };
        }
        const isNew = Number(row.seen_count) === 1;
        const trusted = Number(row.trusted) === 1;
        const seededBaseline = Boolean(options?.seedIfEmpty && !options?.trusted && isNew && trusted);
        return { isNew, trusted, seededBaseline };
    } catch {
        return { isNew: false, trusted: false, seededBaseline: false };
    }
}

/**
 * Deduplicates and executes multiple origin observations in a single D1 `db.batch()` round-trip.
 */
export async function observeKnownOriginsBatch(
    db: D1DatabaseLike,
    items: readonly BatchOriginObservationInput[],
): Promise<Map<string, ObservedKnownOriginResult>> {
    const results = new Map<string, ObservedKnownOriginResult>();
    if (items.length === 0) {
        return results;
    }

    const deduped = new Map<
        string,
        {
            kind: SecurityOriginKind;
            value: string;
            label?: string;
            trusted: boolean;
            seedIfEmpty: boolean;
            nowSec?: number;
        }
    >();

    for (const item of items) {
        const cleanValue = clampString(item.value, 160);
        if (!cleanValue) {
            continue;
        }
        const key = `${item.kind}\0${cleanValue}`;
        const prev = deduped.get(key);
        if (prev) {
            prev.trusted = prev.trusted || Boolean(item.trusted);
            prev.seedIfEmpty = prev.seedIfEmpty || Boolean(item.seedIfEmpty);
            if (!prev.label && item.label) {
                prev.label = item.label;
            }
        } else {
            deduped.set(key, {
                kind: item.kind,
                value: cleanValue,
                label: item.label,
                trusted: Boolean(item.trusted),
                seedIfEmpty: Boolean(item.seedIfEmpty),
                nowSec: item.nowSec,
            });
        }
    }

    const entries = Array.from(deduped.entries());
    if (entries.length === 0) {
        return results;
    }

    const stmts = entries.map(([, entry]) =>
        buildObserveKnownOriginStmt(db, entry.kind, entry.value, {
            label: entry.label,
            trusted: entry.trusted,
            seedIfEmpty: entry.seedIfEmpty,
            nowSec: entry.nowSec,
        }),
    );

    try {
        if (typeof db.batch === "function") {
            const batchRes = await db.batch<{ seen_count: number; trusted: number }>(stmts);
            for (let i = 0; i < entries.length; i++) {
                const entryPair = entries[i];
                if (!entryPair) {
                    continue;
                }
                const [key, entry] = entryPair;
                const row = batchRes[i]?.results?.[0];
                if (!row) {
                    results.set(key, {
                        isNew: false,
                        trusted: entry.trusted,
                        seededBaseline: false,
                    });
                    continue;
                }
                const isNew = Number(row.seen_count) === 1;
                const trusted = Number(row.trusted) === 1;
                const seededBaseline = Boolean(
                    entry.seedIfEmpty && !entry.trusted && isNew && trusted,
                );
                results.set(key, { isNew, trusted, seededBaseline });
            }
            return results;
        }

        for (let i = 0; i < entries.length; i++) {
            const entryPair = entries[i];
            const stmt = stmts[i];
            if (!entryPair || !stmt) {
                continue;
            }
            const [key, entry] = entryPair;
            const row = await stmt.first<{ seen_count: number; trusted: number }>();
            if (!row) {
                results.set(key, { isNew: false, trusted: entry.trusted, seededBaseline: false });
                continue;
            }
            const isNew = Number(row.seen_count) === 1;
            const trusted = Number(row.trusted) === 1;
            const seededBaseline = Boolean(entry.seedIfEmpty && !entry.trusted && isNew && trusted);
            results.set(key, { isNew, trusted, seededBaseline });
        }
    } catch {
        // Degrade gracefully when security tables are not yet migrated.
    }
    return results;
}

/**
 * Records an owner Discord sign-in event and evaluates country/ASN anomalies.
 * Because Better Auth's `session` table has no country/ASN columns, the first observed
 * `owner_country` and `owner_asn` rows are seeded as `trusted: true` baseline even after
 * the periodic cron has set `baseline_initialized = 1`.
 */
export async function recordOwnerSignInSecurity(
    env: EnvRecord,
    params: {
        discordId: string;
        net: RequestNetworkInfo;
        nowSec?: number;
        fetchImpl?: FetchLike;
    },
): Promise<{
    countryObs: ObservedKnownOriginResult | null;
    asnObs: ObservedKnownOriginResult | null;
    incidentTriggered: boolean;
}> {
    const { discordId, net, nowSec, fetchImpl } = params;

    await recordSecurityEvent(env, {
        occurredAtSec: nowSec,
        source: "auth",
        eventType: "owner_login_success",
        severity: "info",
        actorId: discordId,
        ipAddress: net.ipAddress,
        country: net.country,
        asn: net.asn,
        userAgent: net.userAgent,
        path: net.path,
        summary: `Bot owner ${discordId} signed in${net.country ? ` from ${net.country}` : ""}`,
    });

    const allowedCountries = readAllowedCountries(env);
    if (allowedCountries.length > 0 && net.country && !allowedCountries.includes(net.country)) {
        await reportSecurityIncident(
            env,
            {
                fingerprint: `auth:disallowed_country:${discordId}:${net.country}`,
                category: "account_takeover",
                severity: "high",
                title: `Owner login from disallowed country (${net.country})`,
                description: `Discord owner ${discordId} completed sign-in from ${net.country} (allowed: ${allowedCountries.join(", ")}).`,
                evidence: {
                    discord_id: discordId,
                    ip: net.ipAddress,
                    country: net.country,
                    asn: net.asn,
                    user_agent: net.userAgent,
                },
                nowSec,
                fetchImpl,
            },
            {
                source: "auth",
                eventType: "owner_disallowed_country",
                actorId: discordId,
                net,
                summary: `Owner login from disallowed country ${net.country}`,
            },
        );
        return { countryObs: null, asnObs: null, incidentTriggered: true };
    }

    const db = readD1Database(env);
    if (!db) {
        return { countryObs: null, asnObs: null, incidentTriggered: false };
    }

    const state = await readSecurityMonitorState(db);
    const isBootstrap = state.baseline_initialized === 0;
    const [countryObs, asnObs] = await Promise.all([
        net.country
            ? observeKnownOrigin(db, "owner_country", net.country, {
                  trusted: isBootstrap,
                  seedIfEmpty: true,
                  nowSec,
              })
            : Promise.resolve(null),
        net.asn
            ? observeKnownOrigin(db, "owner_asn", net.asn, {
                  trusted: isBootstrap,
                  seedIfEmpty: true,
                  nowSec,
              })
            : Promise.resolve(null),
    ]);

    const countryAlert = countryObs !== null && countryObs.isNew && !countryObs.trusted;
    const asnAlert = asnObs !== null && asnObs.isNew && !asnObs.trusted;

    if (state.baseline_initialized === 1 && (countryAlert || asnAlert)) {
        await upsertSecurityIncident(env, {
            fingerprint: countryAlert
                ? `auth:new_country:${discordId}:${net.country}`
                : `auth:new_asn:${discordId}:${net.asn}`,
            category: "account_takeover",
            severity: countryAlert ? "high" : "medium",
            title: countryAlert
                ? `Owner login from previously unseen country (${net.country})`
                : `Owner login from previously unseen ASN (${net.asn})`,
            description: `Discord owner ${discordId} signed in from an unrecognized network origin.`,
            evidence: {
                discord_id: discordId,
                ip: net.ipAddress,
                country: net.country,
                asn: net.asn,
                user_agent: net.userAgent,
            },
            nowSec,
            fetchImpl,
        });
        return { countryObs, asnObs, incidentTriggered: true };
    }

    return { countryObs, asnObs, incidentTriggered: false };
}

export async function setKnownOriginTrust(
    env: EnvRecord,
    kind: SecurityOriginKind,
    value: string,
    trusted: boolean,
    label?: string,
): Promise<boolean> {
    const db = readD1Database(env);
    const cleanValue = clampString(value, 160);
    if (!db || !cleanValue) {
        return false;
    }
    const nowSec = Math.floor(Date.now() / 1000);
    const cleanLabel = clampString(label, 120);
    await db
        .prepare(
            `INSERT INTO security_known_origins (
                kind, value, label, first_seen_at, last_seen_at, seen_count, trusted
            ) VALUES (?, ?, ?, ?, ?, 1, ?)
            ON CONFLICT(kind, value) DO UPDATE SET
                trusted = excluded.trusted,
                label = COALESCE(excluded.label, security_known_origins.label),
                last_seen_at = excluded.last_seen_at`,
        )
        .bind(kind, cleanValue, cleanLabel, nowSec, nowSec, trusted ? 1 : 0)
        .run();
    invalidateSecuritySnapshotCache();
    return true;
}

export async function deleteKnownOrigin(
    env: EnvRecord,
    kind: SecurityOriginKind,
    value: string,
): Promise<boolean> {
    const db = readD1Database(env);
    const cleanValue = clampString(value, 160);
    if (!db || !cleanValue) {
        return false;
    }
    const res = await db
        .prepare(`DELETE FROM security_known_origins WHERE kind = ? AND value = ?`)
        .bind(kind, cleanValue)
        .run();
    const deleted = Number(res.meta?.changes ?? 0) > 0;
    if (deleted) {
        invalidateSecuritySnapshotCache();
    }
    return deleted;
}
