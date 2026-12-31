import type { AdminNavBadgesResponse } from "../../shared/types/dashboard";
import type { EnvRecord } from "./env";
import { peekCachedRailwayDailyBurn } from "./railway/cost-api";
import { querySecurityIncidentCounts } from "./security-store";
import { fetchVoicettFeedback } from "./voicett-client";

function pickLatestIsoTimestamp(...candidates: Array<string | null | undefined>): string | null {
    let best: string | null = null;
    let bestMs = Number.NEGATIVE_INFINITY;
    for (const candidate of candidates) {
        if (!candidate) {
            continue;
        }
        const parsed = Date.parse(candidate);
        if (best === null) {
            best = candidate;
            bestMs = Number.isFinite(parsed) ? parsed : Number.NEGATIVE_INFINITY;
            continue;
        }
        if (Number.isFinite(parsed) && Number.isFinite(bestMs)) {
            if (parsed > bestMs) {
                best = candidate;
                bestMs = parsed;
            }
        } else if (candidate > best) {
            best = candidate;
        }
    }
    return best;
}

/**
 * Loads sidebar badge counts in a Sleep-Safe manner:
 * - Always reads open security incident counts from D1 (zero Railway/Go wakeups).
 * - Peeks cached Railway daily burn from memory/Edge Cache only (zero outbound fetches).
 * - Only queries Go `/v1/admin/feedback` (which faults `voicett.db` into cgroup page cache) when
 *   explicitly requested (`includeFeedback: true` or explicit `fetchFeedback` override).
 * Derives `timestamp` deterministically from upstream cache timestamps so weak ETags yield 304s.
 */
export async function loadAdminNavBadges(
    env: EnvRecord,
    options?: {
        refresh?: boolean;
        includeFeedback?: boolean;
        fetchFeedback?: typeof fetchVoicettFeedback;
        loadSecurity?: typeof querySecurityIncidentCounts;
        loadDailyBurn?: typeof peekCachedRailwayDailyBurn;
    },
): Promise<AdminNavBadgesResponse> {
    const shouldFetchFeedback = options?.includeFeedback ?? Boolean(options?.fetchFeedback);
    const feedbackLoader = options?.fetchFeedback ?? fetchVoicettFeedback;
    const securityLoader = options?.loadSecurity ?? querySecurityIncidentCounts;
    const dailyBurnLoader = options?.loadDailyBurn ?? peekCachedRailwayDailyBurn;

    const [feedbackRes, securityRes, burnRes] = await Promise.allSettled([
        shouldFetchFeedback
            ? feedbackLoader(env, "open", 1, { refresh: options?.refresh })
            : Promise.resolve(null),
        securityLoader(env, { refresh: options?.refresh }),
        dailyBurnLoader(env),
    ]);

    const feedbackValue = feedbackRes.status === "fulfilled" ? feedbackRes.value : null;
    const feedbackOpen = feedbackValue ? feedbackValue.counts.open : null;
    const feedbackTimestamp = feedbackValue ? feedbackValue.timestamp : null;

    const securityResult =
        securityRes.status === "fulfilled" && securityRes.value !== null ? securityRes.value : null;
    const securityOpen = securityResult ? securityResult.counts.open_total : null;
    const securityOpenHighPlus = securityResult
        ? securityResult.counts.open_critical + securityResult.counts.open_high
        : null;
    const securityTimestamp = securityResult ? securityResult.timestamp : null;

    const burnResult =
        burnRes.status === "fulfilled" && burnRes.value !== null ? burnRes.value : null;
    const dailyBurnUsd = burnResult ? burnResult.daily_burn_usd : null;
    const burnTimestamp = burnResult ? burnResult.timestamp : null;

    const timestamp =
        pickLatestIsoTimestamp(feedbackTimestamp, securityTimestamp, burnTimestamp) ??
        new Date().toISOString().replace(/\.\d{3}Z$/, "Z");

    return {
        timestamp,
        feedback_open: feedbackOpen,
        security_open: securityOpen,
        security_open_high_plus: securityOpenHighPlus,
        daily_burn_usd: dailyBurnUsd,
    };
}
