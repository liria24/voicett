import type { AdminNavBadgesResponse } from "~~/shared/types/dashboard";
import type { SecurityIncidentCounts } from "~~/shared/types/security";

import { adminClientCache } from "~/utils/admin-cache";

const BADGE_CACHE_TTL_MS = 60_000;
const BADGE_FAILURE_COOLDOWN_MS = 30_000;

export interface AdminNavBadgesState {
    feedbackOpen: number;
    securityOpen: number;
    securityOpenHighPlus: number;
    fetchedAt: number;
}

let feedbackRevision = 0;
let securityRevision = 0;
let clientMounted = false;
let lastFailedAt = 0;
let pendingFeedbackOpen: number | null = null;
let pendingSecurityCounts: SecurityIncidentCounts | null = null;

export function formatNavBadgeCount(count: number): string {
    if (!Number.isFinite(count) || count <= 0) {
        return "";
    }
    const whole = Math.trunc(count);
    return whole > 99 ? "99+" : String(whole);
}

/**
 * Resets module-level hydration/revision guards for unit tests.
 */
export function resetNavBadgesInternalsForTest(): void {
    feedbackRevision = 0;
    securityRevision = 0;
    clientMounted = false;
    lastFailedAt = 0;
    pendingFeedbackOpen = null;
    pendingSecurityCounts = null;
}

export function useAdminNavBadges() {
    const { handleAuthFailure } = useAdminAuth();
    const badges = useState<AdminNavBadgesState>("admin-nav-badges", () => ({
        feedbackOpen: 0,
        securityOpen: 0,
        securityOpenHighPlus: 0,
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
    }

    function resetNavBadges(): void {
        feedbackRevision++;
        securityRevision++;
        lastFailedAt = 0;
        pendingFeedbackOpen = null;
        pendingSecurityCounts = null;
        badges.value = {
            feedbackOpen: 0,
            securityOpen: 0,
            securityOpenHighPlus: 0,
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
            if (!feedbackUnchanged && !securityUnchanged) {
                return;
            }
            const feedbackOpen = data.feedback_open;
            const securityOpen = data.security_open;
            const securityOpenHighPlus = data.security_open_high_plus;
            const bothFresh =
                feedbackUnchanged &&
                securityUnchanged &&
                typeof feedbackOpen === "number" &&
                typeof securityOpen === "number";

            if (bothFresh) {
                lastFailedAt = 0;
            } else if (feedbackOpen === null || securityOpen === null) {
                lastFailedAt = Date.now();
            }

            const next: AdminNavBadgesState = {
                ...badges.value,
                fetchedAt: bothFresh ? Date.now() : badges.value.fetchedAt,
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
        resetNavBadges,
    };
}
