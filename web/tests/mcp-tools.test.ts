import { describe, expect, test } from "bun:test";
import createFeedbackIssue from "../server/mcp/tools/create_feedback_issue";
import getCost from "../server/mcp/tools/get_cost";
import getOverview from "../server/mcp/tools/get_overview";
import getPackageUpdates from "../server/mcp/tools/get_package_updates";
import getSourceControl from "../server/mcp/tools/get_source_control";
import getUptime from "../server/mcp/tools/get_uptime";
import getUsage from "../server/mcp/tools/get_usage";
import listFeedback from "../server/mcp/tools/list_feedback";
import updateFeedbackStatus from "../server/mcp/tools/update_feedback_status";

describe("ViteHub MCP tool definitions", () => {
    const readOnlyTools = [
        ["get_overview", getOverview],
        ["get_uptime", getUptime],
        ["get_usage", getUsage],
        ["get_cost", getCost],
        ["list_feedback", listFeedback],
        ["get_source_control", getSourceControl],
        ["get_package_updates", getPackageUpdates],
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
});
