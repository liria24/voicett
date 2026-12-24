import type {
    GoAdminSecurityResponse,
    GoSecurityCounters,
    SecurityIncidentSeverity,
} from "../../shared/types/security";
import { assessPromptInjection } from "../../shared/utils/prompt-injection";
import { mergeAndDeduplicateSecurityAlerts } from "../../shared/utils/security-alerts";
import { type EnvRecord, isRecord } from "./env";
import {
    fetchSourceControlPackagesSnapshot,
    readCachedSourceControlPackagesSnapshot,
} from "./package-audit";
import { fetchRailwayCostSnapshot } from "./railway-client";
import {
    type BatchOriginObservationInput,
    knownOriginBatchKey,
    observeKnownOriginsBatch,
    readRailwayMemoryPressureMiB,
    readRailwayMonthlyThreshold,
    readSecurityMonitorState,
    type ReportEventMeta,
    reportSecurityIncident,
    resolveOpenIncidentsByFingerprint,
    type SecurityIncidentInput,
    type SecurityMonitorStateRow,
    writeSecurityMonitorState,
} from "./security-store";
import {
    fetchSourceControlSnapshot,
    readCachedSourceControlSnapshot,
} from "./source-control-client";
import {
    type D1DatabaseLike,
    readD1Database,
    type RunUptimeCronResult,
} from "./uptime-monitor";
import {
    type FetchLike,
    fetchVoicettFeedback,
    fetchVoicettSecurity,
} from "./voicett-client";

const GO_POLL_INTERVAL_SEC = 5 * 60;
const INFRA_CHECK_INTERVAL_SEC = 15 * 60;
const SC_CHECK_INTERVAL_SEC = 30 * 60;
const RESTART_LOOP_WINDOW_SEC = 30 * 60;
const RESTART_LOOP_THRESHOLD = 3;
const CONSECUTIVE_DOWN_THRESHOLD = 2;
const CONSECUTIVE_DISCONNECTED_THRESHOLD = 3;
const RATE_LIMIT_SPIKE_THRESHOLD = 20;
const RATE_LIMIT_SCAN_WINDOW_MS = 65_000;
const AUTH_SCAN_BATCH_LIMIT = 50;
const AUTH_SAME_MS_EXTRA_PAGES = 5;
const MAX_NOTIFICATIONS_PER_TICK = 5;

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

export interface RunSecurityCronOptions {
    scheduledTimeMs?: number;
    nowFn?: () => number;
    uptimeResult?: RunUptimeCronResult;
    fetchImpl?: FetchLike;
    waitUntil?: (promise: Promise<unknown>) => void;
    botSecurityLoader?: (env: EnvRecord) => Promise<GoAdminSecurityResponse>;
}

export interface RunSecurityCronResult {
    ran: boolean;
    skipped?: "no_db";
    incidentsTriggered: number;
    incidentsResolved: number;
}

type TriggerFn = (
    input: SecurityIncidentInput,
    eventMeta: ReportEventMeta,
) => Promise<void>;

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

function parseCountersJson(raw: string | null): GoSecurityCounters | null {
    if (!raw) {
        return null;
    }
    try {
        const parsed: unknown = JSON.parse(raw);
        if (!isRecord(parsed)) {
            return null;
        }
        return {
            dm_rejected: Number(parsed.dm_rejected ?? 0),
            permission_denied: Number(parsed.permission_denied ?? 0),
            feedback_cooldown_hits: Number(parsed.feedback_cooldown_hits ?? 0),
            dict_invalid_regex: Number(parsed.dict_invalid_regex ?? 0),
            dict_mutations: Number(parsed.dict_mutations ?? 0),
            guild_joins: Number(parsed.guild_joins ?? 0),
            guild_leaves: Number(parsed.guild_leaves ?? 0),
            tts_enqueue_errors: Number(parsed.tts_enqueue_errors ?? 0),
            http_auth_failures: Number(parsed.http_auth_failures ?? 0),
            http_static_bearer_uses: Number(parsed.http_static_bearer_uses ?? 0),
            http_not_found_probes: Number(parsed.http_not_found_probes ?? 0),
        };
    } catch {
        return null;
    }
}

function counterDelta(current: number, previous: number | undefined, sameBoot: boolean): number {
    if (!sameBoot || previous === undefined || current < previous) {
        return Math.max(0, current);
    }
    return Math.max(0, current - previous);
}

/**
 * Executes layered periodic security detection inside Cloudflare Workers' scheduled cron:
 * - Every minute: uptime outage/restart-loop tracking + D1 Better Auth session/OAuth/rate_limit checks
 * - Every 5 minutes: in-memory Go /v1/admin/security counter deltas (+ conditional /feedback scan only when new feedback arrived or boot_id changed, preserving idle SQLite page-cache eviction)
 * - Every 15 minutes: Railway spend/memory/deploy anomaly checks
 * - Every 30 minutes: cache-first multi-repo GitHub Security Alerts + OSV.dev check (0 registry lookups)
 */
export async function runSecurityCronChecks(
    env: EnvRecord,
    options?: RunSecurityCronOptions,
): Promise<RunSecurityCronResult> {
    const db = readD1Database(env);
    if (!db) {
        return { ran: false, skipped: "no_db", incidentsTriggered: 0, incidentsResolved: 0 };
    }

    const nowMs = options?.scheduledTimeMs ?? (options?.nowFn ?? Date.now)();
    const nowSec = Math.floor(nowMs / 1000);
    const state = await readSecurityMonitorState(db);
    let stateChanged = false;
    let incidentsTriggered = 0;
    let incidentsResolved = 0;
    let notificationsSentThisTick = 0;

    const trigger: TriggerFn = async (input, eventMeta) => {
        const res = await reportSecurityIncident(
            env,
            {
                ...input,
                nowSec,
                notify: notificationsSentThisTick < MAX_NOTIFICATIONS_PER_TICK,
                fetchImpl: options?.fetchImpl,
            },
            eventMeta,
        );
        if (res.notified) {
            notificationsSentThisTick += 1;
        }
        incidentsTriggered += 1;
    };

    // 1. Uptime outage / Discord disconnection / restart loop detection (every minute)
    if (options?.uptimeResult?.recorded) {
        const prevDown = state.consecutive_down_minutes;
        const prevDisc = state.consecutive_disconnected_minutes;
        const status = options.uptimeResult.status;
        const reason = options.uptimeResult.reason;

        if (status === "down") {
            state.consecutive_down_minutes += 1;
            state.consecutive_disconnected_minutes = 0;
            if (state.consecutive_down_minutes >= CONSECUTIVE_DOWN_THRESHOLD) {
                await trigger(
                    {
                        fingerprint: "uptime:outage",
                        category: "infra_anomaly",
                        severity: "critical",
                        title: `voicett bot is down (${state.consecutive_down_minutes} consecutive minutes)`,
                        description: `Health probe failed consecutively (${reason ?? "unreachable"}). Check Railway deployment and container logs.`,
                        evidence: {
                            reason: reason ?? "unreachable",
                            consecutive_minutes: state.consecutive_down_minutes,
                        },
                    },
                    { source: "infra", eventType: "uptime_outage" },
                );
            }
        } else {
            if (prevDown >= CONSECUTIVE_DOWN_THRESHOLD) {
                incidentsResolved += await resolveOpenIncidentsByFingerprint(
                    env,
                    "uptime:outage",
                    "Bot health probe recovered.",
                    { nowSec, fetchImpl: options.fetchImpl },
                );
            }
            state.consecutive_down_minutes = 0;

            if (status === "degraded" && reason === "discord_disconnected") {
                state.consecutive_disconnected_minutes += 1;
                if (state.consecutive_disconnected_minutes >= CONSECUTIVE_DISCONNECTED_THRESHOLD) {
                    await trigger(
                        {
                            fingerprint: "uptime:discord_disconnected",
                            category: "infra_anomaly",
                            severity: "high",
                            title: `Discord gateway disconnected (${state.consecutive_disconnected_minutes}m)`,
                            description:
                                "HTTP health endpoint responded, but the Discord bot module reported disconnected state.",
                            evidence: {
                                consecutive_minutes: state.consecutive_disconnected_minutes,
                            },
                        },
                        { source: "infra", eventType: "discord_disconnected" },
                    );
                }
            } else {
                if (prevDisc >= CONSECUTIVE_DISCONNECTED_THRESHOLD) {
                    incidentsResolved += await resolveOpenIncidentsByFingerprint(
                        env,
                        "uptime:discord_disconnected",
                        "Discord gateway connectivity recovered.",
                        { nowSec, fetchImpl: options.fetchImpl },
                    );
                }
                state.consecutive_disconnected_minutes = 0;
            }

            if (reason === "restart") {
                const restartCount = await countRecentRestarts(
                    db,
                    nowSec - RESTART_LOOP_WINDOW_SEC,
                );
                if (restartCount >= RESTART_LOOP_THRESHOLD) {
                    await trigger(
                        {
                            fingerprint: "uptime:restart_loop",
                            category: "infra_anomaly",
                            severity: "high",
                            title: `Bot restart loop detected (${restartCount} restarts in 30m)`,
                            description:
                                "Multiple boot_id transitions observed within 30 minutes. Possible OOM crash loop or DoS impact.",
                            evidence: {
                                restarts_30m: restartCount,
                                boot_id: options.uptimeResult.bootId ?? undefined,
                            },
                        },
                        { source: "infra", eventType: "restart_loop" },
                    );
                }
            }
        }

        if (
            state.consecutive_down_minutes !== prevDown ||
            state.consecutive_disconnected_minutes !== prevDisc
        ) {
            stateChanged = true;
        }
    }

    // 2. Better Auth D1 tables: session, oauth_client (MCP DCR), rate_limit (every minute)
    if (await checkBetterAuthTables(db, state, nowMs, nowSec, trigger)) {
        stateChanged = true;
    }

    // 3. Go backend security counters + conditional /feedback prompt-injection scan (every 5 minutes)
    const botKnownDown = options?.uptimeResult?.status === "down";
    if (!botKnownDown && nowSec - state.last_go_poll_at >= GO_POLL_INTERVAL_SEC) {
        state.last_go_poll_at = nowSec;
        stateChanged = true;

        const botSec = await (
            options?.botSecurityLoader
                ? options.botSecurityLoader(env)
                : fetchVoicettSecurity(env, {
                      fetchImpl: options?.fetchImpl,
                      refresh: true,
                  })
        ).catch(() => null);

        if (botSec) {
            const isInitialGoPoll = state.last_go_counters_json === null;
            const bootChanged = Boolean(
                state.last_go_boot_id &&
                    botSec.boot_id &&
                    state.last_go_boot_id !== botSec.boot_id,
            );

            await evaluateGoSecurityDelta(botSec, state, trigger);
            state.last_go_boot_id = botSec.boot_id ?? null;
            state.last_go_counters_json = JSON.stringify(botSec.counters);

            // Preserve #26 idle SQLite / page-cache optimizations: /v1/admin/security is pure
            // in-memory, whereas /v1/admin/feedback opens voicett.db and faults pages back into
            // cgroup file cache. Only fetch /v1/admin/feedback on initial poll, after a boot_id
            // transition, or when Tracker.LatestFeedbackID advances past last_feedback_scan_id.
            const latestFeedbackId = Number(botSec.latest_feedback_id ?? 0);
            const shouldScanFeedback =
                isInitialGoPoll ||
                bootChanged ||
                latestFeedbackId > state.last_feedback_scan_id;

            if (shouldScanFeedback) {
                const feedbackRes = await fetchVoicettFeedback(env, "open", 50, {
                    fetchImpl: options?.fetchImpl,
                    refresh: true,
                }).catch(() => null);

                if (feedbackRes) {
                    let maxId = state.last_feedback_scan_id;
                    for (const item of feedbackRes.items) {
                        if (item.id <= state.last_feedback_scan_id) {
                            continue;
                        }
                        if (item.id > maxId) {
                            maxId = item.id;
                        }
                        const assessment = assessPromptInjection(
                            item.message,
                            item.user_name,
                            item.guild_name,
                        );
                        if (assessment.risk_level === "medium" || assessment.risk_level === "high") {
                            const sev: SecurityIncidentSeverity =
                                assessment.risk_level === "high" ? "high" : "medium";
                            await trigger(
                                {
                                    fingerprint: `feedback:prompt_injection:${item.id}`,
                                    category: "prompt_injection",
                                    severity: sev,
                                    title: `Suspicious prompt injection in feedback #${item.id}`,
                                    description: `User feedback #${item.id} triggered indirect prompt injection heuristics (${assessment.signals.join(", ")}). Review carefully before allowing MCP tools to process it.`,
                                    evidence: {
                                        feedback_id: item.id,
                                        guild_id: item.guild_id,
                                        user_id: item.user_id,
                                        risk_level: assessment.risk_level,
                                        score: assessment.score,
                                        signals: assessment.signals,
                                    },
                                },
                                {
                                    source: "bot",
                                    eventType: "feedback_prompt_injection",
                                    actorId: item.user_id,
                                    summary: `Feedback #${item.id} flagged for prompt injection (${assessment.risk_level})`,
                                },
                            );
                        }
                    }
                    if (maxId > state.last_feedback_scan_id) {
                        state.last_feedback_scan_id = maxId;
                    }
                }
            }
        }
    }

    // 4. Railway spend / memory / deployment anomaly check + restart_loop auto-resolve (every 15 minutes)
    if (nowSec - state.last_infra_check_at >= INFRA_CHECK_INTERVAL_SEC) {
        state.last_infra_check_at = nowSec;
        stateChanged = true;
        try {
            const [railway, openInfraFps] = await Promise.all([
                fetchRailwayCostSnapshot(env, {
                    range: "24h",
                    includeMetrics: true,
                    fetchImpl: options?.fetchImpl,
                    waitUntil: options?.waitUntil,
                }),
                listOpenInfraFingerprints(db),
            ]);

            if (openInfraFps.has("uptime:restart_loop")) {
                const recentRestarts = await countRecentRestarts(
                    db,
                    nowSec - RESTART_LOOP_WINDOW_SEC,
                );
                if (recentRestarts === 0) {
                    incidentsResolved += await resolveOpenIncidentsByFingerprint(
                        env,
                        "uptime:restart_loop",
                        "No additional restarts observed over the past 30 minutes.",
                        { nowSec, fetchImpl: options?.fetchImpl },
                    );
                }
            }

            if (railway.available) {
                const configuredThreshold = readRailwayMonthlyThreshold(env);
                const includedCredit = railway.billing?.included_credit_usd ?? null;
                const effectiveThreshold =
                    includedCredit !== null && includedCredit > 0
                        ? Math.min(configuredThreshold, includedCredit * 0.9)
                        : configuredThreshold;

                if (railway.estimated_monthly_usd >= effectiveThreshold) {
                    await trigger(
                        {
                            fingerprint: "railway:cost_threshold",
                            category: "infra_anomaly",
                            severity: "medium",
                            title: `Railway estimated spend $${railway.estimated_monthly_usd.toFixed(2)}/mo exceeds threshold`,
                            description: `Projected monthly Railway spend ($${railway.estimated_monthly_usd.toFixed(2)}) exceeded $${effectiveThreshold.toFixed(2)} threshold (current cycle: $${railway.current_cycle_usd.toFixed(2)}).`,
                            evidence: {
                                estimated_monthly_usd: railway.estimated_monthly_usd,
                                current_cycle_usd: railway.current_cycle_usd,
                                threshold_usd: Number(effectiveThreshold.toFixed(2)),
                            },
                        },
                        { source: "infra", eventType: "railway_cost_spike" },
                    );
                } else if (openInfraFps.has("railway:cost_threshold")) {
                    incidentsResolved += await resolveOpenIncidentsByFingerprint(
                        env,
                        "railway:cost_threshold",
                        "Railway estimated spend returned below threshold.",
                        { nowSec, fetchImpl: options?.fetchImpl },
                    );
                }

                const memSeries = railway.metrics.find((m) => m.measurement === "MEMORY_USAGE_GB");
                if (memSeries && memSeries.points.length > 0) {
                    const thresholdMiB = readRailwayMemoryPressureMiB(env);
                    const thresholdGb = thresholdMiB / 1024;
                    const latestPoint = memSeries.points[memSeries.points.length - 1];
                    const prevPoint =
                        memSeries.points.length >= 2
                            ? (memSeries.points[memSeries.points.length - 2] ?? null)
                            : null;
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
                        incidentsResolved += await resolveOpenIncidentsByFingerprint(
                            env,
                            "railway:memory_pressure",
                            "Railway container memory usage returned below pressure threshold.",
                            { nowSec, fetchImpl: options?.fetchImpl },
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
                                    region: latestDeploy.region,
                                },
                            },
                            { source: "infra", eventType: "railway_deploy_failed" },
                        );
                    }
                }
            }
        } catch {
            // Non-fatal if Railway GraphQL is unconfigured or unavailable.
        }
    }

    // 5. Supply-chain: cache-first multi-repo GitHub Security Alerts & OSV.dev check (every 30 minutes)
    if (nowSec - state.last_sc_check_at >= SC_CHECK_INTERVAL_SEC) {
        state.last_sc_check_at = nowSec;
        stateChanged = true;
        try {
            // Prefer D1+Edge+Memory cache warmed by uptime-cron with ZERO background SWR
            // revalidation or registry lookups; fall back to live fetch only on cold cache miss.
            const [cachedSc, cachedPkg] = await Promise.all([
                readCachedSourceControlSnapshot(env, { state: "open", nowMs }).catch(() => null),
                readCachedSourceControlPackagesSnapshot(env, { nowMs }).catch(() => null),
            ]);

            const [scSnap, pkgSnap] = await Promise.all([
                cachedSc
                    ? Promise.resolve(cachedSc)
                    : fetchSourceControlSnapshot(env, {
                          state: "open",
                          nowMs,
                          revalidate: false,
                          fetchImpl: options?.fetchImpl,
                      }).catch(() => null),
                cachedPkg
                    ? Promise.resolve(cachedPkg)
                    : fetchSourceControlPackagesSnapshot(env, {
                          nowMs,
                          revalidate: false,
                          maxRegistryLookups: 0,
                          fetchImpl: options?.fetchImpl,
                      }).catch(() => null),
            ]);

            if (scSnap?.configured || pkgSnap?.configured) {
                const mergedAlerts = mergeAndDeduplicateSecurityAlerts(
                    scSnap?.security_alerts ?? [],
                    pkgSnap?.osv_alerts ?? [],
                );

                const activeFingerprints = new Set<string>();
                for (const alert of mergedAlerts) {
                    const isSecret = alert.kind === "secret";
                    const isHighPlus =
                        alert.severity === "critical" || alert.severity === "high";
                    if (!isSecret && !isHighPlus) {
                        continue;
                    }
                    const primaryId = alert.advisory_ids[0] ?? alert.id;
                    const repoSlug = alert.repo?.trim().toLowerCase() ?? "";
                    const fp = isSecret
                        ? repoSlug
                            ? `secret:${repoSlug}:${primaryId}`
                            : `secret:${primaryId}`
                        : repoSlug
                          ? `cve:${repoSlug}:${primaryId}`
                          : `cve:${primaryId}`;
                    activeFingerprints.add(fp);

                    const sev: SecurityIncidentSeverity =
                        isSecret || alert.severity === "critical" ? "critical" : "high";
                    const repoLabel = alert.repo ? ` (${alert.repo})` : "";
                    await trigger(
                        {
                            fingerprint: fp,
                            category: "supply_chain",
                            severity: sev,
                            title: isSecret
                                ? `GitHub Secret Scanning alert${repoLabel}: ${alert.title}`
                                : `[${alert.severity.toUpperCase()}] ${alert.package_name ?? alert.source}${repoLabel}: ${alert.title}`,
                            description: isSecret
                                ? `Potential credential leak detected by GitHub Secret Scanning${repoLabel}. Rotate exposed credentials immediately.`
                                : `Vulnerability detected via ${alert.source}${repoLabel}${alert.package_name ? ` in ${alert.package_name}` : ""}${alert.fixed_version ? ` (fixed in ${alert.fixed_version})` : ""}.`,
                            evidence: {
                                repo: alert.repo,
                                source: alert.source,
                                advisory_ids: alert.advisory_ids.join(", "),
                                package: alert.package_name,
                                fixed_version: alert.fixed_version,
                                url: alert.url,
                            },
                        },
                        {
                            source: "supply_chain",
                            eventType: isSecret ? "secret_scanning_alert" : "cve_high_alert",
                        },
                    );
                }

                // Auto-resolve ONLY when every monitored repo and responsible scanner succeeded
                // cleanly so partial multi-repo/network failures never falsely resolve open alerts.
                const allScReposHealthy =
                    scSnap?.available === true &&
                    !scSnap.error &&
                    scSnap.repos.length > 0 &&
                    scSnap.repos.every((r) => r.available && !r.error);
                const secretScannerOk =
                    allScReposHealthy &&
                    scSnap.security_sources.some(
                        (s) => s.source === "github_secret_scanning" && s.status === "ok",
                    );
                const githubVulnScannersHealthy =
                    allScReposHealthy &&
                    !scSnap.security_sources.some(
                        (s) => s.source !== "github_secret_scanning" && s.status === "error",
                    );
                const osvScannerOk =
                    pkgSnap?.available === true &&
                    !pkgSnap.error &&
                    pkgSnap.repos.length > 0 &&
                    pkgSnap.osv_status.status === "ok";
                const canAutoResolveCve = githubVulnScannersHealthy && osvScannerOk;

                if (secretScannerOk || canAutoResolveCve) {
                    const openSupplyChain = await db
                        .prepare(
                            `SELECT fingerprint FROM security_incidents
                             WHERE category = 'supply_chain' AND status IN ('open', 'acknowledged')`,
                        )
                        .all<{ fingerprint: string }>()
                        .catch(() => ({ results: [] }));
                    for (const row of openSupplyChain.results ?? []) {
                        if (activeFingerprints.has(row.fingerprint)) {
                            continue;
                        }
                        if (row.fingerprint.startsWith("secret:") && !secretScannerOk) {
                            continue;
                        }
                        if (row.fingerprint.startsWith("cve:") && !canAutoResolveCve) {
                            continue;
                        }
                        incidentsResolved += await resolveOpenIncidentsByFingerprint(
                            env,
                            row.fingerprint,
                            "Advisory no longer reported open by GitHub / OSV.dev.",
                            { nowSec, fetchImpl: options?.fetchImpl },
                        );
                    }
                }
            }
        } catch {
            // Non-fatal if source-control integration is unconfigured or rate-limited.
        }
    }

    if (stateChanged) {
        await writeSecurityMonitorState(db, state).catch(() => undefined);
    }

    return {
        ran: true,
        incidentsTriggered,
        incidentsResolved,
    };
}

async function listOpenInfraFingerprints(db: D1DatabaseLike): Promise<Set<string>> {
    try {
        const res = await db
            .prepare(
                `SELECT fingerprint
                 FROM security_incidents
                 WHERE category = 'infra_anomaly'
                   AND status IN ('open', 'acknowledged')`,
            )
            .all<{ fingerprint: string }>();
        return new Set((res.results ?? []).map((r) => r.fingerprint));
    } catch {
        return new Set();
    }
}

async function countRecentRestarts(db: D1DatabaseLike, sinceUnix: number): Promise<number> {
    try {
        const row = await db
            .prepare(
                `SELECT COUNT(*) AS cnt
                 FROM uptime_minutes
                 WHERE minute_unix >= ? AND reason = 'restart'`,
            )
            .bind(sinceUnix)
            .first<{ cnt: number }>();
        return Number(row?.cnt ?? 0);
    } catch {
        return 0;
    }
}

async function checkBetterAuthTables(
    db: D1DatabaseLike,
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

    let sessions: SessionRow[] = [];
    let clients: OAuthClientRow[] = [];
    let rateLimits: RateLimitRow[] = [];

    try {
        if (typeof db.batch === "function") {
            const [sessRes, cliRes, rlRes] = await db.batch([
                sessionStmt,
                clientStmt,
                rateLimitStmt,
            ]);
            sessions = (sessRes?.results as SessionRow[] | undefined) ?? [];
            clients = (cliRes?.results as OAuthClientRow[] | undefined) ?? [];
            rateLimits = (rlRes?.results as RateLimitRow[] | undefined) ?? [];
        } else {
            const [sRes, cRes, rRes] = await Promise.all([
                sessionStmt.all<SessionRow>(),
                clientStmt.all<OAuthClientRow>(),
                rateLimitStmt.all<RateLimitRow>(),
            ]);
            sessions = sRes.results ?? [];
            clients = cRes.results ?? [];
            rateLimits = rRes.results ?? [];
        }
    } catch {
        return false;
    }

    const initialSessionBatchFull = sessions.length >= AUTH_SCAN_BATCH_LIMIT;
    const initialClientBatchFull = clients.length >= AUTH_SCAN_BATCH_LIMIT;

    // Drain any remaining same-millisecond tie rows when the initial 50-row batch is saturated.
    let sameMsSaturated = false;
    if (initialSessionBatchFull && sessions.length > 0) {
        const lastInitial = sessions[sessions.length - 1];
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
                    afterId = extraRows[extraRows.length - 1]?.id ?? afterId;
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
        if (boundaryIds && createdMs === state.last_session_created_at_ms && boundaryIds.has(sess.id)) {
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
        prevBoundary && prevBoundary.ms === state.last_session_created_at_ms ? prevBoundary.ids : [],
    );
    let nextLastId =
        prevBoundary && prevBoundary.ms === state.last_session_created_at_ms ? prevBoundary.lastId : "";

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

    const originResults = await observeKnownOriginsBatch(db, batchInputs);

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

async function evaluateGoSecurityDelta(
    current: GoAdminSecurityResponse,
    state: SecurityMonitorStateRow,
    trigger: TriggerFn,
): Promise<void> {
    const prevCounters = parseCountersJson(state.last_go_counters_json);
    const sameBoot =
        prevCounters !== null &&
        Boolean(state.last_go_boot_id) &&
        state.last_go_boot_id === current.boot_id;
    const isInitialBaseline = prevCounters === null;

    const c = current.counters;
    const delta = (cur: number, prev: number | undefined): number =>
        isInitialBaseline ? 0 : counterDelta(cur, prev, sameBoot);

    const dAuthFail = delta(c.http_auth_failures, prevCounters?.http_auth_failures);
    const dStaticBearer = isInitialBaseline
        ? c.http_static_bearer_uses
        : counterDelta(c.http_static_bearer_uses, prevCounters?.http_static_bearer_uses, sameBoot);
    const dNotFound = delta(c.http_not_found_probes, prevCounters?.http_not_found_probes);
    const dDmRejected = delta(c.dm_rejected, prevCounters?.dm_rejected);
    const dPermDenied = delta(c.permission_denied, prevCounters?.permission_denied);
    const dFbCooldown = delta(c.feedback_cooldown_hits, prevCounters?.feedback_cooldown_hits);
    const dInvalidRegex = delta(c.dict_invalid_regex, prevCounters?.dict_invalid_regex);
    const dGuildJoins = delta(c.guild_joins, prevCounters?.guild_joins);
    const dTtsErrors = delta(c.tts_enqueue_errors, prevCounters?.tts_enqueue_errors);

    const rules: Array<{
        active: boolean;
        fingerprint: string;
        category: SecurityIncidentInput["category"];
        severity: SecurityIncidentSeverity;
        title: string;
        description: string;
        eventType: string;
        delta: number;
        total: number;
    }> = [
        {
            active: dAuthFail >= 5,
            fingerprint: "go:http_auth_failures",
            category: "unauthorized_access",
            severity: dAuthFail >= 20 ? "high" : "medium",
            title: `Go API auth failures spike (+${dAuthFail} in 5m)`,
            description:
                "Direct unauthorized requests hit the Railway Go HTTP API (/v1/admin/* or /v1/telemetry).",
            eventType: "go_http_auth_spike",
            delta: dAuthFail,
            total: c.http_auth_failures,
        },
        {
            active: dStaticBearer > 0,
            fingerprint: "go:static_bearer_used",
            category: "unauthorized_access",
            severity: "high",
            title: `Static bearer token used on Go API (+${dStaticBearer})`,
            description:
                "Production should use short-lived Cloudflare OIDC JWTs. Verify whether TELEMETRY_BEARER_TOKEN is still needed or leaked.",
            eventType: "go_static_bearer_used",
            delta: dStaticBearer,
            total: c.http_static_bearer_uses,
        },
        {
            active: dNotFound >= 20,
            fingerprint: "go:http_not_found_probes",
            category: "unauthorized_access",
            severity: "medium",
            title: `Direct scanner probes against Railway Go API (+${dNotFound} in 5m)`,
            description: "Elevated 404 probe traffic reached the Go backend directly.",
            eventType: "go_http_probe_spike",
            delta: dNotFound,
            total: c.http_not_found_probes,
        },
        {
            active: dDmRejected >= 10,
            fingerprint: "bot:dm_rejected_spike",
            category: "bot_abuse",
            severity: "medium",
            title: `Guild-only DM interaction abuse spike (+${dDmRejected} in 5m)`,
            description: "Repeated attempts to invoke guild-only slash commands or components in DM.",
            eventType: "bot_dm_rejected_spike",
            delta: dDmRejected,
            total: c.dm_rejected,
        },
        {
            active: dPermDenied >= 15,
            fingerprint: "bot:perm_denied_spike",
            category: "bot_abuse",
            severity: "medium",
            title: `Discord permission-denied spike (+${dPermDenied} in 5m)`,
            description: "High volume of unauthorized settings, dictionary, or VC control attempts.",
            eventType: "bot_perm_denied_spike",
            delta: dPermDenied,
            total: c.permission_denied,
        },
        {
            active: dFbCooldown >= 5,
            fingerprint: "bot:feedback_spam",
            category: "bot_abuse",
            severity: "medium",
            title: `/feedback spam attempts detected (+${dFbCooldown} cooldown hits)`,
            description: "Repeated feedback submissions hit the per-user cooldown within 5 minutes.",
            eventType: "bot_feedback_spam",
            delta: dFbCooldown,
            total: c.feedback_cooldown_hits,
        },
        {
            active: dInvalidRegex >= 5,
            fingerprint: "bot:dict_regex_abuse",
            category: "bot_abuse",
            severity: "medium",
            title: `Repeated invalid dictionary regex attempts (+${dInvalidRegex} in 5m)`,
            description: "Multiple malformed or empty-matching regex dictionary entries were rejected.",
            eventType: "bot_dict_regex_abuse",
            delta: dInvalidRegex,
            total: c.dict_invalid_regex,
        },
        {
            active: dGuildJoins >= 5,
            fingerprint: "bot:guild_join_surge",
            category: "bot_abuse",
            severity: "medium",
            title: `Unusual bot guild join surge (+${dGuildJoins} in 5m)`,
            description: "voicett was added to an unusually high number of Discord servers in 5 minutes.",
            eventType: "bot_guild_join_surge",
            delta: dGuildJoins,
            total: c.guild_joins,
        },
        {
            active: dTtsErrors >= 10,
            fingerprint: "bot:tts_enqueue_errors",
            category: "bot_abuse",
            severity: "medium",
            title: `TTS enqueue error spike (+${dTtsErrors} in 5m)`,
            description: "Elevated TTS queue overflow or enqueue errors detected (possible chat flood).",
            eventType: "bot_tts_enqueue_spike",
            delta: dTtsErrors,
            total: c.tts_enqueue_errors,
        },
    ];

    for (const rule of rules) {
        if (!rule.active) {
            continue;
        }
        await trigger(
            {
                fingerprint: rule.fingerprint,
                category: rule.category,
                severity: rule.severity,
                title: rule.title,
                description: rule.description,
                evidence: { delta_5m: rule.delta, total: rule.total },
            },
            { source: "bot", eventType: rule.eventType },
        );
    }
}
