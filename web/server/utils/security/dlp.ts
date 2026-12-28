import type { H3Event } from "vite-hub/server";

import type { SecurityEventSource } from "../../../shared/types/security";
import { detectSensitiveSecretPatterns } from "../../../shared/utils/prompt-injection";
import type { EnvRecord } from "../env";
import { scheduleSecurityIncident } from "../security-store";

export interface OutboundDlpGuardParams {
    event?: H3Event;
    env: EnvRecord;
    fields: readonly (string | undefined)[];
    fingerprint: string;
    title: string;
    descriptionPrefix: string;
    evidence: Record<string, unknown>;
    source: SecurityEventSource;
    eventType: string;
    actorId?: string;
    path: string;
    summaryPrefix: string;
    metadata?: Record<string, unknown>;
}

/**
 * Shared outbound DLP guard for admin mutations and MCP write tools:
 * scans outbound text fields for sensitive secret/exfiltration patterns and asynchronously
 * records a high-severity prompt-injection/DLP incident when matched.
 */
export function runOutboundDlpGuard(params: OutboundDlpGuardParams): string[] {
    const hits = detectSensitiveSecretPatterns(...params.fields);
    if (hits.length === 0) {
        return hits;
    }
    const joinedHits = hits.join(", ");
    scheduleSecurityIncident(
        params.event,
        params.env,
        {
            fingerprint: params.fingerprint,
            category: "prompt_injection",
            severity: "high",
            title: params.title,
            description: `${params.descriptionPrefix} (${joinedHits}).`,
            evidence: {
                ...params.evidence,
                matched_rules: joinedHits,
                ...(params.actorId ? { actor: params.actorId } : {}),
            },
        },
        {
            source: params.source,
            eventType: params.eventType,
            actorId: params.actorId,
            path: params.path,
            summary: `${params.summaryPrefix}: ${joinedHits}`,
            metadata: {
                ...params.metadata,
                rules: hits,
            },
            alwaysRecordEvent: true,
        },
    );
    return hits;
}
