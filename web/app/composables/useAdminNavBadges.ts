import type { AdminNavBadgesResponse } from "~~/shared/types/dashboard";
import type { SecurityIncidentCounts } from "~~/shared/types/security";

import { adminClientCache } from "~/utils/admin-cache";

const BADGE_CACHE_TTL_MS = 60_000;
const BADGE_FAILURE_COOLDOWN_MS = 30_000;

export interface AdminNavBadgesState {
    feedbackOpen: number;
    securityOpen: number;
    securityOpenHighPlus: number;
    dailyBurnUsd: number | null;
    fetchedAt: number;
}

let feedbackRevision = 0;
let securityRevision = 0;
let dailyBurnRevision = 0;
let clientMounted = false;
let lastFailedAt = 0;
let pendingFeedbackOpen: number | null = null;
let pendingSecurityCounts: SecurityIncidentCounts | null = null;
let pendingDailyBurnUsd: number | null | undefined;

export function formatNavBadgeCount(count: number): string {
    if (!Number.isFinite(count) || count <= 0) {
        return "";
    }
    const whole = Math.trunc(count);
    return whole > 99 ? "99+" : String(whole);
}

export function formatDailyBurnBadge(usd: number | null): string {
    if (usd === null || !Number.isFinite(usd) || usd < 0) {
        return "";
    }
    return `$${usd.toFixed(2)}/d`;
}

/**
 * Resets module-level hydration/revision guards for unit tests.
 */
export function resetNavBadgesInternalsForTest(): void {
    feedbackRevision = 0;
    securityRevision = 0;
    dailyBurnRevision = 0;
    clientMounted = false;
    lastFailedAt = 0;
    pendingFeedbackOpen = null;
    pendingSecurityCounts = null;
    pendingDailyBurnUsd = undefined;
}

export function useAdminNavBadges() {
    const { handleAuthFailure } = useAdminAuth();
    const badges = useState<AdminNavBadgesState>("admin-nav-badges", () => ({
        feedbackOpen: 0,
        securityOpen: 0,
        securityOpenHighPlus: 0,
        dailyBurnUsd: null,
        fetchedAt: 0,
    }));

    function applyFeedbackOpenCount(openCount: number): void {
        feedbackRevision++;
        badges.value = {
            ...badges.value,
            feedbackOpen: Math.trunc(openCount),
        };
    }

    function applySecurityIncidentCounts(counts: SecurityIncidentCounts): void {
        securityRevision++;
        badges.value = {
            ...badges.value,
            securityOpen: Math.max(0, Math.trunc(counts.open_total)),
            securityOpenHighPlus: Math.max(0, Math.trunc(counts.open_critical + counts.open_high)),
        };
    }

    function applyDailyBurnUsd(usd: number | null): void {
        dailyBurnRevision++;
        badges.value = {
            ...badges.value,
            dailyBurnUsd: usd !== null && Number.isFinite(usd) && usd >= 0 ? usd : null,
        };
    }

    function syncFeedbackOpenCount(openCount: number): void {
        if (!import.meta.client || !Number.isFinite(openCount) || openCount < 0) {
            return;
        }
        if (!clientMounted) {
            pendingFeedbackOpen = Math.trunc(openCount);
            return;
        }
        applyFeedbackOpenCount(openCount);
    }

    function syncSecurityIncidentCounts(counts: SecurityIncidentCounts): void {
        if (!import.meta.client) {
            return;
        }
        if (!clientMounted) {
            pendingSecurityCounts = counts;
            return;
        }
        applySecurityIncidentCounts(counts);
    }

    function syncDailyBurnUsd(usd: number | null): void {
        if (!import.meta.client) {
            return;
        }
        const normalized = usd !== null && Number.isFinite(usd) && usd >= 0 ? usd : null;
        if (!clientMounted) {
            pendingDailyBurnUsd = normalized;
            return;
        }
        applyDailyBurnUsd(normalized);
    }

    /**
     * Enables reactive badge updates after client hydration completes and flushes any counts
     * buffered during initial setup so SSR and initial hydration HTML always match.
     */
    function activateNavBadges(): void {
        if (!import.meta.client) {
            return;
        }
        clientMounted = true;
        if (pendingFeedbackOpen !== null) {
            const nextOpen = pendingFeedbackOpen;
            pendingFeedbackOpen = null;
            applyFeedbackOpenCount(nextOpen);
        }
        if (pendingSecurityCounts !== null) {
            const nextCounts = pendingSecurityCounts;
            pendingSecurityCounts = null;
            applySecurityIncidentCounts(nextCounts);
        }
        if (pendingDailyBurnUsd !== undefined) {
            const nextBurn = pendingDailyBurnUsd;
            pendingDailyBurnUsd = undefined;
            applyDailyBurnUsd(nextBurn);
        }
    }

    function resetNavBadges(): void {
        feedbackRevision++;
        securityRevision++;
        dailyBurnRevision++;
        lastFailedAt = 0;
        pendingFeedbackOpen = null;
        pendingSecurityCounts = null;
        pendingDailyBurnUsd = undefined;
        badges.value = {
            feedbackOpen: 0,
            securityOpen: 0,
            securityOpenHighPlus: 0,
            dailyBurnUsd: null,
            fetchedAt: 0,
        };
    }

    async function refreshNavBadges(force = false): Promise<void> {
        if (!import.meta.client) {
            return;
        }
        const now = Date.now();
        if (!force) {
            if (badges.value.fetchedAt > 0 && now - badges.value.fetchedAt < BADGE_CACHE_TTL_MS) {
                return;
            }
            if (lastFailedAt > 0 && now - lastFailedAt < BADGE_FAILURE_COOLDOWN_MS) {
                return;
            }
        }

        const fbRev = feedbackRevision;
        const secRev = securityRevision;
        const burnRev = dailyBurnRevision;

        try {
            const data = await adminClientCache.dedup<AdminNavBadgesResponse | null>(
                force ? "nav-badges:force" : "nav-badges",
                async () => {
                    const res = await fetch(
                        force ? "/api/admin/badges?refresh=1" : "/api/admin/badges",
                    );
                    if (handleAuthFailure(res)) {
                        resetNavBadges();
                        return null;
                    }
                    if (!res.ok) {
                        lastFailedAt = Date.now();
                        return null;
                    }
                    return (await res.json()) as AdminNavBadgesResponse;
                },
            );
            if (!data) {
                return;
            }
            const feedbackUnchanged = fbRev === feedbackRevision;
            const securityUnchanged = secRev === securityRevision;
            const burnUnchanged = burnRev === dailyBurnRevision;
            if (!feedbackUnchanged && !securityUnchanged && !burnUnchanged) {
                return;
            }
            const feedbackOpen = data.feedback_open;
            const securityOpen = data.security_open;
            const securityOpenHighPlus = data.security_open_high_plus;
            const dailyBurn = data.daily_burn_usd;
            // `/api/admin/badges` intentionally returns `feedback_open: null` in Sleep-Safe mode
            // so it never wakes Railway Core; treat the snapshot as fresh whenever D1 security
            // counts succeed and no in-flight local sync invalidated the applied fields.
            const hasSecurity = typeof securityOpen === "number";
            const feedbackConsistent = feedbackOpen === null || feedbackUnchanged;
            const isFresh = hasSecurity && securityUnchanged && feedbackConsistent;

            if (isFresh) {
                lastFailedAt = 0;
            } else if (!hasSecurity) {
                lastFailedAt = Date.now();
            }

            const next: AdminNavBadgesState = {
                ...badges.value,
                fetchedAt: isFresh ? Date.now() : badges.value.fetchedAt,
            };
            if (feedbackUnchanged && typeof feedbackOpen === "number") {
                next.feedbackOpen = Math.max(0, Math.trunc(feedbackOpen));
            }
            if (securityUnchanged && typeof securityOpen === "number") {
                next.securityOpen = Math.max(0, Math.trunc(securityOpen));
                next.securityOpenHighPlus =
                    typeof securityOpenHighPlus === "number"
                        ? Math.max(0, Math.trunc(securityOpenHighPlus))
                        : 0;
            }
            if (
                burnUnchanged &&
                typeof dailyBurn === "number" &&
                Number.isFinite(dailyBurn) &&
                dailyBurn >= 0
            ) {
                next.dailyBurnUsd = dailyBurn;
            }
            badges.value = next;
        } catch {
            lastFailedAt = Date.now();
            // Keep previously known badge counts on transient network errors.
        }
    }

    return {
        badges,
        activateNavBadges,
        refreshNavBadges,
        syncFeedbackOpenCount,
        syncSecurityIncidentCounts,
        syncDailyBurnUsd,
        resetNavBadges,
    };
}
