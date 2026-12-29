import { defineMcpHooks } from "vite-hub/mcp";
import { HTTPError } from "vite-hub/server";

import { verifyAuthoritativeBotOwner } from "./utils/owner-boundary";
import { getRuntimeEnv, scheduleWaitUntil } from "./utils/runtime-env";
import { recordSecurityEvent, scheduleSecurityIncident } from "./utils/security-store";
import {
    AUTH_401_BURST_THRESHOLD,
    classifyAuth401BurstSeverity,
    extractRequestNetworkInfo,
    securityBurstTracker,
    shouldSampleBurstIncident,
} from "./utils/security/request";

const MCP_AUTH_WINDOW_MS = 5 * 60_000;
const MCP_ABUSE_WINDOW_MS = 10 * 60_000;
const MCP_WRITE_TOOLS = new Set([
    "update_feedback_status",
    "create_feedback_issue",
    "update_security_incident",
    "upsert_changelog",
    "set_changelog_status",
    "delete_changelog",
    "set_bot_presence",
]);

export interface VoicettMcpCaller {
    userId: string;
    discordId: string;
    name: string;
    clientName: string | undefined;
}

export default defineMcpHooks({
    async resolveCaller({ event, caller }): Promise<VoicettMcpCaller> {
        const env = getRuntimeEnv(event);

        if (!caller) {
            const net = extractRequestNetworkInfo(event);
            const ipKey = net.ipAddress ?? "unknown";
            const hits = securityBurstTracker.record(`mcp_401:${ipKey}`, MCP_AUTH_WINDOW_MS);
            if (shouldSampleBurstIncident(hits, AUTH_401_BURST_THRESHOLD)) {
                const severity = classifyAuth401BurstSeverity(hits);
                scheduleSecurityIncident(
                    event,
                    env,
                    {
                        fingerprint: `mcp:401_burst:${ipKey}`,
                        category: "unauthorized_access",
                        severity,
                        title: `Unauthenticated MCP access burst (${ipKey})`,
                        description: `Detected ${hits} unauthenticated MCP requests from ${ipKey} within 5 minutes.`,
                        evidence: {
                            ip: net.ipAddress,
                            country: net.country,
                            asn: net.asn,
                            user_agent: net.userAgent,
                            hits_5m: hits,
                        },
                    },
                    {
                        source: "mcp",
                        eventType: "mcp_auth_burst",
                        net,
                        path: net.path ?? "/mcp",
                        summary: `Blocked ${hits} unauthenticated MCP requests from ${ipKey}`,
                    },
                );
            }
            throw new HTTPError({
                status: 401,
                message: "Authentication is required.",
            });
        }
        // C3: Per-request authoritative D1 user + owner verification bypassing any stale cookieCache.
        const verified = await verifyAuthoritativeBotOwner(
            env,
            caller.user as Record<string, unknown>,
            {
                waitUntil: (promise) => scheduleWaitUntil(event, promise),
            },
        );
        const discordId = verified.discordId;
        if (!verified.ok) {
            const net = extractRequestNetworkInfo(event);
            scheduleSecurityIncident(
                event,
                env,
                {
                    fingerprint: `mcp:forbidden:${discordId || caller.user.id}`,
                    category: "mcp_abuse",
                    severity: "high",
                    title: `Non-owner MCP access blocked (${discordId || caller.user.id})`,
                    description: `Authenticated non-owner user attempted to access the voicett Admin MCP server (${verified.reason ?? "forbidden"}).`,
                    evidence: {
                        user_id: caller.user.id,
                        discord_id: discordId || undefined,
                        reason: verified.reason,
                        client_name: caller.clientName,
                        ip: net.ipAddress,
                        country: net.country,
                    },
                },
                {
                    source: "mcp",
                    eventType: "mcp_forbidden",
                    actorId: discordId || caller.user.id,
                    net,
                    path: net.path ?? "/mcp",
                    summary: `Rejected non-owner MCP caller (${caller.clientName ?? "unknown"})`,
                },
            );
            throw new HTTPError({
                status: 403,
                message: "Only voicett bot owners may access this MCP server.",
            });
        }
        return {
            userId: caller.user.id,
            discordId,
            name: caller.user.name ?? "Owner",
            clientName: caller.clientName,
        };
    },

    onToolCall({ name, caller, event, durationMs, result }) {
        const failed = result.isError === true;
        console.info("mcp.tool_call", {
            tool: name,
            client: caller?.clientName ?? "unknown",
            durationMs,
            failed,
        });

        const actor = caller?.discordId ?? caller?.userId ?? "unknown";
        const isWrite = MCP_WRITE_TOOLS.has(name);

        const totalCalls = securityBurstTracker.record(`mcp_calls:${actor}`, MCP_ABUSE_WINDOW_MS);
        const writeCalls = isWrite
            ? securityBurstTracker.record(`mcp_writes:${actor}`, MCP_ABUSE_WINDOW_MS)
            : 0;
        const errorCalls = failed
            ? securityBurstTracker.record(`mcp_errors:${actor}`, MCP_ABUSE_WINDOW_MS)
            : 0;

        const writeAnomaly = shouldSampleBurstIncident(writeCalls, 10);
        const volumeAnomaly = shouldSampleBurstIncident(totalCalls, 60);
        const errorAnomaly = shouldSampleBurstIncident(errorCalls, 15);

        if (!isWrite && !writeAnomaly && !volumeAnomaly && !errorAnomaly) {
            return;
        }

        const env = getRuntimeEnv(event);
        const net = extractRequestNetworkInfo(event);
        const clientName = caller?.clientName ?? "unknown";

        if (writeAnomaly || volumeAnomaly || errorAnomaly) {
            const kind = writeAnomaly
                ? "write_burst"
                : errorAnomaly
                  ? "error_burst"
                  : "volume_burst";
            scheduleSecurityIncident(
                event,
                env,
                {
                    fingerprint: `mcp:anomaly:${kind}:${actor}`,
                    category: "mcp_abuse",
                    severity: "high",
                    title: `Anomalous MCP tool activity (${kind.replace("_", " ")})`,
                    description: `MCP client "${clientName}" (actor ${actor}) triggered abnormal activity on tool "${name}" (writes=${writeCalls}, calls=${totalCalls}, errors=${errorCalls} in 10m).`,
                    evidence: {
                        tool: name,
                        client: clientName,
                        actor,
                        ip: net.ipAddress,
                        country: net.country,
                        calls_10m: totalCalls,
                        writes_10m: writeCalls,
                        errors_10m: errorCalls,
                    },
                },
                {
                    source: "mcp",
                    eventType: isWrite ? "mcp_write_tool" : "mcp_anomaly",
                    actorId: actor,
                    net,
                    path: `mcp:${name}`,
                    summary: `MCP tool ${name} (${failed ? "error" : "ok"}, ${durationMs}ms) via ${clientName}`,
                    metadata: { client: clientName, duration_ms: durationMs, failed },
                },
            );
            return;
        }

        scheduleWaitUntil(
            event,
            recordSecurityEvent(env, {
                source: "mcp",
                eventType: "mcp_write_tool",
                severity: "info",
                actorId: actor,
                ipAddress: net.ipAddress,
                country: net.country,
                asn: net.asn,
                userAgent: net.userAgent,
                path: `mcp:${name}`,
                summary: `MCP tool ${name} (${failed ? "error" : "ok"}, ${durationMs}ms) via ${clientName}`,
                metadata: { client: clientName, duration_ms: durationMs, failed },
            }),
        );
    },
});
