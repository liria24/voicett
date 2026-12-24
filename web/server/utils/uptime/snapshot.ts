import { asc, gte } from "drizzle-orm";

import type {
    AdminUptimeBucket,
    AdminUptimeResponse,
    PublicServiceStatus,
    UptimeStatus,
    UptimeWindow,
} from "../../../shared/types/voicett";
import { uptimeHourly } from "../../databases/default";
import { toAppDatabase } from "../d1";
import type { VoicettDatabaseInput } from "../d1";
import type { MinuteCheckStatus } from "./probe";

interface NormalizedHourlyRow {
    hourUnix: number;
    totalMinutes: number;
    operationalMinutes: number;
    degradedMinutes: number;
    downMinutes: number;
    restartCount: number;
    firstMinuteUnix: number;
}

const ADMIN_UPTIME_CACHE_TTL_MS = 30_000;
const adminUptimeCache = new Map<UptimeWindow, { value: AdminUptimeResponse; expiresAt: number }>();

export function clearAdminUptimeCache(): void {
    adminUptimeCache.clear();
}

export function resetAdminUptimeCacheForTest(): void {
    adminUptimeCache.clear();
}

export function classifyD1Bucket(
    totalMinutes: number,
    operationalMinutes: number,
    degradedMinutes: number,
    downMinutes: number,
    isDaily: boolean,
): { status: UptimeStatus; uptimePct: number; downtimeMinutes: number } {
    if (totalMinutes <= 0) {
        return { status: "no_data", uptimePct: 0, downtimeMinutes: 0 };
    }

    const clampedOnline = Math.min(totalMinutes, Math.max(0, operationalMinutes));
    const clampedDegraded = Math.max(0, degradedMinutes);
    const clampedDown = Math.max(0, downMinutes);
    const interrupted = Math.min(totalMinutes, clampedDegraded + clampedDown);

    if (interrupted === 0) {
        return { status: "operational", uptimePct: 100, downtimeMinutes: 0 };
    }

    const rawPct = Math.round((clampedOnline / totalMinutes) * 10000) / 100;
    const uptimePct = Math.min(99.99, Math.max(0, rawPct));

    if (!isDaily) {
        // Hourly bar (72h): strictly green only at 100%, red on any confirmed outage, amber on restart/degraded.
        const status: UptimeStatus = clampedDown > 0 ? "down" : "degraded";
        return { status, uptimePct, downtimeMinutes: interrupted };
    }

    // Daily bar (30d / 90d): strictly green only at 100%, red on confirmed outage dropping below 99.0%, else amber.
    const status: UptimeStatus = clampedDown > 0 && uptimePct < 99.0 ? "down" : "degraded";
    return { status, uptimePct, downtimeMinutes: interrupted };
}

function formatUtcDay(unixSeconds: number): string {
    return new Date(unixSeconds * 1000).toISOString().slice(0, 10);
}

function formatUtcIso(unixSeconds: number): string {
    return new Date(unixSeconds * 1000).toISOString().replace(/\.\d{3}Z$/, "Z");
}

/**
 * Builds an immutable uptime history snapshot strictly from finalized D1 rows.
 * Because expected minutes equal finalized probe counts rather than elapsed seconds,
 * values never flicker depending on which second of the minute a user refreshes.
 */
export async function queryD1UptimeSnapshot(
    db: VoicettDatabaseInput,
    window: UptimeWindow,
    nowMs = Date.now(),
): Promise<AdminUptimeResponse> {
    const appDb = toAppDatabase(db);
    const nowSec = Math.floor(nowMs / 1000);
    const nowDate = new Date(nowSec * 1000);

    let sinceUnix: number;
    let bucketSecs: number;
    let numBuckets: number;
    let isDaily: boolean;

    if (window === "30d" || window === "90d") {
        isDaily = true;
        numBuckets = window === "30d" ? 30 : 90;
        bucketSecs = 86400;
        const todayStartSec = Math.floor(
            Date.UTC(nowDate.getUTCFullYear(), nowDate.getUTCMonth(), nowDate.getUTCDate()) / 1000,
        );
        sinceUnix = todayStartSec - (numBuckets - 1) * 86400;
    } else {
        isDaily = false;
        numBuckets = 72;
        bucketSecs = 3600;
        const curHourStart = Math.floor(nowSec / 3600) * 3600;
        sinceUnix = curHourStart - (numBuckets - 1) * 3600;
    }

    const [earliestRows, hourlyRows] = await appDb.batch([
        appDb
            .select({ earliest: uptimeHourly.firstMinuteUnix })
            .from(uptimeHourly)
            .orderBy(asc(uptimeHourly.hourUnix))
            .limit(1),
        appDb
            .select({
                hourUnix: uptimeHourly.hourUnix,
                totalMinutes: uptimeHourly.totalMinutes,
                operationalMinutes: uptimeHourly.operationalMinutes,
                degradedMinutes: uptimeHourly.degradedMinutes,
                downMinutes: uptimeHourly.downMinutes,
                restartCount: uptimeHourly.restartCount,
                firstMinuteUnix: uptimeHourly.firstMinuteUnix,
            })
            .from(uptimeHourly)
            .where(gte(uptimeHourly.hourUnix, sinceUnix))
            .orderBy(asc(uptimeHourly.hourUnix)),
    ]);

    const hourMap = new Map<number, NormalizedHourlyRow>();
    for (const row of hourlyRows) {
        hourMap.set(Number(row.hourUnix), {
            hourUnix: Number(row.hourUnix),
            totalMinutes: Number(row.totalMinutes),
            operationalMinutes: Number(row.operationalMinutes),
            degradedMinutes: Number(row.degradedMinutes),
            downMinutes: Number(row.downMinutes),
            restartCount: Number(row.restartCount ?? 0),
            firstMinuteUnix: Number(row.firstMinuteUnix),
        });
    }

    const buckets: AdminUptimeBucket[] = [];
    let totalExpected = 0;
    let totalOnline = 0;
    let totalDowntime = 0;

    for (let i = 0; i < numBuckets; i++) {
        const bStart = sinceUnix + i * bucketSecs;
        const bEnd = bStart + bucketSecs;

        let expMins = 0;
        let onMins = 0;
        let degMins = 0;
        let downMins = 0;
        let restarts = 0;

        for (let h = bStart; h < bEnd; h += 3600) {
            const row = hourMap.get(h);
            if (!row || row.totalMinutes <= 0) {
                continue;
            }
            expMins += row.totalMinutes;
            onMins += row.operationalMinutes;
            degMins += row.degradedMinutes;
            downMins += row.downMinutes;
            restarts += row.restartCount;
        }

        const classified = classifyD1Bucket(expMins, onMins, degMins, downMins, isDaily);
        if (expMins > 0) {
            totalExpected += expMins;
            totalOnline += Math.min(expMins, onMins);
            totalDowntime += classified.downtimeMinutes;
        }

        buckets.push({
            start_unix: bStart,
            end_unix: bEnd,
            label: isDaily ? formatUtcDay(bStart) : formatUtcIso(bStart),
            status: classified.status,
            uptime_pct: classified.uptimePct,
            online_minutes: Math.min(expMins, onMins),
            expected_minutes: expMins,
            downtime_minutes: classified.downtimeMinutes,
            degraded_minutes: degMins,
            down_minutes: downMins,
            restart_count: restarts,
        });
    }

    const hasData = totalExpected > 0;
    let overallPct = 0;
    if (hasData) {
        if (totalDowntime === 0) {
            overallPct = 100;
        } else {
            const rawOverall = Math.round((totalOnline / totalExpected) * 10000) / 100;
            overallPct = Math.min(99.99, Math.max(0, rawOverall));
        }
    }

    const earliest = Number(earliestRows[0]?.earliest ?? 0);
    const trackedSince =
        Number.isFinite(earliest) && earliest > 0 ? formatUtcIso(earliest) : undefined;

    return {
        timestamp: formatUtcIso(nowSec),
        window,
        overall_pct: overallPct,
        has_data: hasData,
        ...(trackedSince ? { tracked_since: trackedSince } : {}),
        total_downtime_minutes: totalDowntime,
        buckets,
    };
}

export function monitorStatusToPublicStatus(status: MinuteCheckStatus): PublicServiceStatus {
    if (status === "down") {
        return "outage";
    }
    if (status === "degraded") {
        return "degraded";
    }
    return "operational";
}

/**
 * Short-TTL per-isolate cache wrapper over `queryD1UptimeSnapshot` so 30s admin dashboard
 * polling avoids repeated 90d D1 range scans while still honoring explicit `?refresh=1`.
 */
export async function queryCachedAdminUptimeSnapshot(
    db: VoicettDatabaseInput,
    window: UptimeWindow,
    options?: { refresh?: boolean; nowMs?: number },
): Promise<AdminUptimeResponse> {
    const nowMs = options?.nowMs ?? Date.now();
    if (!options?.refresh) {
        const hit = adminUptimeCache.get(window);
        if (hit && hit.expiresAt > nowMs) {
            return hit.value;
        }
    }
    const snapshot = await queryD1UptimeSnapshot(db, window, nowMs);
    adminUptimeCache.set(window, {
        value: snapshot,
        expiresAt: nowMs + ADMIN_UPTIME_CACHE_TTL_MS,
    });
    return snapshot;
}
