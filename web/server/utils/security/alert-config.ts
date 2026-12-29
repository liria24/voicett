import { desc, eq } from "drizzle-orm";
import { SecretEnv, seal, unseal } from "vite-hub/env";
import { runWithCloudflareEnv } from "vite-hub/env/server";
import type { ViteHubContext } from "vite-hub/runtime";
import { z } from "zod";

import { SECURITY_INCIDENT_SEVERITIES } from "../../../shared/constants/domain";
import type {
    AdminSecurityAlertConfigResponse,
    SecurityAlertConfigSource,
    SecurityIncidentSeverity,
} from "../../../shared/types/security";
import { normalizeEnumOrNull } from "../../../shared/utils/text";
import { securityAlertConfig, securityEvents, securityMonitorState } from "../../databases/default";
import { executeDrizzleBatch, resolveAppDatabase } from "../d1";
import { readEnvString } from "../env";
import type { EnvRecord } from "../env";
import {
    buildInsertEventQuery,
    buildMonitorHealth,
    clampString,
    emptyMonitorState,
    normalizeMonitorStateRow,
    readRailwayMemoryPressureMiB,
    toIso,
} from "./config-mappers";
import { isValidDiscordWebhookUrl, readSecurityWebhookUrl } from "./notifier";
import { invalidateSecuritySnapshotCache } from "./types";
import type {
    SecurityAlertConfigDbRow,
    SecurityEventDbRow,
    SecurityMonitorStateDbRow,
} from "./types";

const SECURITY_WEBHOOK_SEAL_PURPOSE = "voicett:security-alert-webhook:v1";
const DISCORD_WEBHOOK_PATH_RE = /^\/api\/webhooks\/(\d{17,22})\/[A-Za-z0-9_-]{20,128}$/;
const DISCORD_SNOWFLAKE_RE = /^\d{17,22}$/;

const sealedWebhookPayloadSchema = z.object({
    webhookUrl: z.string().min(1),
    version: z.literal(1),
});

export class SecurityAlertConfigError extends Error {
    readonly status: number;
    readonly code: string;

    constructor(status: number, code: string, message: string) {
        super(message);
        this.name = "SecurityAlertConfigError";
        this.status = status;
        this.code = code;
    }
}

export interface ParsedDiscordWebhookMetadata {
    url: string;
    host: string;
    webhookId: string;
    threadId: string | null;
    maskedUrl: string;
}

export interface ResolvedSecurityAlertConfig {
    hasD1Row: boolean;
    webhookConfigured: boolean;
    webhookSource: SecurityAlertConfigSource;
    webhookHost: string | null;
    webhookId: string | null;
    webhookThreadId: string | null;
    maskedUrl: string | null;
    sealedWebhookUrl: string | null;
    envWebhookUrl: string | null;
    alertMinSeverity: SecurityIncidentSeverity;
    alertMinSeveritySource: "d1" | "env" | "default";
    updatedAt: number | null;
    updatedBy: string | null;
}

export function formatMaskedDiscordWebhookUrl(
    host: string,
    webhookId: string,
    threadId?: string | null,
): string {
    const suffix = threadId ? `?thread_id=${threadId}` : "";
    return `https://${host}/api/webhooks/${webhookId}/[redacted]${suffix}`;
}

export function parseDiscordWebhookUrl(raw: string): ParsedDiscordWebhookMetadata | null {
    const trimmed = raw.trim();
    if (!isValidDiscordWebhookUrl(trimmed)) {
        return null;
    }
    let parsed: URL;
    try {
        parsed = new URL(trimmed);
    } catch {
        return null;
    }
    const pathMatch = DISCORD_WEBHOOK_PATH_RE.exec(parsed.pathname);
    const webhookId = pathMatch?.[1];
    if (!webhookId) {
        return null;
    }
    const rawThreadId = parsed.searchParams.get("thread_id");
    if (rawThreadId !== null && !DISCORD_SNOWFLAKE_RE.test(rawThreadId)) {
        return null;
    }
    const threadId = rawThreadId ?? null;
    const host = parsed.hostname;
    return {
        url: trimmed,
        host,
        webhookId,
        threadId,
        maskedUrl: formatMaskedDiscordWebhookUrl(host, webhookId, threadId),
    };
}

/**
 * Resolves encryption secrets strictly (isolated from `BETTER_AUTH_SECRET`):
 * - When `SECURITY_CONFIG_SEAL_SECRET` is configured, it MUST be >= 32 chars (never silently
 *   falls back to `VITEHUB_SECRET`).
 * - Optional `SECURITY_CONFIG_SEAL_SECRET_PREVIOUS` (>= 32 chars) enables zero-downtime rotation.
 * - Falls back to `VITEHUB_SECRET` only when `SECURITY_CONFIG_SEAL_SECRET` is completely unset.
 */
function resolveConfigSealSecrets(env: EnvRecord): string[] {
    const primary = readEnvString(env, "SECURITY_CONFIG_SEAL_SECRET");
    const previous = readEnvString(env, "SECURITY_CONFIG_SEAL_SECRET_PREVIOUS");

    if (primary !== undefined) {
        if (primary.length < 32) {
            throw new SecurityAlertConfigError(
                503,
                "seal_secret_invalid",
                "SECURITY_CONFIG_SEAL_SECRET must be at least 32 characters.",
            );
        }
        const secrets = [primary];
        if (previous !== undefined) {
            if (previous.length < 32) {
                throw new SecurityAlertConfigError(
                    503,
                    "seal_secret_invalid",
                    "SECURITY_CONFIG_SEAL_SECRET_PREVIOUS must be at least 32 characters.",
                );
            }
            if (!secrets.includes(previous)) {
                secrets.push(previous);
            }
        }
        return secrets;
    }

    const vitehub = readEnvString(env, "VITEHUB_SECRET");
    if (vitehub && vitehub.length >= 32) {
        return [vitehub];
    }
    throw new SecurityAlertConfigError(
        503,
        "seal_secret_missing",
        "SECURITY_CONFIG_SEAL_SECRET or VITEHUB_SECRET (>= 32 chars) is required.",
    );
}

function toCloudflareSealEnv(env: EnvRecord): EnvRecord {
    const secret = env.VITEHUB_SECRET;
    if (!(secret instanceof SecretEnv)) {
        return env;
    }
    return {
        ...env,
        VITEHUB_SECRET: secret.unseal(),
    };
}

export async function sealSecurityWebhookUrl(
    env: EnvRecord,
    rawUrl: string,
    event?: ViteHubContext,
): Promise<string> {
    const parsed = parseDiscordWebhookUrl(rawUrl);
    if (!parsed) {
        throw new SecurityAlertConfigError(
            400,
            "invalid_webhook_url",
            "Webhook URL must be a valid Discord webhook URL (https://discord.com/api/webhooks/<id>/<token>).",
        );
    }
    const secrets = resolveConfigSealSecrets(env);
    const primarySecret = secrets[0]!;
    const payload = { webhookUrl: parsed.url, version: 1 as const };
    if (event) {
        return seal(SECURITY_WEBHOOK_SEAL_PURPOSE, payload, { event, secret: primarySecret });
    }
    return runWithCloudflareEnv(toCloudflareSealEnv(env), () =>
        seal(SECURITY_WEBHOOK_SEAL_PURPOSE, payload, { secret: primarySecret }),
    );
}

export async function unsealSecurityWebhookUrl(
    env: EnvRecord,
    sealedUrl: string,
    event?: ViteHubContext,
): Promise<string> {
    const secrets = resolveConfigSealSecrets(env);
    const secretOpt = secrets.length === 1 ? secrets[0]! : secrets;
    const [err, payload] = event
        ? await unseal(SECURITY_WEBHOOK_SEAL_PURPOSE, sealedUrl, {
              event,
              secret: secretOpt,
              schema: sealedWebhookPayloadSchema,
          })
        : await runWithCloudflareEnv(toCloudflareSealEnv(env), () =>
              unseal(SECURITY_WEBHOOK_SEAL_PURPOSE, sealedUrl, {
                  secret: secretOpt,
                  schema: sealedWebhookPayloadSchema,
              }),
          );
    if (err !== undefined || !payload || !isValidDiscordWebhookUrl(payload.webhookUrl)) {
        throw new SecurityAlertConfigError(
            500,
            "unseal_failed",
            "Stored security webhook URL could not be unsealed.",
        );
    }
    return payload.webhookUrl.trim();
}

/**
 * Resolves effective Security Alert configuration from a D1 `security_alert_config` row
 * (or `null` when no row exists yet) plus environment fallbacks.
 *
 * `sealedWebhookUrl` semantics on the D1 row:
 * - `null`: webhook has never been explicitly configured or removed in D1 -> falls back read-only
 *   to `SECURITY_WEBHOOK_URL` env var so updating only `alert_min_severity` preserves env alerts.
 * - `""` (empty string): webhook was explicitly removed via Admin Console -> `"unset"` (never
 *   silently reverts to the environment variable).
 * - non-empty string: ViteHub-sealed D1 webhook URL -> `"d1"` (overrides env).
 */
export function resolveSecurityAlertConfigFromRow(
    env: EnvRecord,
    row: SecurityAlertConfigDbRow | null | undefined,
): ResolvedSecurityAlertConfig {
    const envSeverity = normalizeEnumOrNull(
        readEnvString(env, "SECURITY_ALERT_MIN_SEVERITY"),
        SECURITY_INCIDENT_SEVERITIES,
    );
    const rowSeverity = row
        ? normalizeEnumOrNull(row.alertMinSeverity, SECURITY_INCIDENT_SEVERITIES)
        : null;

    let alertMinSeverity: SecurityIncidentSeverity = "medium";
    let alertMinSeveritySource: "d1" | "env" | "default" = "default";
    if (rowSeverity) {
        alertMinSeverity = rowSeverity;
        alertMinSeveritySource = "d1";
    } else if (envSeverity) {
        alertMinSeverity = envSeverity;
        alertMinSeveritySource = "env";
    }

    const updatedAt = row ? Number(row.updatedAt) : null;
    const updatedBy = row?.updatedBy ?? null;

    if (row && row.sealedWebhookUrl !== null) {
        const trimmedSealed = row.sealedWebhookUrl.trim();
        if (trimmedSealed.length > 0) {
            const host = row.webhookHost ?? null;
            const webhookId = row.webhookId ?? null;
            const threadId = row.webhookThreadId ?? null;
            return {
                hasD1Row: true,
                webhookConfigured: true,
                webhookSource: "d1",
                webhookHost: host,
                webhookId,
                webhookThreadId: threadId,
                maskedUrl:
                    host && webhookId
                        ? formatMaskedDiscordWebhookUrl(host, webhookId, threadId)
                        : null,
                sealedWebhookUrl: trimmedSealed,
                envWebhookUrl: null,
                alertMinSeverity,
                alertMinSeveritySource,
                updatedAt,
                updatedBy,
            };
        }
        // Explicitly removed in D1 (`""` sentinel): stay unset and never revert to env.
        return {
            hasD1Row: true,
            webhookConfigured: false,
            webhookSource: "unset",
            webhookHost: null,
            webhookId: null,
            webhookThreadId: null,
            maskedUrl: null,
            sealedWebhookUrl: null,
            envWebhookUrl: null,
            alertMinSeverity,
            alertMinSeveritySource,
            updatedAt,
            updatedBy,
        };
    }

    const rawEnvWebhook = readSecurityWebhookUrl(env);
    const envParsed = rawEnvWebhook ? parseDiscordWebhookUrl(rawEnvWebhook) : null;
    if (envParsed) {
        return {
            hasD1Row: Boolean(row),
            webhookConfigured: true,
            webhookSource: "env",
            webhookHost: envParsed.host,
            webhookId: envParsed.webhookId,
            webhookThreadId: envParsed.threadId,
            maskedUrl: envParsed.maskedUrl,
            sealedWebhookUrl: null,
            envWebhookUrl: envParsed.url,
            alertMinSeverity,
            alertMinSeveritySource,
            updatedAt,
            updatedBy,
        };
    }

    return {
        hasD1Row: Boolean(row),
        webhookConfigured: false,
        webhookSource: "unset",
        webhookHost: null,
        webhookId: null,
        webhookThreadId: null,
        maskedUrl: null,
        sealedWebhookUrl: null,
        envWebhookUrl: null,
        alertMinSeverity,
        alertMinSeveritySource,
        updatedAt,
        updatedBy,
    };
}

export async function resolveSecurityAlertConfig(
    env: EnvRecord,
): Promise<ResolvedSecurityAlertConfig> {
    const db = resolveAppDatabase(env);
    if (!db) {
        return resolveSecurityAlertConfigFromRow(env, null);
    }
    try {
        const [row] = await db
            .select()
            .from(securityAlertConfig)
            .where(eq(securityAlertConfig.id, 1))
            .limit(1);
        return resolveSecurityAlertConfigFromRow(env, row ?? null);
    } catch {
        // Degrade gracefully when the security_alert_config migration is not yet applied.
        return resolveSecurityAlertConfigFromRow(env, null);
    }
}

export async function resolveSecurityAlertDeliveryTarget(
    env: EnvRecord,
    options?: { event?: ViteHubContext },
): Promise<{
    webhookUrl: string | null;
    alertMinSeverity: SecurityIncidentSeverity;
    source: SecurityAlertConfigSource;
}> {
    const resolved = await resolveSecurityAlertConfig(env);
    if (resolved.webhookSource === "d1" && resolved.sealedWebhookUrl) {
        try {
            const unsealed = await unsealSecurityWebhookUrl(
                env,
                resolved.sealedWebhookUrl,
                options?.event,
            );
            return {
                webhookUrl: unsealed,
                alertMinSeverity: resolved.alertMinSeverity,
                source: "d1",
            };
        } catch (err) {
            console.warn("[security-alert-config] failed to unseal stored webhook URL", {
                code: err instanceof SecurityAlertConfigError ? err.code : "unknown",
            });
            return {
                webhookUrl: null,
                alertMinSeverity: resolved.alertMinSeverity,
                source: "d1",
            };
        }
    }
    if (resolved.webhookSource === "env" && resolved.envWebhookUrl) {
        return {
            webhookUrl: resolved.envWebhookUrl,
            alertMinSeverity: resolved.alertMinSeverity,
            source: "env",
        };
    }
    return {
        webhookUrl: null,
        alertMinSeverity: resolved.alertMinSeverity,
        source: "unset",
    };
}

export async function querySecurityAlertConfigResponse(
    env: EnvRecord,
): Promise<AdminSecurityAlertConfigResponse> {
    const nowSec = Math.floor(Date.now() / 1000);
    const db = resolveAppDatabase(env);
    let configRow: SecurityAlertConfigDbRow | null = null;
    let monitorRow: SecurityMonitorStateDbRow | null = null;
    let lastTestRow: SecurityEventDbRow | null = null;

    if (db) {
        try {
            const results = await executeDrizzleBatch(db, [
                db.select().from(securityAlertConfig).where(eq(securityAlertConfig.id, 1)).limit(1),
                db
                    .select()
                    .from(securityMonitorState)
                    .where(eq(securityMonitorState.id, 1))
                    .limit(1),
                db
                    .select()
                    .from(securityEvents)
                    .where(eq(securityEvents.eventType, "security_webhook_test"))
                    .orderBy(desc(securityEvents.occurredAt), desc(securityEvents.id))
                    .limit(1),
            ]);
            configRow = ((results[0] as SecurityAlertConfigDbRow[] | undefined) ?? [])[0] ?? null;
            monitorRow = ((results[1] as SecurityMonitorStateDbRow[] | undefined) ?? [])[0] ?? null;
            lastTestRow = ((results[2] as SecurityEventDbRow[] | undefined) ?? [])[0] ?? null;
        } catch {
            // Fall back to separate queries if security_alert_config is not migrated yet.
            const [state] = await db
                .select()
                .from(securityMonitorState)
                .where(eq(securityMonitorState.id, 1))
                .limit(1)
                .catch(() => [] as SecurityMonitorStateDbRow[]);
            monitorRow = state ?? null;
        }
    }

    const resolved = resolveSecurityAlertConfigFromRow(env, configRow);
    const monitorState = normalizeMonitorStateRow(monitorRow, emptyMonitorState());

    return {
        timestamp: toIso(nowSec),
        webhook_configured: resolved.webhookConfigured,
        webhook_source: resolved.webhookSource,
        ...(resolved.webhookHost ? { webhook_host: resolved.webhookHost } : {}),
        ...(resolved.webhookId ? { webhook_id: resolved.webhookId } : {}),
        ...(resolved.webhookThreadId ? { webhook_thread_id: resolved.webhookThreadId } : {}),
        ...(resolved.maskedUrl ? { masked_url: resolved.maskedUrl } : {}),
        alert_min_severity: resolved.alertMinSeverity,
        alert_min_severity_source: resolved.alertMinSeveritySource,
        ...(resolved.updatedAt ? { updated_at: toIso(resolved.updatedAt) } : {}),
        ...(resolved.updatedBy ? { updated_by: resolved.updatedBy } : {}),
        ...(lastTestRow ? { last_test_at: toIso(Number(lastTestRow.occurredAt)) } : {}),
        monitor: buildMonitorHealth(env, monitorState, resolved),
        railway_memory_pressure_mib: readRailwayMemoryPressureMiB(env),
    };
}

export async function upsertSecurityAlertConfig(
    env: EnvRecord,
    input: {
        webhookUrl?: string;
        alertMinSeverity?: SecurityIncidentSeverity;
    },
    actor: string,
    options?: { nowSec?: number; event?: ViteHubContext },
): Promise<AdminSecurityAlertConfigResponse> {
    const db = resolveAppDatabase(env);
    if (!db) {
        throw new SecurityAlertConfigError(503, "d1_unavailable", "Database is not available.");
    }
    const nowSec = options?.nowSec ?? Math.floor(Date.now() / 1000);
    const cleanActor = clampString(actor, 96) ?? "owner";

    let parsedWebhook: ParsedDiscordWebhookMetadata | null = null;
    let sealedWebhookUrl: string | undefined;
    if (input.webhookUrl !== undefined) {
        parsedWebhook = parseDiscordWebhookUrl(input.webhookUrl);
        if (!parsedWebhook) {
            throw new SecurityAlertConfigError(
                400,
                "invalid_webhook_url",
                "Webhook URL must be a valid Discord webhook URL (https://discord.com/api/webhooks/<id>/<token>).",
            );
        }
        sealedWebhookUrl = await sealSecurityWebhookUrl(env, parsedWebhook.url, options?.event);
    }

    if (
        input.alertMinSeverity !== undefined &&
        !normalizeEnumOrNull(input.alertMinSeverity, SECURITY_INCIDENT_SEVERITIES)
    ) {
        throw new SecurityAlertConfigError(
            400,
            "invalid_severity",
            "Minimum alert severity must be low, medium, high, or critical.",
        );
    }

    const [existing] = await db
        .select()
        .from(securityAlertConfig)
        .where(eq(securityAlertConfig.id, 1))
        .limit(1);

    const nextSealed =
        sealedWebhookUrl !== undefined ? sealedWebhookUrl : (existing?.sealedWebhookUrl ?? null);
    const nextHost = parsedWebhook ? parsedWebhook.host : (existing?.webhookHost ?? null);
    const nextWebhookId = parsedWebhook ? parsedWebhook.webhookId : (existing?.webhookId ?? null);
    const nextThreadId = parsedWebhook
        ? parsedWebhook.threadId
        : (existing?.webhookThreadId ?? null);
    const nextSeverity =
        input.alertMinSeverity !== undefined
            ? input.alertMinSeverity
            : (existing?.alertMinSeverity ?? null);

    const upsertQuery = db
        .insert(securityAlertConfig)
        .values({
            id: 1,
            sealedWebhookUrl: nextSealed,
            webhookHost: nextHost,
            webhookId: nextWebhookId,
            webhookThreadId: nextThreadId,
            alertMinSeverity: nextSeverity,
            updatedAt: nowSec,
            updatedBy: cleanActor,
        })
        .onConflictDoUpdate({
            target: securityAlertConfig.id,
            set: {
                sealedWebhookUrl: nextSealed,
                webhookHost: nextHost,
                webhookId: nextWebhookId,
                webhookThreadId: nextThreadId,
                alertMinSeverity: nextSeverity,
                updatedAt: nowSec,
                updatedBy: cleanActor,
            },
        });

    const auditQueries: Array<Parameters<typeof executeDrizzleBatch>[1][number]> = [upsertQuery];
    if (parsedWebhook) {
        auditQueries.push(
            buildInsertEventQuery(db, {
                occurredAtSec: nowSec,
                source: "admin_api",
                eventType: "security_webhook_updated",
                severity: "info",
                actorId: cleanActor,
                summary: `Security Discord webhook updated (${parsedWebhook.host}, id ${parsedWebhook.webhookId})`,
                metadata: {
                    host: parsedWebhook.host,
                    webhook_id: parsedWebhook.webhookId,
                    ...(parsedWebhook.threadId ? { thread_id: parsedWebhook.threadId } : {}),
                },
            }),
        );
    }
    if (input.alertMinSeverity !== undefined) {
        auditQueries.push(
            buildInsertEventQuery(db, {
                occurredAtSec: nowSec,
                source: "admin_api",
                eventType: "security_alert_policy_updated",
                severity: "info",
                actorId: cleanActor,
                summary: `Minimum security alert severity set to ${input.alertMinSeverity}`,
                metadata: { alert_min_severity: input.alertMinSeverity },
            }),
        );
    }

    await executeDrizzleBatch(db, auditQueries);
    invalidateSecuritySnapshotCache();
    return querySecurityAlertConfigResponse(env);
}

export async function deleteSecurityAlertWebhook(
    env: EnvRecord,
    actor: string,
    options?: { nowSec?: number },
): Promise<AdminSecurityAlertConfigResponse> {
    const db = resolveAppDatabase(env);
    if (!db) {
        throw new SecurityAlertConfigError(503, "d1_unavailable", "Database is not available.");
    }
    const nowSec = options?.nowSec ?? Math.floor(Date.now() / 1000);
    const cleanActor = clampString(actor, 96) ?? "owner";

    const [existing] = await db
        .select()
        .from(securityAlertConfig)
        .where(eq(securityAlertConfig.id, 1))
        .limit(1);

    const nextSeverity = existing?.alertMinSeverity ?? null;

    // Store empty-string sentinel `""` so deleting the webhook does not silently revert to env.
    await executeDrizzleBatch(db, [
        db
            .insert(securityAlertConfig)
            .values({
                id: 1,
                sealedWebhookUrl: "",
                webhookHost: null,
                webhookId: null,
                webhookThreadId: null,
                alertMinSeverity: nextSeverity,
                updatedAt: nowSec,
                updatedBy: cleanActor,
            })
            .onConflictDoUpdate({
                target: securityAlertConfig.id,
                set: {
                    sealedWebhookUrl: "",
                    webhookHost: null,
                    webhookId: null,
                    webhookThreadId: null,
                    alertMinSeverity: nextSeverity,
                    updatedAt: nowSec,
                    updatedBy: cleanActor,
                },
            }),
        buildInsertEventQuery(db, {
            occurredAtSec: nowSec,
            source: "admin_api",
            eventType: "security_webhook_removed",
            severity: "info",
            actorId: cleanActor,
            summary: "Security Discord webhook removed",
        }),
    ]);

    invalidateSecuritySnapshotCache();
    return querySecurityAlertConfigResponse(env);
}
