import { describe, expect, test } from "vitest";

import {
    extractIncidentHighlights,
    formatIncidentEvidenceEntries,
    formatIncidentStatus,
    formatSecurityCategory,
    incidentStatusAriaLabel,
    incidentStatusIcon,
    incidentStatusIconClass,
    normalizeIncidentTitle,
} from "../app/utils/security-styles";

describe("security-styles", () => {
    test("formats supply_chain category in sentence case", () => {
        expect(formatSecurityCategory("supply_chain")).toBe("Supply chain");
    });

    test("formats 3-state incident statuses and unified severity-colored status icons", () => {
        expect(formatIncidentStatus("open")).toBe("Open");
        expect(formatIncidentStatus("resolved")).toBe("Resolved");
        expect(formatIncidentStatus("dismissed")).toBe("Dismissed");

        expect(incidentStatusIcon("open")).toBe("i-ph-record");
        expect(incidentStatusIcon("resolved")).toBe("i-ph-check-circle");
        expect(incidentStatusIcon("dismissed")).toBe("i-ph-prohibit");

        const criticalTone = incidentStatusIconClass("open", "critical");
        const mediumTone = incidentStatusIconClass("open", "medium");
        const lowTone = incidentStatusIconClass("open", "low");
        const resolvedTone = incidentStatusIconClass("resolved", "critical");
        const dismissedTone = incidentStatusIconClass("dismissed", "critical");
        expect(new Set([criticalTone, mediumTone, lowTone, resolvedTone, dismissedTone]).size).toBe(
            5,
        );
        for (const cls of [criticalTone, mediumTone, lowTone, resolvedTone, dismissedTone]) {
            expect(cls.trim().length).toBeGreaterThan(0);
        }

        expect(incidentStatusAriaLabel("open", "high")).toBe("Open (High)");
        expect(incidentStatusAriaLabel("resolved", "high")).toBe("Resolved");
        expect(incidentStatusAriaLabel("dismissed", "low")).toBe("Dismissed");
    });

    test("normalizes legacy duplicated supply-chain titles cleanly", () => {
        const normalized = normalizeIncidentTitle({
            title: "[CRITICAL] zip (liry24/voicevox_core): zip: Critical Parser Differential",
            evidence: {
                repo: "liry24/voicevox_core",
                package: "zip",
            },
        });
        expect(normalized).toBe("zip: Critical Parser Differential");
    });

    test("extracts concise highlights for supply_chain and unauthorized_access incidents", () => {
        expect(
            extractIncidentHighlights({
                category: "supply_chain",
                evidence: {
                    repo: "liry24/voicevox_core",
                    package: "zip",
                    fixed_version: "9.0.5",
                },
            }),
        ).toEqual(["voicevox_core", "zip -> 9.0.5"]);

        expect(
            extractIncidentHighlights({
                category: "unauthorized_access",
                evidence: {
                    ip: "203.0.113.42",
                    country: "US",
                    hits_5m: 12,
                },
            }),
        ).toEqual(["203.0.113.42 (US)", "12 hits / 5m"]);
    });

    test("formats evidence labels, USD amounts, scanner names, and safe HTTPS links", () => {
        const entries = formatIncidentEvidenceEntries({
            repo: "liry24/voicevox_core",
            source: "osv",
            metered_monthly_usd: 4.6,
            route_kind: "admin_api",
            url: "https://osv.dev/vulnerability/GHSA-m665-v7pm-7grj",
            user_agent: "https://evil.example/phish",
            bad_url: "javascript:alert(1)",
        });

        expect(entries.find((e) => e.key === "repo")).toMatchObject({
            label: "Repository",
            mono: true,
        });
        expect(entries.find((e) => e.key === "route_kind")).toMatchObject({
            label: "Route boundary",
            value: "admin_api",
            mono: true,
        });
        expect(entries.find((e) => e.key === "source")?.value).toBe("OSV.dev");
        expect(entries.find((e) => e.key === "metered_monthly_usd")?.value).toBe("$4.60");
        expect(entries.find((e) => e.key === "url")?.href).toBe(
            "https://osv.dev/vulnerability/GHSA-m665-v7pm-7grj",
        );
        // Untrusted non-url fields must never be linkified.
        expect(entries.find((e) => e.key === "user_agent")?.href).toBeUndefined();
        expect(entries.find((e) => e.key === "bad_url")?.href).toBeUndefined();

        // URLs embedding credentials must also be rejected from linkification.
        const credEntries = formatIncidentEvidenceEntries({
            url: "https://user:pass@evil.example/advisory",
        });
        expect(credEntries[0]?.href).toBeUndefined();
    });
});
