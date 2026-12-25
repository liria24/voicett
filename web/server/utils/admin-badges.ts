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
 * Loads open feedback and open security incident badge counts in parallel with graceful
 * partial degradation (e.g., if the Go backend or D1 is unreachable, the other badge still
 * populates without fabricating `0`). Derives `timestamp` deterministically from upstream cache
 * timestamps so `defineAdminApiHandler` weak ETags produce 304 Not Modified hits.
 */
export async function loadAdminNavBadges(
    env: EnvRecord,
    options?: {
        refresh?: boolean;
        fetchFeedback?: typeof fetchVoicettFeedback;
        loadSecurity?: typeof querySecurityIncidentCounts;
    },
): Promise<AdminNavBadgesResponse> {
    const feedbackLoader = options?.fetchFeedback ?? fetchVoicettFeedback;
    const securityLoader = options?.loadSecurity ?? querySecurityIncidentCounts;

    const [feedbackRes, securityRes] = await Promise.allSettled([
        feedbackLoader(env, "open", 1, { refresh: options?.refresh }),
        securityLoader(env, { refresh: options?.refresh }),
    ]);

    const feedbackOpen = feedbackRes.status === "fulfilled" ? feedbackRes.value.counts.open : null;
    const feedbackTimestamp =
        feedbackRes.status === "fulfilled" ? feedbackRes.value.timestamp : null;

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
