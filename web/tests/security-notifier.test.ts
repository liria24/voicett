import { describe, expect, test } from "vitest";

import type { EnvRecord } from "../server/utils/env";
import {
    isValidDiscordWebhookUrl,
    sendDiscordSecurityAlert,
    shouldNotifyIncident,
} from "../server/utils/security/notifier";
import type { SecurityIncidentItem } from "../shared/types/security";

const VALID_WEBHOOK =
    "https://discord.com/api/webhooks/123456789012345678/abcdefghijklmnopqrstuvwxyz1234567890";

const SAMPLE_INCIDENT: SecurityIncidentItem = {
    id: 7,
    fingerprint: "auth:owner_denied:999",
    category: "unauthorized_access",
    severity: "high",
    status: "open",
    title: "Non-owner login blocked @everyone",
    description: "Attempted sign-in from unknown IP",
    evidence: { ip: "203.0.113.10", country: "US" },
    occurrence_count: 3,
    first_seen_at: "2026-12-24T00:00:00Z",
    last_seen_at: "2026-12-24T00:05:00Z",
};

describe("security-notifier", () => {
    test("validates Discord webhook URLs strictly to prevent SSRF", () => {
        expect(isValidDiscordWebhookUrl(VALID_WEBHOOK)).toBe(true);
        expect(isValidDiscordWebhookUrl(`${VALID_WEBHOOK}?thread_id=987654321098765432`)).toBe(
            true,
        );
        expect(isValidDiscordWebhookUrl("http://169.254.169.254/latest/meta-data")).toBe(false);
        expect(isValidDiscordWebhookUrl("https://evil.example/api/webhooks/123/abc")).toBe(false);
        expect(isValidDiscordWebhookUrl("https://discord.com/api/v10/users/@me")).toBe(false);
    });

    test("respects minimum severity, initial-only alerting without repeat cooldowns, escalation override, and closed status muting", () => {
        const now = 1_766_534_400;
        expect(
            shouldNotifyIncident({
                severity: "low",
                minSeverity: "medium",
                lastNotifiedAtSec: null,
                nowSec: now,
            }),
        ).toBe(false);

        // Initial occurrence notifies when severity >= minSeverity.
        expect(
            shouldNotifyIncident({
                severity: "low",
                minSeverity: "low",
                lastNotifiedAtSec: null,
                nowSec: now,
            }),
        ).toBe(true);
        expect(
            shouldNotifyIncident({
                severity: "critical",
                minSeverity: "medium",
                lastNotifiedAtSec: null,
                nowSec: now,
                status: "open",
            }),
        ).toBe(true);

        // Once notified, open incidents never re-notify on periodic timers regardless of elapsed time.
        for (const severity of ["low", "medium", "high", "critical"] as const) {
            expect(
                shouldNotifyIncident({
                    severity,
                    minSeverity: "low",
                    lastNotifiedAtSec: now - 7 * 86400,
                    nowSec: now,
                    status: "open",
                }),
            ).toBe(false);
        }
        expect(
            shouldNotifyIncident({
                severity: "critical",
                minSeverity: "medium",
                lastNotifiedAtSec: now - 24 * 3600,
                nowSec: now,
                status: "open",
                category: "supply_chain",
                fingerprint: "secret:liria24/voicett:1",
            }),
        ).toBe(false);

        // Severity escalation while open notifies immediately even if previously notified.
        expect(
            shouldNotifyIncident({
                severity: "critical",
                minSeverity: "medium",
                lastNotifiedAtSec: now - 10,
                nowSec: now,
                status: "open",
                escalated: true,
            }),
        ).toBe(true);

        // Resolved / dismissed incidents never notify, even if escalated flag is set.
        expect(
            shouldNotifyIncident({
                severity: "critical",
                minSeverity: "medium",
                lastNotifiedAtSec: null,
                nowSec: now,
                status: "dismissed",
                escalated: true,
            }),
        ).toBe(false);
        expect(
            shouldNotifyIncident({
                severity: "critical",
                minSeverity: "medium",
                lastNotifiedAtSec: null,
                nowSec: now,
                status: "resolved",
                escalated: true,
            }),
        ).toBe(false);
    });

    test("sends Discord embed with allowed_mentions disabled, User-Agent, redirect error guard, and dashboard deep-link", async () => {
        let capturedUrl = "";
        let capturedBody = "";
        let capturedRedirect: RequestRedirect | undefined;
        let capturedUserAgent: string | null = null;
        const env: EnvRecord = {
            SECURITY_WEBHOOK_URL: VALID_WEBHOOK,
            PUBLIC_BASE_URL: "https://voicett.liria.me",
        };

        const res = await sendDiscordSecurityAlert(env, SAMPLE_INCIDENT, {
            fetchImpl: async (input, init) => {
                capturedUrl = String(input);
                capturedBody = String(init?.body ?? "");
                capturedRedirect = init?.redirect;
                capturedUserAgent = new Headers(init?.headers).get("user-agent");
                return new Response(null, { status: 204 });
            },
        });

        expect(res.sent).toBe(true);
        expect(capturedUrl).toBe(VALID_WEBHOOK);
        expect(capturedRedirect).toBe("error");
        expect(capturedUserAgent).toBe("voicett-web-security/1.0");
        const payload = JSON.parse(capturedBody) as {
            allowed_mentions: { parse: string[] };
            embeds: Array<{ title: string; url: string; color: number }>;
        };
        expect(payload.allowed_mentions).toEqual({ parse: [] });
        expect(payload.embeds[0]?.url).toBe("https://voicett.liria.me/admin/security?incident=7");
        expect(payload.embeds[0]?.title).toContain("[HIGH]");
    });

    test("skips empty sanitized evidence fields and returns non-ok HTTP status cleanly", async () => {
        let capturedBody = "";
        const env: EnvRecord = {
            SECURITY_WEBHOOK_URL: VALID_WEBHOOK,
        };
        const incidentWithControlOnly: SecurityIncidentItem = {
            ...SAMPLE_INCIDENT,
            evidence: {
                "\u0000\u0007": "value",
                control_val: "\u0000\u0007",
                valid_key: "ok",
            },
        };

        const res = await sendDiscordSecurityAlert(env, incidentWithControlOnly, {
            fetchImpl: async (_input, init) => {
                capturedBody = String(init?.body ?? "");
                return new Response(JSON.stringify({ message: "Invalid Form Body" }), {
                    status: 400,
                });
            },
        });

        expect(res).toEqual({ sent: false, status: 400, error: "discord_http_400" });
        const payload = JSON.parse(capturedBody) as {
            embeds: Array<{ fields: Array<{ name: string; value: string }> }>;
        };
        expect(
            payload.embeds[0]?.fields.every((f) => f.name.length > 0 && f.value.length > 0),
        ).toBe(true);
        expect(payload.embeds[0]?.fields.some((f) => f.name === "control_val")).toBe(false);
        expect(payload.embeds[0]?.fields.some((f) => f.name === "valid_key")).toBe(true);
    });

    test("redacts webhook secrets from diagnostic warning logs on delivery errors", async () => {
        const logged: unknown[][] = [];
        const origWarn = console.warn;
        console.warn = (...args: unknown[]) => {
            logged.push(args);
        };
        try {
            const res = await sendDiscordSecurityAlert(
                { SECURITY_WEBHOOK_URL: VALID_WEBHOOK },
                SAMPLE_INCIDENT,
                {
                    fetchImpl: async () => {
                        throw new Error(`Fetch failed for ${VALID_WEBHOOK}`);
                    },
                },
            );
            expect(res).toEqual({ sent: false, error: "webhook_network_error" });
        } finally {
            console.warn = origWarn;
        }
        const serialized = JSON.stringify(logged);
        expect(serialized).toContain("/api/webhooks/[redacted]");
        expect(serialized).not.toContain("abcdefghijklmnopqrstuvwxyz1234567890");
    });

    test("falls back to safe default origin when PUBLIC_BASE_URL has invalid scheme and sanitizes network errors", async () => {
        let capturedBody = "";
        const env: EnvRecord = {
            SECURITY_WEBHOOK_URL: VALID_WEBHOOK,
            PUBLIC_BASE_URL: "javascript:alert(1)",
        };

        const res = await sendDiscordSecurityAlert(env, SAMPLE_INCIDENT, {
            fetchImpl: async (_input, init) => {
                capturedBody = String(init?.body ?? "");
                return new Response(null, { status: 204 });
            },
        });
        expect(res.sent).toBe(true);
        const payload = JSON.parse(capturedBody) as { embeds: Array<{ url: string }> };
        expect(payload.embeds[0]?.url).toBe("https://voicett.liria.me/admin/security?incident=7");

        const netErr = await sendDiscordSecurityAlert(env, SAMPLE_INCIDENT, {
            fetchImpl: async () => {
                throw new Error("ECONNREFUSED 10.0.0.5:443 secret-internal-host");
            },
        });
        expect(netErr.sent).toBe(false);
        expect(netErr.error).toBe("webhook_network_error");

        const abortErr = await sendDiscordSecurityAlert(env, SAMPLE_INCIDENT, {
            fetchImpl: async () => {
                const err = new Error("aborted");
                err.name = "AbortError";
                throw err;
            },
        });
        expect(abortErr.sent).toBe(false);
        expect(abortErr.error).toBe("webhook_timeout");
    });

    test("skips safely when SECURITY_WEBHOOK_URL is unset or invalid", async () => {
        const res = await sendDiscordSecurityAlert({}, SAMPLE_INCIDENT);
        expect(res.sent).toBe(false);
        expect(res.error).toBe("webhook_unconfigured");
    });
});
