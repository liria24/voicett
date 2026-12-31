import { afterEach, describe, expect, test, vi } from "vitest";

import { loadAdminNavBadges } from "../server/utils/admin-badges";
import {
    querySecurityIncidentCounts,
    resetSecuritySnapshotCacheForTest,
} from "../server/utils/security-store";
import type { SecurityIncidentCountsResult } from "../server/utils/security-store";
import { securitySnapshotCache } from "../server/utils/security/types";
import type { AdminFeedbackListResponse } from "../shared/types/voicett";

function makeFeedbackResponse(
    open: number,
    timestamp = "2026-12-25T00:00:00Z",
): AdminFeedbackListResponse {
    return {
        timestamp,
        status: "open",
        counts: { open, resolved: 5, total: open + 5 },
        items: [],
    };
}

function makeSecurityCounts(
    counts: {
        open_total: number;
        open_critical: number;
        open_high: number;
        open_medium?: number;
        open_low?: number;
    },
    timestamp = "2026-12-25T00:00:00Z",
): SecurityIncidentCountsResult {
    return {
        timestamp,
        counts: {
            open_total: counts.open_total,
            open_critical: counts.open_critical,
            open_high: counts.open_high,
            open_medium: counts.open_medium ?? 0,
            open_low: counts.open_low ?? 0,
            resolved_total: 10,
            dismissed_total: 1,
        },
    };
}

describe("loadAdminNavBadges", () => {
    afterEach(() => {
        resetSecuritySnapshotCacheForTest();
        vi.restoreAllMocks();
    });

    test("returns open feedback and open security counts with deterministic latest timestamp", async () => {
        const result = await loadAdminNavBadges(
            {},
            {
                fetchFeedback: async () => makeFeedbackResponse(4, "2026-12-25T01:00:00Z"),
                loadSecurity: async () =>
                    makeSecurityCounts(
                        { open_total: 5, open_critical: 1, open_high: 2 },
                        "2026-12-25T01:05:00Z",
                    ),
                loadDailyBurn: async () => ({
                    daily_burn_usd: 0.09,
                    timestamp: "2026-12-25T01:02:00Z",
                }),
            },
        );

        expect(result.feedback_open).toBe(4);
        expect(result.security_open).toBe(5);
        expect(result.security_open_high_plus).toBe(3);
        expect(result.daily_burn_usd).toBe(0.09);
        expect(result.timestamp).toBe("2026-12-25T01:05:00Z");
    });

    test("F-SPEC-2: defaults to Sleep-Safe D1-only mode without querying Go /v1/admin/feedback", async () => {
        const fetchSpy = vi.spyOn(globalThis, "fetch");
        const result = await loadAdminNavBadges(
            { VOICETT_API_BASE_URL: "https://voicett.internal" },
            {
                loadSecurity: async () =>
                    makeSecurityCounts(
                        { open_total: 3, open_critical: 1, open_high: 1 },
                        "2026-12-25T01:30:00Z",
                    ),
            },
        );

        expect(fetchSpy).not.toHaveBeenCalled();
        expect(result.feedback_open).toBeNull();
        expect(result.security_open).toBe(3);
        expect(result.security_open_high_plus).toBe(2);
        expect(result.daily_burn_usd).toBeNull();
        expect(result.timestamp).toBe("2026-12-25T01:30:00Z");
    });

    test("degrades gracefully when feedback or security D1 is unavailable (never fabricating 0)", async () => {
        const feedbackDown = await loadAdminNavBadges(
            {},
            {
                fetchFeedback: async () => {
                    throw new Error("bot offline");
                },
                loadSecurity: async () =>
                    makeSecurityCounts(
                        { open_total: 2, open_critical: 0, open_high: 0 },
                        "2026-12-25T02:00:00Z",
                    ),
            },
        );

        expect(feedbackDown.feedback_open).toBeNull();
        expect(feedbackDown.security_open).toBe(2);
        expect(feedbackDown.security_open_high_plus).toBe(0);
        expect(feedbackDown.timestamp).toBe("2026-12-25T02:00:00Z");

        const securityDown = await loadAdminNavBadges(
            {},
            {
                fetchFeedback: async () => makeFeedbackResponse(3, "2026-12-25T03:00:00Z"),
                loadSecurity: async () => null,
            },
        );

        expect(securityDown.feedback_open).toBe(3);
        expect(securityDown.security_open).toBeNull();
        expect(securityDown.security_open_high_plus).toBeNull();
        expect(securityDown.timestamp).toBe("2026-12-25T03:00:00Z");
    });

    test("querySecurityIncidentCounts returns null when DB is missing or throws, and reuses fresh snapshot cache", async () => {
        // Missing DB binding -> null (never fabricated 0).
        expect(await querySecurityIncidentCounts({})).toBeNull();

        // Failing D1 binding -> null (never fabricated 0).
        const warnSpy = vi.spyOn(console, "warn").mockImplementation(() => {});
        const brokenDb = {
            prepare: () => ({
                bind: () => ({
                    all: async () => {
                        throw new Error("D1 unavailable");
                    },
                    raw: async () => {
                        throw new Error("D1 unavailable");
                    },
                }),
                all: async () => {
                    throw new Error("D1 unavailable");
                },
                raw: async () => {
                    throw new Error("D1 unavailable");
                },
            }),
            batch: async () => {
                throw new Error("D1 unavailable");
            },
        };
        expect(await querySecurityIncidentCounts({ DB: brokenDb })).toBeNull();
        expect(warnSpy).toHaveBeenCalled();

        // Fresh snapshot cache entry -> reused without touching D1.
        securitySnapshotCache.set("open:5:0:0", {
            expiresAtMs: Date.now() + 60_000,
            snapshot: {
                timestamp: "2026-12-25T04:00:00Z",
                status_filter: "open",
                counts: {
                    open_total: 7,
                    open_critical: 1,
                    open_high: 2,
                    open_medium: 3,
                    open_low: 1,
                    resolved_total: 0,
                    dismissed_total: 0,
                },
                events_24h: 0,
                monitor: {
                    webhook_configured: true,
                    alert_min_severity: "medium",
                    railway_monthly_usd_threshold: 15,
                    allowed_countries: [],
                    baseline_initialized: true,
                },
                incidents: [],
                recent_events: [],
                known_origins: [],
                bot_security: null,
            },
        });

        const cached = await querySecurityIncidentCounts({ DB: brokenDb });
        expect(cached).not.toBeNull();
        expect(cached?.timestamp).toBe("2026-12-25T04:00:00Z");
        expect(cached?.counts.open_total).toBe(7);
        expect(cached?.counts.open_critical).toBe(1);
        expect(cached?.counts.open_high).toBe(2);
    });
});
