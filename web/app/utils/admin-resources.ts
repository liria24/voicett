import type { CostRange } from "~~/shared/types/railway";
import type { SecurityIncidentStatusFilter } from "~~/shared/types/security";
import type { SourceControlThreadState } from "~~/shared/types/source-control";
import type {
    ChangelogFilter,
    FeedbackFilter,
    TimeRange,
    UptimeWindow,
} from "~~/shared/types/voicett";

/**
 * Single Source of Truth for admin client SWR cache TTLs, in-flight dedup keys,
 * and standard API query strings across pages, composables, and hover prefetch.
 */
export const ADMIN_CACHE_TTLS = {
    overview: 30_000,
    range: 30_000,
    uptime: 30_000,
    activity: 300_000,
    cost: 120_000,
    cost1h: 60_000,
    feedback: 15_000,
    changelog: 15_000,
    security: 15_000,
    sourceControl: 120_000,
    sourceControlPackages: 10 * 60_000,
    infra: 120_000,
    presence: 15_000,
    flags: 15_000,
    officialServer: 15_000,
    securityAlertConfig: 15_000,
} as const;

export function costRangeCacheTtl(range: CostRange): number {
    return range === "1h" ? ADMIN_CACHE_TTLS.cost1h : ADMIN_CACHE_TTLS.cost;
}

export const ADMIN_DEDUP_KEYS = {
    overview: "overview",
    timeseries: (range: TimeRange) => `timeseries:${range}`,
    guilds: (range: TimeRange, limit = 100) => `guilds:${range}:${limit}`,
    uptime: (window: UptimeWindow) => `uptime:${window}`,
    activity: (days = 365) => `activity:${days}`,
    railway: (range: CostRange) => `railway:${range}`,
    cloudflare: (range: CostRange) => `cloudflare:${range}`,
    feedback: (filter: FeedbackFilter, limit = 100) => `feedback:${filter}:${limit}`,
    changelog: (filter: ChangelogFilter, limit = 100) => `changelog:${filter}:${limit}`,
    security: (filter: SecurityIncidentStatusFilter) => `security:${filter}`,
    sourceControlCacheOnly: (state: SourceControlThreadState) =>
        `source-control:${state}:cache-only`,
    sourceControlPackagesCacheOnly: "source-control:packages:cache-only",
    infra: "infra",
    presence: "presence",
    flags: "flags",
    officialServer: "official-server",
    securityAlertConfig: "security-alert-config",
} as const;

export const ADMIN_ENDPOINTS = {
    overview: (refresh = false) => `/api/admin/overview${refresh ? "?refresh=1" : ""}`,
    timeseries: (range: TimeRange, refresh = false) =>
        `/api/admin/timeseries?range=${range}${refresh ? "&refresh=1" : ""}`,
    guilds: (range: TimeRange, limit = 100, refresh = false) =>
        `/api/admin/guilds?range=${range}&limit=${limit}${refresh ? "&refresh=1" : ""}`,
    uptime: (window: UptimeWindow, refresh = false) =>
        `/api/admin/uptime?window=${window}${refresh ? "&refresh=1" : ""}`,
    activity: (days = 365, refresh = false) =>
        `/api/admin/activity?days=${days}${refresh ? "&refresh=1" : ""}`,
    railway: (range: CostRange, refresh = false) =>
        `/api/admin/railway?range=${range}&refresh=${refresh ? "1" : "0"}`,
    cloudflare: (range: CostRange, refresh = false) =>
        `/api/admin/cloudflare?range=${range}&refresh=${refresh ? "1" : "0"}`,
    feedback: (filter: FeedbackFilter, limit = 100) =>
        `/api/admin/feedback?status=${filter}&limit=${limit}`,
    changelog: (filter: ChangelogFilter, limit = 100) =>
        `/api/admin/changelog?status=${filter}&limit=${limit}`,
    changelogBase: "/api/admin/changelog",
    changelogResync: "/api/admin/changelog/resync",
    security: (filter: SecurityIncidentStatusFilter, refresh = false) =>
        `/api/admin/security?status=${filter}&limit=100&event_limit=80&include_bot=0${refresh ? "&refresh=1" : ""}`,
    securityAlertConfig: (refresh = false) =>
        `/api/admin/security/alert-config${refresh ? "?refresh=1" : ""}`,
    sourceControlCacheOnly: (state: SourceControlThreadState) =>
        `/api/admin/source-control?state=${state}&cache_only=1`,
    sourceControlPackagesCacheOnly: "/api/admin/source-control/packages?cache_only=1",
    infra: (refresh = false) => `/api/admin/infra${refresh ? "?refresh=1" : ""}`,
    presence: (refresh = false) => `/api/admin/presence${refresh ? "?refresh=1" : ""}`,
    flags: (refresh = false) => `/api/admin/flags${refresh ? "?refresh=1" : ""}`,
    officialServer: (refresh = false) => `/api/admin/official-server${refresh ? "?refresh=1" : ""}`,
} as const;

/**
 * Extracts a safe human-readable error message from a failed admin API response.
 */
export async function readAdminResponseError(res: Response, fallback: string): Promise<string> {
    try {
        const parsed = (await res.json()) as {
            message?: string;
            data?: { message?: string };
        } | null;
        return parsed?.data?.message || parsed?.message || fallback;
    } catch {
        return fallback;
    }
}
