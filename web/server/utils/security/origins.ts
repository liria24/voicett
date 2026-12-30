import { and, eq, sql } from "drizzle-orm";

import type { SecurityOriginKind } from "../../../shared/types/security";
import { securityKnownOrigins, securityMonitorState } from "../../databases/default";
import { executeDrizzleBatch, readAffectedRows, resolveAppDatabase, toAppDatabase } from "../d1";
import type { VoicettDatabase, VoicettDatabaseInput } from "../d1";
import type { EnvRecord } from "../env";
import type { FetchLike } from "../http-client";
import {
    clampString,
    emptyMonitorState,
    normalizeMonitorStateRow,
    readAllowedCountries,
} from "./config-mappers";
import { recordSecurityEvent, reportSecurityIncident, upsertSecurityIncident } from "./incidents";
import type { RequestNetworkInfo } from "./request";
import { invalidateSecuritySnapshotCache } from "./types";
import type {
    BatchOriginObservationInput,
    ObservedKnownOriginResult,
    ObserveKnownOriginOptions,
    SecurityMonitorStateRow,
} from "./types";

export async function readSecurityMonitorState(
    db: VoicettDatabaseInput,
): Promise<SecurityMonitorStateRow> {
    const appDb = toAppDatabase(db);
    const fallback = emptyMonitorState();
    try {
        const [row] = await appDb
            .select()
            .from(securityMonitorState)
            .where(eq(securityMonitorState.id, 1))
            .limit(1);
        return normalizeMonitorStateRow(row, fallback);
    } catch {
        return fallback;
    }
}

export async function writeSecurityMonitorState(
    db: VoicettDatabaseInput,
    state: SecurityMonitorStateRow,
): Promise<void> {
    const appDb = toAppDatabase(db);
    await appDb
        .insert(securityMonitorState)
        .values({
            id: 1,
            baselineInitialized: state.baseline_initialized,
            lastSessionCreatedAtMs: state.last_session_created_at_ms,
            lastSessionId: state.last_session_id,
            lastOauthClientCreatedAtMs: state.last_oauth_client_created_at_ms,
            lastGoPollAt: state.last_go_poll_at,
            lastGoBootId: state.last_go_boot_id,
            lastGoCountersJson: state.last_go_counters_json,
            lastInfraCheckAt: state.last_infra_check_at,
            lastScCheckAt: state.last_sc_check_at,
            lastFeedbackScanId: state.last_feedback_scan_id,
            consecutiveDownMinutes: state.consecutive_down_minutes,
            consecutiveDisconnectedMinutes: state.consecutive_disconnected_minutes,
        })
        .onConflictDoUpdate({
            target: securityMonitorState.id,
            set: {
                baselineInitialized: sql`excluded.baseline_initialized`,
                lastSessionCreatedAtMs: sql`excluded.last_session_created_at_ms`,
                lastSessionId: sql`excluded.last_session_id`,
                lastOauthClientCreatedAtMs: sql`excluded.last_oauth_client_created_at_ms`,
                lastGoPollAt: sql`excluded.last_go_poll_at`,
                lastGoBootId: sql`excluded.last_go_boot_id`,
                lastGoCountersJson: sql`excluded.last_go_counters_json`,
                lastInfraCheckAt: sql`excluded.last_infra_check_at`,
                lastScCheckAt: sql`excluded.last_sc_check_at`,
                lastFeedbackScanId: sql`excluded.last_feedback_scan_id`,
                consecutiveDownMinutes: sql`excluded.consecutive_down_minutes`,
                consecutiveDisconnectedMinutes: sql`excluded.consecutive_disconnected_minutes`,
            },
        });
}

export function knownOriginBatchKey(kind: SecurityOriginKind, rawValue: string): string | null {
    const clean = clampString(rawValue, 160);
    return clean ? `${kind}\0${clean}` : null;
}

function buildObserveKnownOriginQuery(
    db: VoicettDatabase,
    kind: SecurityOriginKind,
    cleanValue: string,
    options?: ObserveKnownOriginOptions,
) {
    const nowSec = options?.nowSec ?? Math.floor(Date.now() / 1000);
    const label = clampString(options?.label, 120);
    const trustedVal = options?.trusted ? 1 : 0;
    const seedIfEmptyVal = options?.seedIfEmpty ? 1 : 0;

    return db
        .insert(securityKnownOrigins)
        .values({
            kind,
            value: cleanValue,
            label,
            firstSeenAt: nowSec,
            lastSeenAt: nowSec,
            seenCount: 1,
            trusted: sql<number>`CASE
                WHEN ${trustedVal} = 1 THEN 1
                WHEN ${seedIfEmptyVal} = 1 AND NOT EXISTS (
                    SELECT 1 FROM ${securityKnownOrigins} WHERE ${securityKnownOrigins.kind} = ${kind} LIMIT 1
                ) THEN 1
                ELSE 0
            END`,
        })
        .onConflictDoUpdate({
            target: [securityKnownOrigins.kind, securityKnownOrigins.value],
            set: {
                lastSeenAt: sql`excluded.last_seen_at`,
                seenCount: sql`${securityKnownOrigins.seenCount} + 1`,
                label: sql`COALESCE(excluded.label, ${securityKnownOrigins.label})`,
                trusted: sql`MAX(${securityKnownOrigins.trusted}, excluded.trusted)`,
            },
        })
        .returning({
            seenCount: securityKnownOrigins.seenCount,
            trusted: securityKnownOrigins.trusted,
        });
}

/**
 * Atomic 1-round-trip origin observation using INSERT ... ON CONFLICT DO UPDATE RETURNING.
 * When `seedIfEmpty` is true and no rows exist yet for `kind`, the first observed value is
 * seeded as `trusted = 1` baseline (preventing false account-takeover alerts on first sign-in).
 */
export async function observeKnownOrigin(
    db: VoicettDatabaseInput,
    kind: SecurityOriginKind,
    rawValue: string,
    options?: ObserveKnownOriginOptions,
): Promise<ObservedKnownOriginResult> {
    const value = clampString(rawValue, 160);
    if (!value) {
        return { isNew: false, trusted: false, seededBaseline: false };
    }
    const appDb = toAppDatabase(db);
    const trustedVal = options?.trusted ? 1 : 0;

    try {
        const [row] = await buildObserveKnownOriginQuery(appDb, kind, value, options);
        if (!row) {
            return { isNew: false, trusted: trustedVal === 1, seededBaseline: false };
        }
        const isNew = Number(row.seenCount) === 1;
        const trusted = Number(row.trusted) === 1;
        const seededBaseline = Boolean(
            options?.seedIfEmpty && !options?.trusted && isNew && trusted,
        );
        return { isNew, trusted, seededBaseline };
    } catch {
        return { isNew: false, trusted: false, seededBaseline: false };
    }
}

/**
 * Deduplicates and executes multiple origin observations in a single D1 `db.batch()` round-trip.
 */
export async function observeKnownOriginsBatch(
    db: VoicettDatabaseInput,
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

    const appDb = toAppDatabase(db);
    const queries = entries.map(([, entry]) =>
        buildObserveKnownOriginQuery(appDb, entry.kind, entry.value, {
            label: entry.label,
            trusted: entry.trusted,
            seedIfEmpty: entry.seedIfEmpty,
            nowSec: entry.nowSec,
        }),
    );

    try {
        const batchRes = (await executeDrizzleBatch(appDb, queries)) as Array<
            Array<{ seenCount: number; trusted: number }> | undefined
        >;
        for (let i = 0; i < entries.length; i++) {
            const entryPair = entries[i];
            if (!entryPair) {
                continue;
            }
            const [key, entry] = entryPair;
            const row = batchRes[i]?.[0];
            if (!row) {
                results.set(key, {
                    isNew: false,
                    trusted: entry.trusted,
                    seededBaseline: false,
                });
                continue;
            }
            const isNew = Number(row.seenCount) === 1;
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

    const db = resolveAppDatabase(env);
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
    const db = resolveAppDatabase(env);
    const cleanValue = clampString(value, 160);
    if (!db || !cleanValue) {
        return false;
    }
    const nowSec = Math.floor(Date.now() / 1000);
    const cleanLabel = clampString(label, 120);
    await db
        .insert(securityKnownOrigins)
        .values({
            kind,
            value: cleanValue,
            label: cleanLabel,
            firstSeenAt: nowSec,
            lastSeenAt: nowSec,
            seenCount: 1,
            trusted: trusted ? 1 : 0,
        })
        .onConflictDoUpdate({
            target: [securityKnownOrigins.kind, securityKnownOrigins.value],
            set: {
                trusted: sql`excluded.trusted`,
                label: sql`COALESCE(excluded.label, ${securityKnownOrigins.label})`,
                lastSeenAt: sql`excluded.last_seen_at`,
            },
        });
    invalidateSecuritySnapshotCache();
    return true;
}

export async function deleteKnownOrigin(
    env: EnvRecord,
    kind: SecurityOriginKind,
    value: string,
): Promise<boolean> {
    const db = resolveAppDatabase(env);
    const cleanValue = clampString(value, 160);
    if (!db || !cleanValue) {
        return false;
    }
    const res = await db
        .delete(securityKnownOrigins)
        .where(
            and(eq(securityKnownOrigins.kind, kind), eq(securityKnownOrigins.value, cleanValue)),
        );
    const deleted = readAffectedRows(res) > 0;
    if (deleted) {
        invalidateSecuritySnapshotCache();
    }
    return deleted;
}
