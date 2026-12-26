import { HTTPError } from "vite-hub/server";
import { beforeEach, describe, expect, test, vi } from "vitest";

import type { EnvRecord } from "../server/utils/env";
import {
    checkPresenceDlp,
    mapPresenceUpstreamError,
    parsePresenceUpdateBody,
} from "../server/utils/presence-validation";
import { VoicettApiError } from "../server/utils/voicett-client";
import { MAX_BOT_PRESENCE_TEXT_LEN, sanitizePresenceText } from "../shared/utils/presence-text";

const { mockScheduleSecurityIncident } = vi.hoisted(() => ({
    mockScheduleSecurityIncident: vi.fn(),
}));

vi.mock("../server/utils/security-store", () => ({
    scheduleSecurityIncident: mockScheduleSecurityIncident,
}));

describe("bot presence validation", () => {
    beforeEach(() => {
        mockScheduleSecurityIncident.mockReset();
    });

    test("sanitizes single-line text by collapsing whitespace controls and stripping control bytes", () => {
        expect(sanitizePresenceText("  hello\r\nworld\t!\u0000\u0007 ")).toBe("hello  world !");
        expect(sanitizePresenceText(" \n\t ")).toBe("");
    });

    test("accepts valid statuses, activity types, and 128-code-point multibyte messages", () => {
        const text128 = `${"あ".repeat(127)}🎵`;
        expect(
            parsePresenceUpdateBody({
                status: "DND",
                activity_type: "Listening",
                activity_text: `  ${text128}\n`,
            }),
        ).toEqual({
            status: "dnd",
            activity_type: "listening",
            activity_text: text128,
        });

        expect(
            parsePresenceUpdateBody({
                status: "online",
                activity_text: "Let me in with /join",
            }),
        ).toEqual({
            status: "online",
            activity_type: "custom",
            activity_text: "Let me in with /join",
        });
    });

    test("normalizes empty activity_text to none and clears text when activity_type is none", () => {
        expect(
            parsePresenceUpdateBody({
                status: "idle",
                activity_type: "playing",
                activity_text: "   \n\t ",
            }),
        ).toEqual({
            status: "idle",
            activity_type: "none",
            activity_text: "",
        });

        expect(
            parsePresenceUpdateBody({
                status: "invisible",
                activity_type: "none",
                activity_text: "should be cleared",
            }),
        ).toEqual({
            status: "invisible",
            activity_type: "none",
            activity_text: "",
        });
    });

    test("rejects invalid status, invalid activity_type, non-string text, and >128 code points", () => {
        expect(() => parsePresenceUpdateBody({ status: "offline" })).toThrow();
        expect(() =>
            parsePresenceUpdateBody({
                status: "online",
                activity_type: "streaming",
                activity_text: "hi",
            }),
        ).toThrow();
        expect(() =>
            parsePresenceUpdateBody({
                status: "online",
                activity_type: "custom",
                activity_text: 123,
            }),
        ).toThrow();
        expect(() =>
            parsePresenceUpdateBody({
                status: "online",
                activity_type: "custom",
                activity_text: "a".repeat(MAX_BOT_PRESENCE_TEXT_LEN + 1),
            }),
        ).toThrow();
    });

    test("checkPresenceDlp passes clean copy and records incident without leaking raw secret", () => {
        const env: EnvRecord = {};
        expect(
            checkPresenceDlp({
                env,
                source: "admin_api",
                actorId: "123456",
                activityText: "Let me in with /join",
            }),
        ).toEqual([]);
        expect(mockScheduleSecurityIncident).not.toHaveBeenCalled();

        const rawToken = "ghp_1234567890abcdef1234567890abcdef1234";
        const hits = checkPresenceDlp({
            env,
            source: "mcp",
            actorId: "123456",
            activityText: `status ${rawToken}`,
        });
        expect(hits).toContain("github_token");
        expect(mockScheduleSecurityIncident).toHaveBeenCalledTimes(1);
        const [, , incidentArg, eventArg] = mockScheduleSecurityIncident.mock.calls[0] as [
            unknown,
            unknown,
            { fingerprint: string; category: string; severity: string },
            { alwaysRecordEvent?: boolean; eventType: string },
        ];
        expect(incidentArg.fingerprint).toBe("dlp:mcp:presence");
        expect(incidentArg.category).toBe("prompt_injection");
        expect(incidentArg.severity).toBe("high");
        expect(eventArg.alwaysRecordEvent).toBe(true);
        expect(eventArg.eventType).toBe("dlp_presence_blocked");
        expect(JSON.stringify(incidentArg)).not.toContain(rawToken);
        expect(JSON.stringify(eventArg)).not.toContain(rawToken);
    });

    test("mapPresenceUpstreamError maps 400, 429, and 503 to HTTPError and rethrows others", () => {
        const expectHttp = (status: number, expectedCode: string): void => {
            try {
                mapPresenceUpstreamError(new VoicettApiError(status, "upstream_http_error", "err"));
                expect.unreachable("should throw");
            } catch (err) {
                expect(err).toBeInstanceOf(HTTPError);
                const httpErr = err as HTTPError;
                expect(httpErr.status).toBe(status);
                expect((httpErr.data as { error?: string } | undefined)?.error).toBe(expectedCode);
            }
        };

        expectHttp(400, "invalid_request");
        expectHttp(429, "rate_limited");
        expectHttp(503, "service_unavailable");

        const passthrough = new VoicettApiError(502, "upstream_unreachable", "down");
        expect(() => mapPresenceUpstreamError(passthrough)).toThrow(passthrough);
    });
});
