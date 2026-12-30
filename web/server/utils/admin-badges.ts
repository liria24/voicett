import type { AdminNavBadgesResponse } from "../../shared/types/dashboard";
import type { EnvRecord } from "./env";
import { querySecurityIncidentCounts } from "./security-store";
import { fetchVoicettFeedback } from "./voicett-client";

function pickLatestIsoTimestamp(a: string | null, b: string | null): string | null {
    if (a && b) {
        const aMs = Date.parse(a);
        const bMs = Date.parse(b);
        if (Number.isFinite(aMs) && Number.isFinite(bMs)) {
            return aMs >= bMs ? a : b;
        }
        return a >= b ? a : b;
    }
    return a ?? b;
}

/**
 * Loads sidebar badge counts in a Sleep-Safe manner:
 * - Always reads open security incident counts from D1 (zero Railway/Go wakeups).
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
    },
): Promise<AdminNavBadgesResponse> {
    const shouldFetchFeedback = options?.includeFeedback ?? Boolean(options?.fetchFeedback);
    const feedbackLoader = options?.fetchFeedback ?? fetchVoicettFeedback;
    const securityLoader = options?.loadSecurity ?? querySecurityIncidentCounts;

    const [feedbackRes, securityRes] = await Promise.allSettled([
        shouldFetchFeedback
            ? feedbackLoader(env, "open", 1, { refresh: options?.refresh })
            : Promise.resolve(null),
        securityLoader(env, { refresh: options?.refresh }),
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

    const timestamp =
        pickLatestIsoTimestamp(feedbackTimestamp, securityTimestamp) ??
        new Date().toISOString().replace(/\.\d{3}Z$/, "Z");

    return {
        timestamp,
        feedback_open: feedbackOpen,
        security_open: securityOpen,
        security_open_high_plus: securityOpenHighPlus,
    };
}
