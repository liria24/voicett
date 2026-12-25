import { describe, expect, test } from "vitest";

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
import setChangelogStatus from "../server/mcp/tools/set_changelog_status";
import updateFeedbackStatus from "../server/mcp/tools/update_feedback_status";
import updateSecurityIncident from "../server/mcp/tools/update_security_incident";
import upsertChangelog from "../server/mcp/tools/upsert_changelog";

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
});
