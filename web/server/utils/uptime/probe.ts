import type { BootMode } from "../../../shared/types/voicett";
import { isRecord } from "../env";
import { cancelResponseBody, fetchWithTimeout } from "../http-client";
import type { FetchLike } from "../voicett/transport";

export const UPTIME_PROBE_TIMEOUT_MS = 5_000;
export const UPTIME_RETRY_DELAY_MS = 5_000;
export const UPTIME_STARTUP_RETRY_DELAY_MS = 2_000;
export const UPTIME_PROBE_MAX_RETRIES = 2;
export const UPTIME_STARTUP_MAX_RETRIES = 4;
export const UPTIME_PROBE_MAX_RETRY_BUDGET_MS = 20_000;
const MIN_RETRY_ATTEMPT_WINDOW_MS = 1_000;

export type MinuteCheckStatus = "operational" | "degraded" | "down";
export type MinuteCheckReason =
    | "handoff"
    | "restart"
    | "discord_disconnected"
    | "http_error"
    | "unreachable"
    | null;

export interface HealthProbeOutcome {
    kind: MinuteCheckStatus;
    reason: MinuteCheckReason;
    bootId: string | null;
    bootMode: BootMode | null;
    draining: boolean;
    latencyMs: number | null;
    retried: boolean;
}

interface SingleProbeAttempt {
    ok: boolean;
    httpStatus: number | null;
    discordConnected: boolean;
    bootId: string | null;
    bootMode: BootMode | null;
    draining: boolean;
    latencyMs: number | null;
}

interface RetryDecision {
    kind: "slow" | "fast";
    delayMs: number;
}

function defaultSleep(ms: number): Promise<void> {
    return new Promise((resolve) => {
        setTimeout(resolve, ms);
    });
}

function normalizeBootMode(raw: unknown): BootMode | null {
    if (
        raw === "cold" ||
        raw === "handoff_pending" ||
        raw === "handoff_resumed" ||
        raw === "handoff_fallback"
    ) {
        return raw;
    }
    return null;
}

async function attemptHealthProbe(
    baseUrl: string,
    fetchImpl: FetchLike,
    timeoutMs: number,
    nowFn: () => number,
): Promise<SingleProbeAttempt> {
    const started = nowFn();
    try {
        return await fetchWithTimeout(
            fetchImpl,
            `${baseUrl}/health`,
            {
                method: "GET",
                headers: { Accept: "application/json" },
            },
            timeoutMs,
            async (res) => {
                const latencyMs = Math.max(0, Math.round(nowFn() - started));
                if (!res.ok) {
                    await cancelResponseBody(res);
                    return {
                        ok: false,
                        httpStatus: res.status,
                        discordConnected: false,
                        bootId: null,
                        bootMode: null,
                        draining: false,
                        latencyMs: null,
                    };
                }

                let raw: unknown;
                try {
                    raw = await res.json();
                } catch {
                    return {
                        ok: false,
                        httpStatus: res.status,
                        discordConnected: false,
                        bootId: null,
                        bootMode: null,
                        draining: false,
                        latencyMs: null,
                    };
                }

                if (!isRecord(raw)) {
                    return {
                        ok: false,
                        httpStatus: res.status,
                        discordConnected: false,
                        bootId: null,
                        bootMode: null,
                        draining: false,
                        latencyMs: null,
                    };
                }

                const status =
                    typeof raw.status === "string" ? raw.status.trim().toLowerCase() : "";
                if (status !== "ok") {
                    return {
                        ok: false,
                        httpStatus: res.status,
                        discordConnected: false,
                        bootId: null,
                        bootMode: null,
                        draining: false,
                        latencyMs: null,
                    };
                }

                const modules = isRecord(raw.modules) ? raw.modules : null;
                const discordConnected = modules ? modules.voicett !== false : true;
                const bootId =
                    typeof raw.boot_id === "string" && raw.boot_id.trim() !== ""
                        ? raw.boot_id.trim()
                        : null;
                const bootMode = normalizeBootMode(raw.boot_mode);
                const draining = raw.draining === true;

                return {
                    ok: true,
                    httpStatus: res.status,
                    discordConnected,
                    bootId,
                    bootMode,
                    draining,
                    latencyMs,
                };
            },
        );
    } catch {
        return {
            ok: false,
            httpStatus: null,
            discordConnected: false,
            bootId: null,
            bootMode: null,
            draining: false,
            latencyMs: null,
        };
    }
}

function classifyRetryForAttempt(
    attempt: SingleProbeAttempt,
    retryDelayMs: number,
    startupRetryDelayMs: number,
): RetryDecision | null {
    if (!attempt.ok) {
        return { kind: "slow", delayMs: retryDelayMs };
    }
    if (!attempt.discordConnected) {
        // Old container closing Gateway for cutover needs full swap delay; new container
        // waiting on OpenGateway/RESUME settles in ~0.5-1.5s.
        return attempt.draining
            ? { kind: "slow", delayMs: retryDelayMs }
            : { kind: "fast", delayMs: startupRetryDelayMs };
    }
    if (attempt.bootMode === "handoff_pending") {
        // Wait briefly for Discord RESUMED + Voice WS reattach (Attempt 1 up to 5s -> Attempt 2 ~1.5s)
        // to finalize boot_mode.
        return { kind: "fast", delayMs: startupRetryDelayMs };
    }
    return null;
}

/**
 * Probes the voicett bot `/health` endpoint with separate bounded slow/fast retry caps and a total
 * wall-clock elapsed budget (HTTP attempts + retry sleeps <= 20s) covering transient network blips,
 * Railway Volume deploy swaps (~3-8s), OpenGateway startup, and Voice WS re-attach (~0.5-7s)
 * while guaranteeing hard-outage checks never overrun the 60s Cloudflare Cron interval.
 */
export async function probeBotHealth(
    baseUrl: string,
    options?: {
        fetchImpl?: FetchLike;
        sleepImpl?: (ms: number) => Promise<void>;
        nowFn?: () => number;
        timeoutMs?: number;
        retryDelayMs?: number;
        startupRetryDelayMs?: number;
        maxRetries?: number;
        maxStartupRetries?: number;
        maxRetryBudgetMs?: number;
    },
): Promise<HealthProbeOutcome> {
    const fetchImpl = options?.fetchImpl ?? fetch;
    const sleepImpl = options?.sleepImpl ?? defaultSleep;
    const nowFn = options?.nowFn ?? Date.now;
    const timeoutMs = options?.timeoutMs ?? UPTIME_PROBE_TIMEOUT_MS;
    const retryDelayMs = options?.retryDelayMs ?? UPTIME_RETRY_DELAY_MS;
    const startupRetryDelayMs = options?.startupRetryDelayMs ?? UPTIME_STARTUP_RETRY_DELAY_MS;
    const maxSlowRetries = Math.max(0, Math.trunc(options?.maxRetries ?? UPTIME_PROBE_MAX_RETRIES));
    const maxFastRetries =
        options?.maxStartupRetries !== undefined
            ? Math.max(0, Math.trunc(options.maxStartupRetries))
            : options?.maxRetries !== undefined
              ? maxSlowRetries
              : UPTIME_STARTUP_MAX_RETRIES;
    const maxRetryBudgetMs = Math.max(
        0,
        Math.trunc(options?.maxRetryBudgetMs ?? UPTIME_PROBE_MAX_RETRY_BUDGET_MS),
    );
    const normalizedBase = baseUrl.replace(/\/+$/, "");

    const probeStartMs = nowFn();
    let attempt = await attemptHealthProbe(normalizedBase, fetchImpl, timeoutMs, nowFn);
    let retried = false;
    let slowRetries = 0;
    let fastRetries = 0;
    let totalRetryDelayMs = 0;

    for (;;) {
        const decision = classifyRetryForAttempt(attempt, retryDelayMs, startupRetryDelayMs);
        if (decision === null) {
            break;
        }
        if (decision.kind === "slow" && slowRetries >= maxSlowRetries) {
            break;
        }
        if (decision.kind === "fast" && fastRetries >= maxFastRetries) {
            break;
        }
        const delayMs = Math.max(0, decision.delayMs);
        const wallElapsedMs = Math.max(0, nowFn() - probeStartMs);
        const effectiveElapsedMs = Math.max(totalRetryDelayMs, wallElapsedMs);
        const minAttemptWindowMs =
            wallElapsedMs > 0 ? Math.min(timeoutMs, MIN_RETRY_ATTEMPT_WINDOW_MS) : 0;
        if (effectiveElapsedMs + delayMs + minAttemptWindowMs > maxRetryBudgetMs) {
            break;
        }
        if (decision.kind === "slow") {
            slowRetries++;
        } else {
            fastRetries++;
        }
        totalRetryDelayMs += delayMs;
        retried = true;
        if (delayMs > 0) {
            await sleepImpl(delayMs);
        }
        const elapsedAfterSleepMs = Math.max(0, nowFn() - probeStartMs);
        if (elapsedAfterSleepMs > 0 && elapsedAfterSleepMs >= maxRetryBudgetMs) {
            break;
        }
        const attemptTimeoutMs =
            elapsedAfterSleepMs > 0
                ? Math.min(timeoutMs, Math.max(1, maxRetryBudgetMs - elapsedAfterSleepMs))
                : timeoutMs;
        attempt = await attemptHealthProbe(normalizedBase, fetchImpl, attemptTimeoutMs, nowFn);
    }

    if (!attempt.ok) {
        return {
            kind: "down",
            reason: attempt.httpStatus !== null ? "http_error" : "unreachable",
            bootId: null,
            bootMode: null,
            draining: false,
            latencyMs: null,
            retried,
        };
    }

    if (!attempt.discordConnected) {
        return {
            kind: "degraded",
            reason: "discord_disconnected",
            bootId: attempt.bootId,
            bootMode: attempt.bootMode,
            draining: attempt.draining,
            latencyMs: attempt.latencyMs,
            retried,
        };
    }

    return {
        kind: "operational",
        reason: null,
        bootId: attempt.bootId,
        bootMode: attempt.bootMode,
        draining: attempt.draining,
        latencyMs: attempt.latencyMs,
        retried,
    };
}
