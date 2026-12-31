import type {
    GoAdminSecurityResponse,
    GoSecurityCounters,
    SecurityIncidentSeverity,
} from "../../../shared/types/security";
import { assessPromptInjection } from "../../../shared/utils/prompt-injection";
import { isRecord } from "../env";
import type { EnvRecord } from "../env";
import type { FetchLike } from "../http-client";
import type { SecurityIncidentInput, SecurityMonitorStateRow } from "../security-store";
import { fetchVoicettFeedback, fetchVoicettSecurity } from "../voicett-client";
import type { TriggerFn } from "./types";

function parseCountersJson(raw: string | null): GoSecurityCounters | null {
    if (!raw) {
        return null;
    }
    try {
        const parsed: unknown = JSON.parse(raw);
        if (!isRecord(parsed)) {
            return null;
        }
        return {
            dm_rejected: Number(parsed.dm_rejected ?? 0),
            permission_denied: Number(parsed.permission_denied ?? 0),
            feedback_cooldown_hits: Number(parsed.feedback_cooldown_hits ?? 0),
            dict_invalid_regex: Number(parsed.dict_invalid_regex ?? 0),
            dict_mutations: Number(parsed.dict_mutations ?? 0),
            guild_joins: Number(parsed.guild_joins ?? 0),
            guild_leaves: Number(parsed.guild_leaves ?? 0),
            tts_enqueue_errors: Number(parsed.tts_enqueue_errors ?? 0),
            http_auth_failures: Number(parsed.http_auth_failures ?? 0),
            http_static_bearer_uses: Number(parsed.http_static_bearer_uses ?? 0),
            http_not_found_probes: Number(parsed.http_not_found_probes ?? 0),
            ban_blocked: Number(parsed.ban_blocked ?? 0),
        };
    } catch {
        return null;
    }
}

function counterDelta(current: number, previous: number | undefined, sameBoot: boolean): number {
    if (!sameBoot || previous === undefined || current < previous) {
        return Math.max(0, current);
    }
    return Math.max(0, current - previous);
}

async function evaluateGoSecurityDelta(
    current: GoAdminSecurityResponse,
    state: SecurityMonitorStateRow,
    trigger: TriggerFn,
): Promise<void> {
    const prevCounters = parseCountersJson(state.last_go_counters_json);
    const sameBoot =
        prevCounters !== null &&
        Boolean(state.last_go_boot_id) &&
        state.last_go_boot_id === current.boot_id;
    const isInitialBaseline = prevCounters === null;

    const c = current.counters;
    const delta = (cur: number, prev: number | undefined): number =>
        isInitialBaseline ? 0 : counterDelta(cur, prev, sameBoot);

    const dAuthFail = delta(c.http_auth_failures, prevCounters?.http_auth_failures);
    const dStaticBearer = isInitialBaseline
        ? c.http_static_bearer_uses
        : counterDelta(c.http_static_bearer_uses, prevCounters?.http_static_bearer_uses, sameBoot);
    const dNotFound = delta(c.http_not_found_probes, prevCounters?.http_not_found_probes);
    const dDmRejected = delta(c.dm_rejected, prevCounters?.dm_rejected);
    const dPermDenied = delta(c.permission_denied, prevCounters?.permission_denied);
    const dFbCooldown = delta(c.feedback_cooldown_hits, prevCounters?.feedback_cooldown_hits);
    const dInvalidRegex = delta(c.dict_invalid_regex, prevCounters?.dict_invalid_regex);
    const dGuildJoins = delta(c.guild_joins, prevCounters?.guild_joins);
    const dTtsErrors = delta(c.tts_enqueue_errors, prevCounters?.tts_enqueue_errors);

    const rules: Array<{
        active: boolean;
        fingerprint: string;
        category: SecurityIncidentInput["category"];
        severity: SecurityIncidentSeverity;
        title: string;
        description: string;
        eventType: string;
        delta: number;
        total: number;
    }> = [
        {
            active: dAuthFail >= 5,
            fingerprint: "go:http_auth_failures",
            category: "unauthorized_access",
            severity: dAuthFail >= 20 ? "high" : "medium",
            title: `Go API auth failures spike (+${dAuthFail} in 5m)`,
            description:
                "Direct unauthorized requests hit the Railway Go HTTP API (/v1/admin/* or /v1/telemetry).",
            eventType: "go_http_auth_spike",
            delta: dAuthFail,
            total: c.http_auth_failures,
        },
        {
            active: dStaticBearer > 0,
            fingerprint: "go:static_bearer_used",
            category: "unauthorized_access",
            severity: "high",
            title: `Static bearer token used on Go API (+${dStaticBearer})`,
            description:
                "Production should use short-lived Cloudflare OIDC JWTs. Verify whether TELEMETRY_BEARER_TOKEN is still needed or leaked.",
            eventType: "go_static_bearer_used",
            delta: dStaticBearer,
            total: c.http_static_bearer_uses,
        },
        {
            active: dNotFound >= 20,
            fingerprint: "go:http_not_found_probes",
            category: "unauthorized_access",
            severity: "medium",
            title: `Direct scanner probes against Railway Go API (+${dNotFound} in 5m)`,
            description: "Elevated 404 probe traffic reached the Go backend directly.",
            eventType: "go_http_probe_spike",
            delta: dNotFound,
            total: c.http_not_found_probes,
        },
        {
            active: dDmRejected >= 10,
            fingerprint: "bot:dm_rejected_spike",
            category: "bot_abuse",
            severity: "medium",
            title: `Guild-only DM interaction abuse spike (+${dDmRejected} in 5m)`,
            description:
                "Repeated attempts to invoke guild-only slash commands or components in DM.",
            eventType: "bot_dm_rejected_spike",
            delta: dDmRejected,
            total: c.dm_rejected,
        },
        {
            active: dPermDenied >= 15,
            fingerprint: "bot:perm_denied_spike",
            category: "bot_abuse",
            severity: "medium",
            title: `Discord permission-denied spike (+${dPermDenied} in 5m)`,
            description:
                "High volume of unauthorized settings, dictionary, or VC control attempts.",
            eventType: "bot_perm_denied_spike",
            delta: dPermDenied,
            total: c.permission_denied,
        },
        {
            active: dFbCooldown >= 5,
            fingerprint: "bot:feedback_spam",
            category: "bot_abuse",
            severity: "medium",
            title: `/feedback spam attempts detected (+${dFbCooldown} cooldown hits)`,
            description:
                "Repeated feedback submissions hit the per-user cooldown within 5 minutes.",
            eventType: "bot_feedback_spam",
            delta: dFbCooldown,
            total: c.feedback_cooldown_hits,
        },
        {
            active: dInvalidRegex >= 5,
            fingerprint: "bot:dict_regex_abuse",
            category: "bot_abuse",
            severity: "medium",
            title: `Repeated invalid dictionary regex attempts (+${dInvalidRegex} in 5m)`,
            description:
                "Multiple malformed or empty-matching regex dictionary entries were rejected.",
            eventType: "bot_dict_regex_abuse",
            delta: dInvalidRegex,
            total: c.dict_invalid_regex,
        },
        {
            active: dGuildJoins >= 5,
            fingerprint: "bot:guild_join_surge",
            category: "bot_abuse",
            severity: "medium",
            title: `Unusual bot guild join surge (+${dGuildJoins} in 5m)`,
            description:
                "voicett was added to an unusually high number of Discord servers in 5 minutes.",
            eventType: "bot_guild_join_surge",
            delta: dGuildJoins,
            total: c.guild_joins,
        },
        {
            active: dTtsErrors >= 10,
            fingerprint: "bot:tts_enqueue_errors",
            category: "bot_abuse",
            severity: "medium",
            title: `TTS enqueue error spike (+${dTtsErrors} in 5m)`,
            description:
                "Elevated TTS queue overflow or enqueue errors detected (possible chat flood).",
            eventType: "bot_tts_enqueue_spike",
            delta: dTtsErrors,
            total: c.tts_enqueue_errors,
        },
    ];

    for (const rule of rules) {
        if (!rule.active) {
            continue;
        }
        await trigger(
            {
                fingerprint: rule.fingerprint,
                category: rule.category,
                severity: rule.severity,
                title: rule.title,
                description: rule.description,
                evidence: { delta_5m: rule.delta, total: rule.total },
            },
            { source: "bot", eventType: rule.eventType },
        );
    }
}

export async function checkGoSecurityAndFeedback(params: {
    env: EnvRecord;
    state: SecurityMonitorStateRow;
    fetchImpl?: FetchLike;
    botSecurityLoader?: (env: EnvRecord) => Promise<GoAdminSecurityResponse>;
    trigger: TriggerFn;
}): Promise<void> {
    const { env, state, fetchImpl, botSecurityLoader, trigger } = params;
    const botSec = await (
        botSecurityLoader
            ? botSecurityLoader(env)
            : fetchVoicettSecurity(env, {
                  fetchImpl,
                  refresh: true,
              })
    ).catch(() => null);

    if (!botSec) {
        return;
    }

    const isInitialGoPoll = state.last_go_counters_json === null;
    const bootChanged = Boolean(
        state.last_go_boot_id && botSec.boot_id && state.last_go_boot_id !== botSec.boot_id,
    );

    await evaluateGoSecurityDelta(botSec, state, trigger);
    state.last_go_boot_id = botSec.boot_id ?? null;
    state.last_go_counters_json = JSON.stringify(botSec.counters);

    // Preserve #26 idle SQLite / page-cache optimizations: /v1/admin/security is pure
    // in-memory, whereas /v1/admin/feedback opens voicett.db and faults pages back into
    // cgroup file cache. Only fetch /v1/admin/feedback on initial poll, after a boot_id
    // transition, or when Tracker.LatestFeedbackID advances past last_feedback_scan_id.
    const latestFeedbackId = Number(botSec.latest_feedback_id ?? 0);
    const shouldScanFeedback =
        isInitialGoPoll || bootChanged || latestFeedbackId > state.last_feedback_scan_id;

    if (!shouldScanFeedback) {
        return;
    }

    const feedbackRes = await fetchVoicettFeedback(env, "all", 50, {
        fetchImpl,
        refresh: true,
    }).catch(() => null);

    if (!feedbackRes) {
        return;
    }

    let maxId = state.last_feedback_scan_id;
    if (Number.isFinite(latestFeedbackId) && latestFeedbackId > maxId) {
        maxId = latestFeedbackId;
    }
    for (const item of feedbackRes.items) {
        if (item.id <= state.last_feedback_scan_id) {
            continue;
        }
        if (item.id > maxId) {
            maxId = item.id;
        }
        const assessment = assessPromptInjection(item.message);
        if (assessment.risk_level === "medium" || assessment.risk_level === "high") {
            const sev: SecurityIncidentSeverity =
                assessment.risk_level === "high" ? "high" : "medium";
            await trigger(
                {
                    fingerprint: `feedback:prompt_injection:${item.id}`,
                    category: "prompt_injection",
                    severity: sev,
                    title: `Suspicious prompt injection in feedback #${item.id}`,
                    description: `User feedback #${item.id} triggered indirect prompt injection heuristics (${assessment.signals.join(", ")}). Review carefully before allowing MCP tools to process it.`,
                    evidence: {
                        feedback_id: item.id,
                        guild_key: item.guild_key,
                        user_key: item.user_key,
                        risk_level: assessment.risk_level,
                        score: assessment.score,
                        signals: assessment.signals,
                    },
                },
                {
                    source: "bot",
                    eventType: "feedback_prompt_injection",
                    actorId: item.user_key,
                    summary: `Feedback #${item.id} flagged for prompt injection (${assessment.risk_level})`,
                },
            );
        }
    }
    if (maxId > state.last_feedback_scan_id) {
        state.last_feedback_scan_id = maxId;
    }
}
