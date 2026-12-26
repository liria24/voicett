import type { H3Event } from "vite-hub/server";
import { afterEach, describe, expect, test, vi } from "vitest";

import type { VoicettMcpCaller } from "../server/mcp";
import createFeedbackIssue from "../server/mcp/tools/create_feedback_issue";
import deleteChangelog from "../server/mcp/tools/delete_changelog";
import getCost from "../server/mcp/tools/get_cost";
import getOverview from "../server/mcp/tools/get_overview";
import getPackageUpdates from "../server/mcp/tools/get_package_updates";
import getSecuritySummary from "../server/mcp/tools/get_security_summary";
import getSourceControl from "../server/mcp/tools/get_source_control";
import getUptime from "../server/mcp/tools/get_uptime";
import getUsage from "../server/mcp/tools/get_usage";
import listChangelog from "../server/mcp/tools/list_changelog";
import listFeedback from "../server/mcp/tools/list_feedback";
import listSecurityIncidents from "../server/mcp/tools/list_security_incidents";
import setBotPresence from "../server/mcp/tools/set_bot_presence";
import setChangelogStatus from "../server/mcp/tools/set_changelog_status";
import updateFeedbackStatus from "../server/mcp/tools/update_feedback_status";
import updateSecurityIncident from "../server/mcp/tools/update_security_incident";
import upsertChangelog from "../server/mcp/tools/upsert_changelog";
import { resetVoicettCacheForTest } from "../server/utils/voicett-client";

const { mockScheduleSecurityIncident, mockGetRuntimeEnv } = vi.hoisted(() => ({
    mockScheduleSecurityIncident: vi.fn(),
    mockGetRuntimeEnv: vi.fn(),
}));

vi.mock("../server/utils/security-store", () => ({
    scheduleSecurityIncident: mockScheduleSecurityIncident,
}));

vi.mock("../server/utils/runtime-env", () => ({
    getRuntimeEnv: mockGetRuntimeEnv,
}));

describe("ViteHub MCP tool definitions", () => {
    const readOnlyTools = [
        ["get_overview", getOverview],
        ["get_uptime", getUptime],
        ["get_usage", getUsage],
        ["get_cost", getCost],
        ["list_feedback", listFeedback],
        ["list_changelog", listChangelog],
        ["get_source_control", getSourceControl],
        ["get_package_updates", getPackageUpdates],
        ["get_security_summary", getSecuritySummary],
        ["list_security_incidents", listSecurityIncidents],
    ] as const;

    test("all read-only monitoring tools declare readOnlyHint and descriptions", () => {
        for (const [name, tool] of readOnlyTools) {
            expect(tool.description.length, `${name} description`).toBeGreaterThan(20);
            expect(tool.annotations?.readOnlyHint, `${name} readOnlyHint`).toBe(true);
            expect(typeof tool.handler, `${name} handler`).toBe("function");
        }
    });

    test("update_feedback_status declares non-readonly idempotent mutation", () => {
        expect(updateFeedbackStatus.description.length).toBeGreaterThan(20);
        expect(updateFeedbackStatus.annotations?.readOnlyHint).toBe(false);
        expect(updateFeedbackStatus.annotations?.destructiveHint).toBe(false);
        expect(updateFeedbackStatus.annotations?.idempotentHint).toBe(true);
        expect(typeof updateFeedbackStatus.handler).toBe("function");
    });

    test("create_feedback_issue declares non-readonly idempotent external mutation", () => {
        expect(createFeedbackIssue.description.length).toBeGreaterThan(20);
        expect(createFeedbackIssue.annotations?.readOnlyHint).toBe(false);
        expect(createFeedbackIssue.annotations?.destructiveHint).toBe(false);
        expect(createFeedbackIssue.annotations?.idempotentHint).toBe(true);
        expect(createFeedbackIssue.annotations?.openWorldHint).toBe(true);
        expect(typeof createFeedbackIssue.handler).toBe("function");
    });

    test("update_security_incident declares non-readonly idempotent mutation", () => {
        expect(updateSecurityIncident.description.length).toBeGreaterThan(20);
        expect(updateSecurityIncident.annotations?.readOnlyHint).toBe(false);
        expect(updateSecurityIncident.annotations?.destructiveHint).toBe(false);
        expect(updateSecurityIncident.annotations?.idempotentHint).toBe(true);
        expect(typeof updateSecurityIncident.handler).toBe("function");
    });

    test("changelog write tools declare accurate mutation annotations", () => {
        expect(upsertChangelog.description.length).toBeGreaterThan(20);
        expect(upsertChangelog.annotations?.readOnlyHint).toBe(false);
        expect(upsertChangelog.annotations?.destructiveHint).toBe(false);
        expect(upsertChangelog.annotations?.idempotentHint).toBe(true);
        expect(typeof upsertChangelog.handler).toBe("function");

        expect(setChangelogStatus.description.length).toBeGreaterThan(20);
        expect(setChangelogStatus.annotations?.readOnlyHint).toBe(false);
        expect(setChangelogStatus.annotations?.destructiveHint).toBe(false);
        expect(setChangelogStatus.annotations?.idempotentHint).toBe(true);
        expect(typeof setChangelogStatus.handler).toBe("function");

        expect(deleteChangelog.description.length).toBeGreaterThan(20);
        expect(deleteChangelog.annotations?.readOnlyHint).toBe(false);
        expect(deleteChangelog.annotations?.destructiveHint).toBe(true);
        expect(deleteChangelog.annotations?.idempotentHint).toBe(true);
        expect(typeof deleteChangelog.handler).toBe("function");
    });

    test("set_bot_presence declares non-readonly idempotent mutation", () => {
        expect(setBotPresence.description.length).toBeGreaterThan(20);
        expect(setBotPresence.annotations?.readOnlyHint).toBe(false);
        expect(setBotPresence.annotations?.destructiveHint).toBe(false);
        expect(setBotPresence.annotations?.idempotentHint).toBe(true);
        expect(setBotPresence.annotations?.openWorldHint).toBe(false);
        expect(typeof setBotPresence.handler).toBe("function");
    });
});

describe("set_bot_presence MCP handler", () => {
    afterEach(() => {
        vi.restoreAllMocks();
        mockScheduleSecurityIncident.mockReset();
        mockGetRuntimeEnv.mockReset();
        resetVoicettCacheForTest();
    });

    function makeEvent(): H3Event {
        mockGetRuntimeEnv.mockReturnValue({
            VOICETT_API_BASE_URL: "https://api.voicett.liria.me",
            VOICETT_OIDC: {
                getToken: async () => "test-jwt",
            },
        });
        return {
            req: {
                url: "https://voicett.liria.me/mcp",
                headers: new Headers(),
            },
        } as unknown as H3Event;
    }

    const caller: VoicettMcpCaller = {
        userId: "u1",
        discordId: "111111111111111111",
        name: "Owner",
        clientName: "test-mcp",
    };

    test("supports partial merge, reset, conflict/validation rejection, DLP block, and error mapping", async () => {
        const calls: Array<{ method: string; path: string; body?: unknown }> = [];
        let currentState = {
            status: "dnd",
            activity_type: "listening",
            activity_text: "/join commands",
        };
        let forcePutStatus: number | null = null;

        vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
            const url = new URL(String(input));
            const method = init?.method ?? "GET";
            const parsedBody =
                typeof init?.body === "string" ? (JSON.parse(init.body) as unknown) : undefined;
            calls.push({ method, path: url.pathname, body: parsedBody });

            if (method === "GET" && url.pathname === "/v1/admin/presence") {
                return new Response(
                    JSON.stringify({
                        timestamp: "2026-12-26T00:00:00Z",
                        presence: currentState,
                        default_presence: {
                            status: "online",
                            activity_type: "custom",
                            activity_text: "Let me in with /join",
                        },
                        is_default: false,
                        discord_connected: true,
                        applied_live: true,
                        pending_sync: false,
                    }),
                    { status: 200 },
                );
            }
            if (method === "PUT" && url.pathname === "/v1/admin/presence") {
                if (forcePutStatus !== null) {
                    return new Response("err", { status: forcePutStatus });
                }
                const next = parsedBody as typeof currentState;
                currentState = next;
                return new Response(
                    JSON.stringify({
                        timestamp: "2026-12-26T00:00:00Z",
                        presence: currentState,
                        default_presence: {
                            status: "online",
                            activity_type: "custom",
                            activity_text: "Let me in with /join",
                        },
                        is_default: false,
                        discord_connected: true,
                        applied_live: true,
                        pending_sync: false,
                    }),
                    { status: 200 },
                );
            }
            if (method === "DELETE" && url.pathname === "/v1/admin/presence") {
                currentState = {
                    status: "online",
                    activity_type: "custom",
                    activity_text: "Let me in with /join",
                };
                return new Response(
                    JSON.stringify({
                        timestamp: "2026-12-26T00:00:00Z",
                        presence: currentState,
                        default_presence: currentState,
                        is_default: true,
                        discord_connected: true,
                        applied_live: true,
                        pending_sync: false,
                    }),
                    { status: 200 },
                );
            }
            return new Response("not found", { status: 404 });
        });

        const ctx = {
            event: makeEvent(),
            caller,
            elicit: vi.fn(),
        } as unknown as Parameters<typeof setBotPresence.handler>[1];

        // 1. Partial update preserves current activity_type and activity_text.
        await setBotPresence.handler({ reset: false, status: "idle" }, ctx);
        expect(calls.at(-1)).toEqual({
            method: "PUT",
            path: "/v1/admin/presence",
            body: {
                status: "idle",
                activity_type: "listening",
                activity_text: "/join commands",
            },
        });

        // 2. Clearing via empty string normalizes to activity_type="none".
        await setBotPresence.handler({ reset: false, activity_text: "" }, ctx);
        expect(calls.at(-1)?.body).toEqual({
            status: "idle",
            activity_type: "none",
            activity_text: "",
        });

        // 3. Setting non-none activity_type when current text is empty rejects clearly.
        await expect(
            setBotPresence.handler({ reset: false, activity_type: "playing" }, ctx),
        ).rejects.toThrow(/non-empty activity_text/i);

        // 4. Conflicting reset=true with explicit fields rejects cleanly.
        await expect(setBotPresence.handler({ reset: true, status: "dnd" }, ctx)).rejects.toThrow(
            /Cannot combine reset=true/i,
        );

        // 5. >128 Unicode code points rejects cleanly.
        await expect(
            setBotPresence.handler(
                { reset: false, status: "online", activity_text: "あ".repeat(129) },
                ctx,
            ),
        ).rejects.toThrow(/at most 128 characters/i);

        // 6. DLP blocks secret leakage before touching Go upstream.
        const beforeDlpCount = calls.length;
        await expect(
            setBotPresence.handler(
                {
                    reset: false,
                    status: "online",
                    activity_type: "custom",
                    activity_text: "ghp_1234567890abcdef1234567890abcdef1234",
                },
                ctx,
            ),
        ).rejects.toThrow(/Blocked bot presence update/i);
        expect(calls.length).toBe(beforeDlpCount);
        expect(mockScheduleSecurityIncident).toHaveBeenCalledTimes(1);

        // 7. Reset sends DELETE /v1/admin/presence.
        await setBotPresence.handler({ reset: true }, ctx);
        expect(calls.at(-1)).toEqual({
            method: "DELETE",
            path: "/v1/admin/presence",
            body: undefined,
        });

        // 8. Upstream 429 and 503 map to friendly McpToolError messages.
        forcePutStatus = 429;
        await expect(
            setBotPresence.handler(
                { reset: false, status: "online", activity_type: "custom", activity_text: "ok" },
                ctx,
            ),
        ).rejects.toThrow(/rate-limited/i);

        forcePutStatus = 503;
        await expect(
            setBotPresence.handler(
                { reset: false, status: "online", activity_type: "custom", activity_text: "ok" },
                ctx,
            ),
        ).rejects.toThrow(/temporarily unavailable/i);
    });
});
