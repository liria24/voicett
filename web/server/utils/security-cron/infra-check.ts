import { and, eq, inArray } from "drizzle-orm";

import { securityIncidents } from "../../databases/default";
import type { VoicettDatabase } from "../d1";
import type { EnvRecord } from "../env";
import { fetchRailwayCostSnapshot } from "../railway-client";
import {
    readRailwayMemoryPressureMiB,
    readRailwayMonthlyThresholdConfig,
    resolveOpenIncidentsByFingerprint,
} from "../security-store";
import type { FetchLike } from "../voicett/transport";
import { RESTART_LOOP_WINDOW_SEC } from "./types";
import type { TriggerFn } from "./types";
import { countRecentRestarts } from "./uptime-check";

async function listOpenInfraFingerprints(db: VoicettDatabase): Promise<Set<string>> {
    try {
        const rows = await db
            .select({ fingerprint: securityIncidents.fingerprint })
            .from(securityIncidents)
            .where(
                and(
                    eq(securityIncidents.category, "infra_anomaly"),
                    inArray(securityIncidents.status, ["open", "acknowledged"]),
                ),
            );
        return new Set(rows.map((r) => r.fingerprint));
    } catch {
        return new Set();
    }
}

export async function checkRailwayAnomalies(params: {
    db: VoicettDatabase;
    env: EnvRecord;
    nowSec: number;
    fetchImpl?: FetchLike;
    waitUntil?: (promise: Promise<unknown>) => void;
    trigger: TriggerFn;
}): Promise<number> {
    const { db, env, nowSec, fetchImpl, waitUntil, trigger } = params;
    let resolved = 0;

    try {
        const [railway, openInfraFps] = await Promise.all([
            fetchRailwayCostSnapshot(env, {
                range: "24h",
                includeMetrics: true,
                fetchImpl,
                waitUntil,
            }),
            listOpenInfraFingerprints(db),
        ]);

        if (openInfraFps.has("uptime:restart_loop")) {
            const recentRestarts = await countRecentRestarts(db, nowSec - RESTART_LOOP_WINDOW_SEC);
            if (recentRestarts === 0) {
                resolved += await resolveOpenIncidentsByFingerprint(
                    env,
                    "uptime:restart_loop",
                    "No additional restarts observed over the past 30 minutes.",
                    { nowSec, fetchImpl },
                );
            }
        }

        if (!railway.available) {
            return resolved;
        }

        const { threshold: configuredThreshold, explicit: hasExplicitThreshold } =
            readRailwayMonthlyThresholdConfig(env);
        const includedCredit = railway.billing?.included_credit_usd ?? null;
        // Respect an explicit operator threshold override; otherwise default to warning at 90% of included credit.
        const effectiveThreshold =
            !hasExplicitThreshold && includedCredit !== null && includedCredit > 0
                ? Math.min(configuredThreshold, includedCredit * 0.9)
                : configuredThreshold;
        const meteredMonthlyUsd = railway.metered_monthly_usd ?? railway.estimated_monthly_usd;
        const meteredCycleUsd = railway.metered_cycle_usd ?? railway.current_cycle_usd;

        if (meteredMonthlyUsd >= effectiveThreshold) {
            await trigger(
                {
                    fingerprint: "railway:cost_threshold",
                    category: "infra_anomaly",
                    severity: "medium",
                    title: `Railway metered spend $${meteredMonthlyUsd.toFixed(2)}/mo exceeds threshold`,
                    description: `Projected monthly Railway metered spend ($${meteredMonthlyUsd.toFixed(2)}; billed estimate: $${railway.estimated_monthly_usd.toFixed(2)}) exceeded $${effectiveThreshold.toFixed(2)} threshold (current cycle usage: $${meteredCycleUsd.toFixed(2)}).`,
                    evidence: {
                        metered_monthly_usd: meteredMonthlyUsd,
                        estimated_monthly_usd: railway.estimated_monthly_usd,
                        metered_cycle_usd: meteredCycleUsd,
                        current_cycle_usd: railway.current_cycle_usd,
                        threshold_usd: Number(effectiveThreshold.toFixed(2)),
                    },
                },
                { source: "infra", eventType: "railway_cost_spike" },
            );
        } else if (openInfraFps.has("railway:cost_threshold")) {
            resolved += await resolveOpenIncidentsByFingerprint(
                env,
                "railway:cost_threshold",
                "Railway metered spend returned below threshold.",
                { nowSec, fetchImpl },
            );
        }

        const memSeries = railway.metrics.find((m) => m.measurement === "MEMORY_USAGE_GB");
        if (memSeries && memSeries.points.length > 0) {
            const thresholdMiB = readRailwayMemoryPressureMiB(env);
            const thresholdGb = thresholdMiB / 1024;
            const latestPoint = memSeries.points.at(-1);
            const prevPoint =
                memSeries.points.length >= 2 ? (memSeries.points.at(-2) ?? null) : null;
            let peakVal = 0;
            for (const pt of memSeries.points) {
                if (pt.value > peakVal) {
                    peakVal = pt.value;
                }
            }
            const sustainedPressure =
                latestPoint !== undefined &&
                latestPoint.value >= thresholdGb &&
                (prevPoint === null || prevPoint.value >= thresholdGb);
            if (sustainedPressure && latestPoint) {
                const latestMiB = Math.round(latestPoint.value * 1024);
                await trigger(
                    {
                        fingerprint: "railway:memory_pressure",
                        category: "infra_anomaly",
                        severity: "high",
                        title: `Railway container memory pressure (${latestMiB} MiB)`,
                        description: `Sustained container cgroup memory usage (${latestMiB} MiB, including active TTS workers and page cache) exceeded the ${thresholdMiB} MiB threshold.`,
                        evidence: {
                            latest_mib: latestMiB,
                            peak_mib: Math.round(peakVal * 1024),
                            threshold_mib: thresholdMiB,
                        },
                    },
                    { source: "infra", eventType: "railway_memory_pressure" },
                );
            } else if (
                latestPoint &&
                latestPoint.value < thresholdGb &&
                openInfraFps.has("railway:memory_pressure")
            ) {
                resolved += await resolveOpenIncidentsByFingerprint(
                    env,
                    "railway:memory_pressure",
                    "Railway container memory usage returned below pressure threshold.",
                    { nowSec, fetchImpl },
                );
            }
        }

        const latestDeploy = railway.latest_deployment;
        if (
            latestDeploy &&
            (latestDeploy.status === "FAILED" || latestDeploy.status === "CRASHED")
        ) {
            const deployFp = `railway:deploy:${latestDeploy.id}`;
            if (!openInfraFps.has(deployFp)) {
                await trigger(
                    {
                        fingerprint: deployFp,
                        category: "infra_anomaly",
                        severity: "high",
                        title: `Railway deployment ${latestDeploy.status.toLowerCase()}`,
                        description: `Latest Railway deployment (${latestDeploy.id}) ended with status ${latestDeploy.status}.`,
                        evidence: {
                            deployment_id: latestDeploy.id,
                            status: latestDeploy.status,
                            created_at: latestDeploy.created_at,
                        },
                    },
                    { source: "infra", eventType: "railway_deploy_failed" },
                );
            }
        }
    } catch {
        // Non-fatal if Railway GraphQL is unconfigured or unavailable.
    }

    return resolved;
}
