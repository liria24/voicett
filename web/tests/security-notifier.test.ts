import { describe, expect, test } from "bun:test";

import type { EnvRecord } from "../server/utils/env";
import {
    isValidDiscordWebhookUrl,
    sendDiscordSecurityAlert,
    shouldNotifyIncident,
} from "../server/utils/security-notifier";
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

    test("respects minimum severity, cooldown windows, and escalation override", () => {
        const now = 1_766_534_400;
        expect(
            shouldNotifyIncident({
                severity: "low",
                minSeverity: "medium",
                lastNotifiedAtSec: null,
                nowSec: now,
            }),
        ).toBe(false);

        expect(
            shouldNotifyIncident({
                severity: "high",
                minSeverity: "medium",
                lastNotifiedAtSec: now - 300,
                nowSec: now,
            }),
        ).toBe(false);

        expect(
            shouldNotifyIncident({
                severity: "high",
                minSeverity: "medium",
                lastNotifiedAtSec: now - 3601,
                nowSec: now,
            }),
        ).toBe(true);

        // Severity escalation bypasses cooldown immediately.
        expect(
            shouldNotifyIncident({
                severity: "critical",
                minSeverity: "medium",
                lastNotifiedAtSec: now - 10,
                nowSec: now,
                escalated: true,
            }),
        ).toBe(true);
    });

    test("sends Discord embed with allowed_mentions disabled, redirect error guard, and dashboard deep-link", async () => {
        let capturedUrl = "";
        let capturedBody = "";
        let capturedRedirect: RequestRedirect | undefined;
        const env: EnvRecord = {
            SECURITY_WEBHOOK_URL: VALID_WEBHOOK,
            PUBLIC_BASE_URL: "https://voicett.liria.me",
        };

        const res = await sendDiscordSecurityAlert(env, SAMPLE_INCIDENT, {
            fetchImpl: async (input, init) => {
                capturedUrl = String(input);
                capturedBody = String(init?.body ?? "");
                capturedRedirect = init?.redirect;
                return new Response(null, { status: 204 });
            },
        });

        expect(res.sent).toBe(true);
        expect(capturedUrl).toBe(VALID_WEBHOOK);
        expect(capturedRedirect).toBe("error");
        const payload = JSON.parse(capturedBody) as {
            allowed_mentions: { parse: string[] };
            embeds: Array<{ title: string; url: string; color: number }>;
        };
        expect(payload.allowed_mentions).toEqual({ parse: [] });
        expect(payload.embeds[0]?.url).toBe("https://voicett.liria.me/admin/security?incident=7");
        expect(payload.embeds[0]?.title).toContain("[HIGH]");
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
