import { defineHandler } from "vite-hub/server";

import { getRuntimeEnv } from "../utils/runtime-env";
import {
    classifyEdgeProbeSeverity,
    classifyHighRiskProbePath,
    EDGE_SCANNER_BURST_THRESHOLD,
    extractPathnameFast,
    extractRequestNetworkInfo,
    securityBurstTracker,
    shouldSampleBurstIncident,
} from "../utils/security-request";
import { scheduleSecurityIncident } from "../utils/security-store";

const PROBE_WINDOW_MS = 5 * 60_000;

/**
 * Lightweight edge probe detector for autonomous scanners targeting sensitive dotfiles or
 * well-known exploit paths. Normal routes exit in O(1) via pathname slice before any header
 * or URL parsing.
 */
export default defineHandler((event) => {
    const pathname = extractPathnameFast(event.req.url);
    const kind = classifyHighRiskProbePath(pathname);
    if (!kind) {
        return;
    }

    const net = extractRequestNetworkInfo(event);
    const ipKey = net.ipAddress ?? "unknown";
    const count = securityBurstTracker.record(`edge_probe:${ipKey}`, PROBE_WINDOW_MS);

    const sampleThreshold = kind === "secret_probe" ? 1 : EDGE_SCANNER_BURST_THRESHOLD;
    if (shouldSampleBurstIncident(count, sampleThreshold)) {
        const env = getRuntimeEnv(event);
        const severity = classifyEdgeProbeSeverity(count);
        scheduleSecurityIncident(
            event,
            env,
            {
                fingerprint: `edge:probe:${ipKey}`,
                category: "unauthorized_access",
                severity,
                title:
                    kind === "secret_probe"
                        ? `Sensitive dotfile probe (${pathname})`
                        : `Autonomous scanner probe burst (${ipKey})`,
                description: `Blocked suspicious probe to ${pathname} from ${ipKey}${net.country ? ` (${net.country})` : ""} (${count} hits in 5m).`,
                evidence: {
                    ip: net.ipAddress,
                    country: net.country,
                    asn: net.asn,
                    path: pathname,
                    user_agent: net.userAgent,
                    hits_5m: count,
                },
            },
            {
                source: "web_edge",
                eventType: kind,
                net,
                path: pathname,
                summary: `Blocked ${kind} request to ${pathname}`,
                metadata: { hits_5m: count },
            },
        );
    }

    return new Response("Not Found", {
        status: 404,
        headers: {
            "Content-Type": "text/plain; charset=utf-8",
            "Cache-Control": "no-store",
            "X-Content-Type-Options": "nosniff",
        },
    });
});
