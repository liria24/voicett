import type { CloudflareCostSnapshot } from "~~/shared/types/cloudflare";
import type { OverviewEnvelope } from "~~/shared/types/dashboard";
import type { InfraSnapshot } from "~~/shared/types/infra";
import type { RailwayCostSnapshot } from "~~/shared/types/railway";
import type { AdminSecuritySnapshot } from "~~/shared/types/security";
import type {
    SourceControlPackagesSnapshot,
    SourceControlSnapshot,
} from "~~/shared/types/source-control";
import type {
    AdminChangelogListResponse,
    AdminDailyActivityResponse,
    AdminFeedbackListResponse,
    AdminGuildsResponse,
    AdminPresenceResponse,
    AdminTimeSeriesResponse,
    AdminUptimeResponse,
} from "~~/shared/types/voicett";

import { adminClientCache } from "~/utils/admin-cache";

const PREFETCH_DELAY_MS = 150;
const OVERVIEW_TTL_MS = 30_000;
const RANGE_TTL_MS = 30_000;
const UPTIME_TTL_MS = 30_000;
const ACTIVITY_TTL_MS = 300_000;
const COST_TTL_MS = 120_000;
const FEEDBACK_TTL_MS = 15_000;
const CHANGELOG_TTL_MS = 15_000;
const SECURITY_TTL_MS = 15_000;
const SECURITY_SUMMARY_TTL_MS = 60_000;
const SC_SNAPSHOT_TTL_MS = 120_000;
const SC_PACKAGES_TTL_MS = 10 * 60_000;
const INFRA_TTL_MS = 120_000;
const PRESENCE_TTL_MS = 15_000;

interface NavigatorWithConnection extends Navigator {
    connection?: {
        saveData?: boolean;
    };
}

interface HttpStatusError extends Error {
    statusCode: number;
}

let hoverTimer: ReturnType<typeof setTimeout> | null = null;
let scheduledPath: string | null = null;

function isSaveDataEnabled(): boolean {
    if (typeof navigator === "undefined") {
        return false;
    }
    const nav = navigator as NavigatorWithConnection;
    return nav.connection?.saveData === true;
}

function normalizePath(raw: string): string {
    const cleaned = raw.split(/[?#]/)[0] ?? "";
    const trimmed = cleaned.replace(/\/+$/, "");
    return trimmed || "/";
}

function createStatusError(statusCode: number): HttpStatusError {
    const err = new Error(`HTTP ${statusCode}`) as HttpStatusError;
    err.statusCode = statusCode;
    return err;
}

async function fetchJsonForPrefetch<T>(url: string): Promise<T | null> {
    const res = await fetch(url);
    if (res.status === 401 || res.status === 403) {
        throw createStatusError(res.status);
    }
    if (!res.ok) {
        throw createStatusError(res.status);
    }
    return (await res.json()) as T;
}

function swallowPrefetchError(promise: Promise<unknown>): void {
    void promise.catch(() => undefined);
}

function prefetchOverview(): void {
    const activeWindow = adminClientCache.getSelectedUptimeWindow();
    if (!adminClientCache.isOverviewFresh(OVERVIEW_TTL_MS)) {
        swallowPrefetchError(
            adminClientCache.dedup("overview", async () => {
                const data = await fetchJsonForPrefetch<OverviewEnvelope>("/api/admin/overview");
                if (data) {
                    adminClientCache.setOverview(data);
                }
                return data;
            }),
        );
    }
    if (!adminClientCache.isSeriesFresh("24h", OVERVIEW_TTL_MS)) {
        swallowPrefetchError(
            adminClientCache.dedup("timeseries:24h", async () => {
                const data = await fetchJsonForPrefetch<AdminTimeSeriesResponse>(
                    "/api/admin/timeseries?range=24h",
                );
                if (data) {
                    adminClientCache.setSeries("24h", data);
                }
                return data;
            }),
        );
    }
    if (!adminClientCache.isUptimeFresh(activeWindow, UPTIME_TTL_MS)) {
        swallowPrefetchError(
            adminClientCache.dedup(`uptime:${activeWindow}`, async () => {
                const data = await fetchJsonForPrefetch<AdminUptimeResponse>(
                    `/api/admin/uptime?window=${activeWindow}`,
                );
                if (data) {
                    adminClientCache.setUptime(activeWindow, data);
                }
                return data;
            }),
        );
    }
    if (!adminClientCache.isSecuritySummaryFresh(SECURITY_SUMMARY_TTL_MS)) {
        swallowPrefetchError(
            adminClientCache.dedup("security:summary", async () => {
                const data = await fetchJsonForPrefetch<AdminSecuritySnapshot>(
                    "/api/admin/security?summary=1&status=active&limit=5",
                );
                if (data) {
                    adminClientCache.setSecuritySummary(data);
                }
                return data;
            }),
        );
    }
}

function prefetchUsage(): void {
    if (!adminClientCache.isOverviewFresh(OVERVIEW_TTL_MS)) {
        swallowPrefetchError(
            adminClientCache.dedup("overview", async () => {
                const data = await fetchJsonForPrefetch<OverviewEnvelope>("/api/admin/overview");
                if (data) {
                    adminClientCache.setOverview(data);
                }
                return data;
            }),
        );
    }
    if (!adminClientCache.isSeriesFresh("7d", RANGE_TTL_MS)) {
        swallowPrefetchError(
            adminClientCache.dedup("timeseries:7d", async () => {
                const data = await fetchJsonForPrefetch<AdminTimeSeriesResponse>(
                    "/api/admin/timeseries?range=7d",
                );
                if (data) {
                    adminClientCache.setSeries("7d", data);
                }
                return data;
            }),
        );
    }
    if (!adminClientCache.isGuildsFresh("7d", RANGE_TTL_MS)) {
        swallowPrefetchError(
            adminClientCache.dedup("guilds:7d:100", async () => {
                const data = await fetchJsonForPrefetch<AdminGuildsResponse>(
                    "/api/admin/guilds?range=7d&limit=100",
                );
                if (data) {
                    adminClientCache.setGuilds("7d", data);
                }
                return data;
            }),
        );
    }
    if (!adminClientCache.isDailyActivityFresh(ACTIVITY_TTL_MS)) {
        swallowPrefetchError(
            adminClientCache.dedup("activity:365", async () => {
                const data = await fetchJsonForPrefetch<AdminDailyActivityResponse>(
                    "/api/admin/activity?days=365",
                );
                if (data) {
                    adminClientCache.setDailyActivity(data);
                }
                return data;
            }),
        );
    }
}

function prefetchCost(): void {
    if (!adminClientCache.isRailwayFresh("24h", COST_TTL_MS)) {
        swallowPrefetchError(
            adminClientCache.dedup("railway:24h", async () => {
                const data = await fetchJsonForPrefetch<RailwayCostSnapshot>(
                    "/api/admin/railway?range=24h&refresh=0",
                );
                if (data && data.range === "24h") {
                    adminClientCache.setRailway("24h", data);
                }
                return data;
            }),
        );
    }
    if (!adminClientCache.isCloudflareFresh("24h", COST_TTL_MS)) {
        swallowPrefetchError(
            adminClientCache.dedup("cloudflare:24h", async () => {
                const data = await fetchJsonForPrefetch<CloudflareCostSnapshot>(
                    "/api/admin/cloudflare?range=24h&refresh=0",
                );
                if (data && data.range === "24h") {
                    adminClientCache.setCloudflare("24h", data);
                }
                return data;
            }),
        );
    }
}

function prefetchFeedback(): void {
    if (!adminClientCache.isFeedbackFresh("open", FEEDBACK_TTL_MS)) {
        swallowPrefetchError(
            adminClientCache.dedup("feedback:open:100", async () => {
                const data = await fetchJsonForPrefetch<AdminFeedbackListResponse>(
                    "/api/admin/feedback?status=open&limit=100",
                );
                if (data) {
                    adminClientCache.setFeedback("open", data);
                }
                return data;
            }),
        );
    }
}

function prefetchChangelog(): void {
    if (!adminClientCache.isChangelogFresh("all", CHANGELOG_TTL_MS)) {
        swallowPrefetchError(
            adminClientCache.dedup("changelog:all:100", async () => {
                const data = await fetchJsonForPrefetch<AdminChangelogListResponse>(
                    "/api/admin/changelog?status=all&limit=100",
                );
                if (data) {
                    adminClientCache.setChangelog("all", data);
                }
                return data;
            }),
        );
    }
}

function prefetchSecurity(): void {
    if (!adminClientCache.isSecurityFresh("active", SECURITY_TTL_MS)) {
        swallowPrefetchError(
            adminClientCache.dedup("security:active", async () => {
                const data = await fetchJsonForPrefetch<AdminSecuritySnapshot>(
                    "/api/admin/security?status=active&limit=100&event_limit=80&include_bot=0",
                );
                if (data) {
                    adminClientCache.setSecurity("active", data);
                }
                return data;
            }),
        );
    }
}

function prefetchSourceControl(): void {
    if (!adminClientCache.isSourceControlFresh("open", SC_SNAPSHOT_TTL_MS)) {
        swallowPrefetchError(
            adminClientCache.dedup("source-control:open:cache-only", async () => {
                const data = await fetchJsonForPrefetch<SourceControlSnapshot>(
                    "/api/admin/source-control?state=open&cache_only=1",
                );
                if (data) {
                    adminClientCache.setSourceControl("open", data);
                }
                return data;
            }),
        );
    }
    if (!adminClientCache.isSourceControlPackagesFresh(SC_PACKAGES_TTL_MS)) {
        swallowPrefetchError(
            adminClientCache.dedup("source-control:packages:cache-only", async () => {
                const data = await fetchJsonForPrefetch<SourceControlPackagesSnapshot>(
                    "/api/admin/source-control/packages?cache_only=1",
                );
                if (data) {
                    adminClientCache.setSourceControlPackages(data);
                }
                return data;
            }),
        );
    }
}

function prefetchInfra(): void {
    if (!adminClientCache.isInfraFresh(INFRA_TTL_MS)) {
        swallowPrefetchError(
            adminClientCache.dedup("infra", async () => {
                const data = await fetchJsonForPrefetch<InfraSnapshot>("/api/admin/infra");
                if (data) {
                    adminClientCache.setInfra(data);
                }
                return data;
            }),
        );
    }
    if (!adminClientCache.isRailwayFresh("1h", 60_000)) {
        swallowPrefetchError(
            adminClientCache.dedup("railway:1h", async () => {
                const data = await fetchJsonForPrefetch<RailwayCostSnapshot>(
                    "/api/admin/railway?range=1h&refresh=0",
                );
                if (data && data.range === "1h") {
                    adminClientCache.setRailway("1h", data);
                }
                return data;
            }),
        );
    }
}

function prefetchSettings(): void {
    if (!adminClientCache.isPresenceFresh(PRESENCE_TTL_MS)) {
        swallowPrefetchError(
            adminClientCache.dedup("presence", async () => {
                const data =
                    await fetchJsonForPrefetch<AdminPresenceResponse>("/api/admin/presence");
                if (data) {
                    adminClientCache.setPresence(data);
                }
                return data;
            }),
        );
    }
}

export function prefetchAdminRoute(rawPath: string): void {
    if (typeof window === "undefined" || isSaveDataEnabled()) {
        return;
    }
    switch (normalizePath(rawPath)) {
        case "/admin":
            prefetchOverview();
            break;
        case "/admin/usage":
            prefetchUsage();
            break;
        case "/admin/cost":
            prefetchCost();
            break;
        case "/admin/feedback":
            prefetchFeedback();
            break;
        case "/admin/changelog":
            prefetchChangelog();
            break;
        case "/admin/security":
            prefetchSecurity();
            break;
        case "/admin/source-control":
            prefetchSourceControl();
            break;
        case "/admin/infra":
            prefetchInfra();
            break;
        case "/admin/settings":
            prefetchSettings();
            break;
    }
}

export function cancelAdminRoutePrefetch(): void {
    if (hoverTimer !== null) {
        clearTimeout(hoverTimer);
        hoverTimer = null;
    }
    scheduledPath = null;
}

export function scheduleAdminRoutePrefetch(targetPath: string, currentPath: string): void {
    if (typeof window === "undefined" || isSaveDataEnabled()) {
        return;
    }
    const normalizedTarget = normalizePath(targetPath);
    const normalizedCurrent = normalizePath(currentPath);
    if (
        !normalizedTarget.startsWith("/admin") ||
        normalizedTarget === normalizedCurrent ||
        normalizedTarget === scheduledPath
    ) {
        return;
    }
    cancelAdminRoutePrefetch();
    scheduledPath = normalizedTarget;
    hoverTimer = setTimeout(() => {
        hoverTimer = null;
        scheduledPath = null;
        prefetchAdminRoute(normalizedTarget);
    }, PREFETCH_DELAY_MS);
}
