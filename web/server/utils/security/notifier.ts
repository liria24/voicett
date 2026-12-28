import { SECURITY_INCIDENT_SEVERITIES } from "../../../shared/constants/domain";
import type {
    SecurityIncidentCategory,
    SecurityIncidentItem,
    SecurityIncidentSeverity,
    SecurityIncidentStatus,
} from "../../../shared/types/security";
import { normalizeEnum } from "../../../shared/utils/text";
import { DEFAULT_EDGE_CACHE_ORIGIN } from "../edge-cache";
import { readEnvString } from "../env";
import type { EnvRecord } from "../env";
import { cancelResponseBody, fetchWithTimeout } from "../http-client";
import type { FetchLike } from "../http-client";
import { resolvePublicOrigin } from "../origin";
import { sanitizeBoundedText } from "./request";

const WEBHOOK_TIMEOUT_MS = 5_000;

const SEVERITY_RANK: Record<SecurityIncidentSeverity, number> = {
    low: 1,
    medium: 2,
    high: 3,
    critical: 4,
};

const SEVERITY_COLOR: Record<SecurityIncidentSeverity, number> = {
    critical: 0xdc2626,
    high: 0xea580c,
    medium: 0xd97706,
    low: 0x2563eb,
};

const COOLDOWN_SECONDS_BY_SEVERITY: Record<SecurityIncidentSeverity, number | null> = {
    critical: 60 * 60,
    high: 6 * 60 * 60,
    medium: 24 * 60 * 60,
    low: null,
};

const SECRET_SCANNING_REMINDER_SECONDS = 6 * 60 * 60;

const DISCORD_WEBHOOK_RE =
    /^https:\/\/(?:(?:canary|ptb)\.)?discord(?:app)?\.com\/api\/webhooks\/\d{17,22}\/[A-Za-z0-9_-]{20,128}(?:\?thread_id=\d{17,22})?$/;

const WEBHOOK_TOKEN_REDACT_RE = /\/api\/webhooks\/\d+\/[A-Za-z0-9_-]+/g;

function redactWebhookSecrets(raw: string): string {
    return raw.replaceAll(WEBHOOK_TOKEN_REDACT_RE, "/api/webhooks/[redacted]");
}

export function isValidDiscordWebhookUrl(raw: string | undefined): raw is string {
    if (!raw) {
        return false;
    }
    return DISCORD_WEBHOOK_RE.test(raw.trim());
}

export function readSecurityWebhookUrl(env: EnvRecord): string | null {
    const raw = readEnvString(env, "SECURITY_WEBHOOK_URL");
    return isValidDiscordWebhookUrl(raw) ? raw.trim() : null;
}

export function readAlertMinSeverity(env: EnvRecord): SecurityIncidentSeverity {
    return normalizeEnum(
        readEnvString(env, "SECURITY_ALERT_MIN_SEVERITY"),
        SECURITY_INCIDENT_SEVERITIES,
        "medium",
    );
}

export function compareSeverity(a: SecurityIncidentSeverity, b: SecurityIncidentSeverity): number {
    return SEVERITY_RANK[a] - SEVERITY_RANK[b];
}

export function shouldNotifyIncident(params: {
    severity: SecurityIncidentSeverity;
    minSeverity: SecurityIncidentSeverity;
    lastNotifiedAtSec: number | null;
    nowSec: number;
    escalated?: boolean;
    status?: SecurityIncidentStatus;
    category?: SecurityIncidentCategory;
    fingerprint?: string;
}): boolean {
    if (SEVERITY_RANK[params.severity] < SEVERITY_RANK[params.minSeverity]) {
        return false;
    }
    if (params.status === "resolved" || params.status === "false_positive") {
        return false;
    }
    if (params.escalated) {
        return true;
    }
    if (params.status === "acknowledged") {
        return false;
    }
    if (params.lastNotifiedAtSec === null || params.lastNotifiedAtSec <= 0) {
        return true;
    }
    if (params.category === "supply_chain") {
        const lowerFp = params.fingerprint?.toLowerCase() ?? "";
        if (lowerFp.startsWith("cve:")) {
            return false;
        }
        if (lowerFp.startsWith("secret:")) {
            return params.nowSec - params.lastNotifiedAtSec >= SECRET_SCANNING_REMINDER_SECONDS;
        }
    }
    const cooldown = COOLDOWN_SECONDS_BY_SEVERITY[params.severity];
    if (cooldown === null) {
        return false;
    }
    return params.nowSec - params.lastNotifiedAtSec >= cooldown;
}

function clampText(raw: string, maxLen: number): string {
    const cleaned = sanitizeBoundedText(raw, maxLen + 4, true) ?? "";
    if (cleaned.length <= maxLen) {
        return cleaned;
    }
    return `${cleaned.slice(0, Math.max(0, maxLen - 3))}...`;
}

function formatEvidenceFields(
    evidence: Record<string, unknown> | undefined,
): Array<{ name: string; value: string; inline: boolean }> {
    if (!evidence) {
        return [];
    }
    const fields: Array<{ name: string; value: string; inline: boolean }> = [];
    for (const [key, val] of Object.entries(evidence)) {
        if (val === undefined || val === null || val === "") {
            continue;
        }
        const rendered =
            typeof val === "string"
                ? val
                : typeof val === "number" || typeof val === "boolean"
                  ? String(val)
                  : JSON.stringify(val);
        if (!rendered) {
            continue;
        }
        const fieldName = clampText(key, 64);
        const cleanRendered = clampText(rendered.replaceAll("`", "'"), 254);
        if (!fieldName || !cleanRendered) {
            continue;
        }
        fields.push({
            name: fieldName,
            value: `\`${cleanRendered}\``,
            inline: cleanRendered.length <= 36,
        });
        if (fields.length >= 6) {
            break;
        }
    }
    return fields;
}

export interface SendAlertOptions {
    fetchImpl?: FetchLike;
    resolved?: boolean;
    test?: boolean;
}

export async function sendDiscordSecurityAlert(
    env: EnvRecord,
    incident: SecurityIncidentItem,
    options?: SendAlertOptions,
): Promise<{ sent: boolean; status?: number; error?: string }> {
    const webhookUrl = readSecurityWebhookUrl(env);
    if (!webhookUrl) {
        return { sent: false, error: "webhook_unconfigured" };
    }

    const baseUrl = resolvePublicOrigin(DEFAULT_EDGE_CACHE_ORIGIN, env);
    const dashboardUrl =
        incident.id > 0
            ? `${baseUrl}/admin/security?incident=${incident.id}`
            : `${baseUrl}/admin/security`;

    const prefix = options?.test
        ? "[TEST]"
        : options?.resolved
          ? "[RESOLVED]"
          : `[${incident.severity.toUpperCase()}]`;

    const color = options?.resolved ? 0x16a34a : SEVERITY_COLOR[incident.severity];
    const fields: Array<{ name: string; value: string; inline: boolean }> = [
        { name: "Category", value: `\`${incident.category}\``, inline: true },
        { name: "Severity", value: `\`${incident.severity}\``, inline: true },
        { name: "Occurrences", value: String(incident.occurrence_count), inline: true },
        ...formatEvidenceFields(incident.evidence),
    ];

    const payload = {
        username: "voicett Security",
        allowed_mentions: { parse: [] as string[] },
        embeds: [
            {
                title: clampText(`${prefix} ${incident.title}`, 240),
                description: clampText(incident.description, 1500),
                url: dashboardUrl,
                color,
                fields,
                footer: {
                    text: clampText(`fingerprint: ${incident.fingerprint}`, 180),
                },
                timestamp: incident.last_seen_at,
            },
        ],
    };

    const fetchImpl = options?.fetchImpl ?? fetch;
    try {
        return await fetchWithTimeout(
            fetchImpl,
            webhookUrl,
            {
                method: "POST",
                headers: {
                    "Content-Type": "application/json",
                    "User-Agent": "voicett-web-security/1.0",
                },
                body: JSON.stringify(payload),
                redirect: "error",
            },
            WEBHOOK_TIMEOUT_MS,
            async (res) => {
                if (!res.ok) {
                    const bodySnippet = clampText(await res.text().catch(() => ""), 200);
                    console.warn("[security-notifier] webhook non-ok response", {
                        status: res.status,
                        incidentId: incident.id,
                        test: Boolean(options?.test),
                        resolved: Boolean(options?.resolved),
                        ...(bodySnippet ? { body: bodySnippet } : {}),
                    });
                    return { sent: false, status: res.status, error: `discord_http_${res.status}` };
                }
                await cancelResponseBody(res);
                return { sent: true, status: res.status };
            },
        );
    } catch (err) {
        const errDetail =
            err instanceof Error
                ? {
                      name: err.name,
                      message: redactWebhookSecrets(err.message),
                      ...(err.stack ? { stack: redactWebhookSecrets(err.stack) } : {}),
                  }
                : { detail: redactWebhookSecrets(String(err)) };
        console.warn("[security-notifier] webhook delivery error", errDetail);
        const isTimeout = err instanceof Error && err.name === "AbortError";
        return {
            sent: false,
            error: isTimeout ? "webhook_timeout" : "webhook_network_error",
        };
    }
}
