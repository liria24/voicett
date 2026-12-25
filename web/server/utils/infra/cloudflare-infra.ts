import type {
    CloudflareInfraSnapshot,
    CloudflareIntegrationStatus,
    CloudflareWorkerBindingSummary,
} from "../../../shared/types/infra";
import { fetchCloudflareCostSnapshot } from "../cost/cloudflare-api";
import {
    edgeCacheRequest,
    getEdgeCache,
    setBoundedMapEntry,
    touchLruMapEntry,
    writeEdgeJsonCache,
} from "../edge-cache";
import { isRecord, readEnvString, readOidcBinding } from "../env";
import type { EnvRecord } from "../env";
import { fetchJsonWithTimeout } from "../http-client";
import type { FetchLike } from "../voicett/transport";

const CLOUDFLARE_API_BASE = "https://api.cloudflare.com/client/v4";
const CLOUDFLARE_INFRA_CACHE_PREFIX = "/__internal-cache/cloudflare-infra-v1";
const CLOUDFLARE_SETTINGS_TTL_MS = 5 * 60_000;
const CLOUDFLARE_DEGRADED_TTL_MS = 60_000;
const CLOUDFLARE_TIMEOUT_MS = 8_000;
const MAX_SETTINGS_CACHE_ENTRIES = 16;

interface CachedCloudflareWorkerSettings {
    fetched_at: string;
    settings_available: boolean;
    settings_error?: string;
    compatibility_date: string | null;
    compatibility_flags: string[];
    placement_mode: string | null;
    cron_schedules: string[];
    bindings: CloudflareWorkerBindingSummary[];
}

interface MemoryCacheEntry<T> {
    value: T;
    expiresAt: number;
}

const settingsMemoryCache = new Map<string, MemoryCacheEntry<CachedCloudflareWorkerSettings>>();

function cfSettingsEdgeRequest(cacheKey: string): Request {
    return edgeCacheRequest(CLOUDFLARE_INFRA_CACHE_PREFIX, "settings", cacheKey);
}

function setBoundedSettingsCache(
    key: string,
    entry: MemoryCacheEntry<CachedCloudflareWorkerSettings>,
    nowMs: number,
): void {
    setBoundedMapEntry(settingsMemoryCache, key, entry, MAX_SETTINGS_CACHE_ENTRIES, {
        nowMs,
        getExpiresAt: (v) => v.expiresAt,
    });
}

async function readSettingsCache(
    edgeCache: Cache | null,
    cacheKey: string,
    nowMs: number,
): Promise<CachedCloudflareWorkerSettings | null> {
    const mem = settingsMemoryCache.get(cacheKey);
    if (mem) {
        if (mem.expiresAt > nowMs) {
            touchLruMapEntry(settingsMemoryCache, cacheKey, mem);
            return mem.value;
        }
        settingsMemoryCache.delete(cacheKey);
    }
    if (edgeCache) {
        try {
            const cachedRes = await edgeCache.match(cfSettingsEdgeRequest(cacheKey));
            if (cachedRes) {
                const raw: unknown = await cachedRes.json();
                if (
                    isRecord(raw) &&
                    "value" in raw &&
                    typeof raw.expiresAt === "number" &&
                    raw.expiresAt > nowMs
                ) {
                    const value = raw.value as CachedCloudflareWorkerSettings;
                    setBoundedSettingsCache(cacheKey, { value, expiresAt: raw.expiresAt }, nowMs);
                    return value;
                }
            }
        } catch {
            // Fall through to live fetch on edge cache read errors.
        }
    }
    return null;
}

function writeSettingsCache(
    edgeCache: Cache | null,
    cacheKey: string,
    value: CachedCloudflareWorkerSettings,
    ttlMs: number,
    nowMs: number,
    waitUntil?: (promise: Promise<unknown>) => void,
): void {
    const expiresAt = nowMs + ttlMs;
    setBoundedSettingsCache(cacheKey, { value, expiresAt }, nowMs);
    writeEdgeJsonCache(
        edgeCache,
        cfSettingsEdgeRequest(cacheKey),
        { value, expiresAt },
        Math.max(1, Math.floor(ttlMs / 1000)),
        waitUntil,
    );
}

export function resetCloudflareInfraCacheForTest(): void {
    settingsMemoryCache.clear();
}

function readOptString(val: unknown): string | null {
    if (typeof val !== "string") {
        return null;
    }
    const trimmed = val.trim();
    return trimmed.length > 0 ? trimmed : null;
}

/**
 * Extracts ONLY binding names, types, and non-sensitive structural metadata.
 * Explicitly strips `text`, `json`, and any secret/var values from Cloudflare `/settings`.
 */
function parseBindingsSafely(raw: unknown): CloudflareWorkerBindingSummary[] {
    if (!Array.isArray(raw)) {
        return [];
    }
    const out: CloudflareWorkerBindingSummary[] = [];
    for (const item of raw) {
        if (!isRecord(item)) {
            continue;
        }
        const name = readOptString(item.name);
        const type = readOptString(item.type);
        if (!name || !type) {
            continue;
        }
        let detail: string | undefined;
        if (type === "d1") {
            detail = "D1 SQLite";
        } else if (type === "oidc_token" && typeof item.audience === "string") {
            detail = item.audience;
        } else if (type === "service" && typeof item.service === "string") {
            detail = item.service;
        } else if (type === "assets") {
            detail = "Static assets";
        }
        out.push({
            name,
            type,
            ...(detail ? { detail } : {}),
        });
    }
    out.sort((a, b) => a.name.localeCompare(b.name));
    return out;
}

function parseCronSchedules(raw: unknown): string[] {
    if (!isRecord(raw) || !isRecord(raw.result) || !Array.isArray(raw.result.schedules)) {
        return [];
    }
    const crons: string[] = [];
    for (const item of raw.result.schedules) {
        if (!isRecord(item)) {
            continue;
        }
        const cron = readOptString(item.cron);
        if (cron) {
            crons.push(cron);
        }
    }
    return crons;
}

function buildIntegrationsList(env: EnvRecord): CloudflareIntegrationStatus[] {
    const hasVoicettApi = Boolean(readEnvString(env, "VOICETT_API_BASE_URL"));
    const hasOidcBinding = Boolean(readOidcBinding(env));
    const hasRailwayCore = Boolean(
        readEnvString(env, "RAILWAY_API_TOKEN") && readEnvString(env, "RAILWAY_PROJECT_ID"),
    );
    const hasRailwayService = Boolean(
        hasRailwayCore &&
        readEnvString(env, "RAILWAY_ENVIRONMENT_ID") &&
        readEnvString(env, "RAILWAY_SERVICE_ID"),
    );
    const hasCloudflare = Boolean(
        readEnvString(env, "CLOUDFLARE_API_TOKEN") && readEnvString(env, "CLOUDFLARE_ACCOUNT_ID"),
    );
    const hasGitHubApp = Boolean(
        (readEnvString(env, "VITEHUB_GITHUB_APP_ID") ||
            readEnvString(env, "FORGES_GITHUB_APP_ID")) &&
        (readEnvString(env, "VITEHUB_GITHUB_PRIVATE_KEY") ||
            readEnvString(env, "FORGES_GITHUB_PRIVATE_KEY")) &&
        (readEnvString(env, "VITEHUB_GITHUB_INSTALLATION_ID") ||
            readEnvString(env, "FORGES_GITHUB_INSTALLATION_ID")),
    );
    const hasSecurityWebhook = Boolean(readEnvString(env, "SECURITY_WEBHOOK_URL"));

    return [
        {
            id: "voicett_api",
            label: "Core API",
            configured: hasVoicettApi,
            detail: hasVoicettApi ? (hasOidcBinding ? "OIDC" : "Configured") : "Unset",
        },
        {
            id: "railway_api",
            label: "Railway API",
            configured: hasRailwayService,
            detail: hasRailwayService ? "Connected" : hasRailwayCore ? "Billing only" : "Unset",
        },
        {
            id: "cloudflare_api",
            label: "Cloudflare API",
            configured: hasCloudflare,
            detail: hasCloudflare ? "Connected" : "Unset",
        },
        {
            id: "github_app",
            label: "GitHub App",
            configured: hasGitHubApp,
            detail: hasGitHubApp ? "Connected" : "Unset",
        },
        {
            id: "security_webhook",
            label: "Security webhook",
            configured: hasSecurityWebhook,
            detail: hasSecurityWebhook ? "Active" : "Optional",
        },
    ];
}

function buildCloudflareDashboardUrl(accountId: string | null, scriptName: string): string | null {
    if (!accountId) {
        return null;
    }
    return `https://dash.cloudflare.com/${encodeURIComponent(accountId)}/workers/services/view/${encodeURIComponent(scriptName)}/production`;
}

export async function fetchCloudflareInfraSnapshot(
    env: EnvRecord,
    options?: {
        refresh?: boolean;
        nowMs?: number;
        fetchImpl?: FetchLike;
        waitUntil?: (promise: Promise<unknown>) => void;
    },
): Promise<CloudflareInfraSnapshot> {
    const nowMs = options?.nowMs ?? Date.now();
    const fetchedAt = new Date(nowMs).toISOString();
    const token = readEnvString(env, "CLOUDFLARE_API_TOKEN");
    const accountId = readEnvString(env, "CLOUDFLARE_ACCOUNT_ID") ?? null;
    const integrations = buildIntegrationsList(env);

    // Reuse existing Cloudflare cost/deployments cache (0 extra external fetches when warm).
    const costSnap = await fetchCloudflareCostSnapshot(env, {
        range: "24h",
        includeMetrics: false,
        refresh: options?.refresh,
        nowMs,
        fetchImpl: options?.fetchImpl,
        waitUntil: options?.waitUntil,
    });

    const scriptName = costSnap.script_name;
    const dashboardUrl = buildCloudflareDashboardUrl(accountId, scriptName);

    if (!token || !accountId) {
        return {
            configured: false,
            available: false,
            fetched_at: fetchedAt,
            cached: false,
            account_id: accountId,
            script_name: scriptName,
            plan: costSnap.plan,
            dashboard_url: dashboardUrl,
            settings_available: false,
            compatibility_date: null,
            compatibility_flags: [],
            placement_mode: "smart",
            cron_schedules: ["* * * * *"],
            bindings: [],
            worker_summary: null,
            d1: null,
            latest_deployment: null,
            deployments: [],
            integrations,
        };
    }

    const cacheKey = `${accountId}:${scriptName}`;
    const edgeCache = options?.fetchImpl ? null : getEdgeCache();
    let settings: CachedCloudflareWorkerSettings | null = null;

    if (!options?.refresh) {
        settings = await readSettingsCache(edgeCache, cacheKey, nowMs);
    }

    if (!settings) {
        const fetchImpl = options?.fetchImpl ?? fetch;
        const headers: Record<string, string> = {
            Authorization: `Bearer ${token}`,
            Accept: "application/json",
        };
        const baseScriptUrl = `${CLOUDFLARE_API_BASE}/accounts/${encodeURIComponent(accountId)}/workers/scripts/${encodeURIComponent(scriptName)}`;

        const [settingsRes, schedulesRes] = await Promise.all([
            fetchJsonWithTimeout(
                fetchImpl,
                `${baseScriptUrl}/settings`,
                { method: "GET", headers },
                CLOUDFLARE_TIMEOUT_MS,
                { swallowJsonError: true },
            ).catch(() => null),
            fetchJsonWithTimeout(
                fetchImpl,
                `${baseScriptUrl}/schedules`,
                { method: "GET", headers },
                CLOUDFLARE_TIMEOUT_MS,
                { swallowJsonError: true },
            ).catch(() => null),
        ]);

        let settingsAvailable = false;
        let settingsError: string | undefined;
        let compatibilityDate: string | null = null;
        let compatibilityFlags: string[] = [];
        let placementMode: string | null = null;
        let bindings: CloudflareWorkerBindingSummary[] = [];

        if (
            settingsRes &&
            settingsRes.ok &&
            isRecord(settingsRes.data) &&
            isRecord(settingsRes.data.result)
        ) {
            const result = settingsRes.data.result;
            settingsAvailable = true;
            compatibilityDate = readOptString(result.compatibility_date);
            compatibilityFlags = Array.isArray(result.compatibility_flags)
                ? result.compatibility_flags.filter((f): f is string => typeof f === "string")
                : [];
            if (isRecord(result.placement)) {
                placementMode = readOptString(result.placement.mode);
            }
            bindings = parseBindingsSafely(result.bindings);
        } else if (settingsRes === null) {
            settingsError = "Worker settings query failed.";
        } else if (settingsRes.status === 401 || settingsRes.status === 403) {
            settingsError = "Worker settings require Workers Scripts Read permission.";
        } else if (!settingsRes.ok) {
            settingsError = `Worker settings returned HTTP ${settingsRes.status}.`;
        }

        const cronSchedules =
            schedulesRes && schedulesRes.ok ? parseCronSchedules(schedulesRes.data) : [];

        settings = {
            fetched_at: fetchedAt,
            settings_available: settingsAvailable,
            ...(settingsError ? { settings_error: settingsError } : {}),
            compatibility_date: compatibilityDate,
            compatibility_flags: compatibilityFlags,
            placement_mode: placementMode,
            cron_schedules: cronSchedules,
            bindings,
        };

        // Do not persist transient network failures to Edge Cache; cache only success / 401 / 403.
        if (
            settingsAvailable ||
            (settingsRes !== null && (settingsRes.status === 401 || settingsRes.status === 403))
        ) {
            writeSettingsCache(
                edgeCache,
                cacheKey,
                settings,
                settingsAvailable ? CLOUDFLARE_SETTINGS_TTL_MS : CLOUDFLARE_DEGRADED_TTL_MS,
                nowMs,
                options?.waitUntil,
            );
        } else {
            setBoundedSettingsCache(
                cacheKey,
                { value: settings, expiresAt: nowMs + 15_000 },
                nowMs,
            );
        }
    }

    return {
        configured: costSnap.configured,
        available: costSnap.available || settings.settings_available,
        fetched_at: costSnap.fetched_at,
        cached: costSnap.cached,
        ...(costSnap.error ? { error: costSnap.error } : {}),
        account_id: accountId,
        script_name: scriptName,
        plan: costSnap.plan,
        dashboard_url: dashboardUrl,
        settings_available: settings.settings_available,
        ...(settings.settings_error ? { settings_error: settings.settings_error } : {}),
        compatibility_date: settings.compatibility_date,
        compatibility_flags: settings.compatibility_flags,
        placement_mode: settings.placement_mode,
        cron_schedules: settings.cron_schedules,
        bindings: settings.bindings,
        worker_summary: costSnap.worker_summary,
        d1: costSnap.d1,
        latest_deployment: costSnap.latest_deployment,
        deployments: costSnap.deployments,
        integrations,
    };
}
