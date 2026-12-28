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
import { ADMIN_CACHE_TTLS, ADMIN_DEDUP_KEYS, ADMIN_ENDPOINTS } from "~/utils/admin-resources";

const PREFETCH_DELAY_MS = 150;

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
    if (!res.ok) {
        throw createStatusError(res.status);
    }
    return (await res.json()) as T;
}

function warmSlot<T>(
    isFresh: boolean,
    dedupKey: string,
    url: string,
    onData: (data: T) => void,
): void {
    if (isFresh) {
        return;
    }
    const epoch = adminClientCache.getClearEpoch();
    void adminClientCache
        .dedup(dedupKey, async () => {
            const data = await fetchJsonForPrefetch<T>(url);
            if (data && adminClientCache.getClearEpoch() === epoch) {
                onData(data);
            }
            return data;
        })
        .catch(() => undefined);
}

const ROUTE_PREFETCHERS: Readonly<Record<string, () => void>> = {
    "/admin": () => {
        const activeWindow = adminClientCache.getSelectedUptimeWindow();
        warmSlot<OverviewEnvelope>(
            adminClientCache.isOverviewFresh(ADMIN_CACHE_TTLS.overview),
            ADMIN_DEDUP_KEYS.overview,
            ADMIN_ENDPOINTS.overview(),
            (data) => adminClientCache.setOverview(data),
        );
        warmSlot<AdminTimeSeriesResponse>(
            adminClientCache.isSeriesFresh("24h", ADMIN_CACHE_TTLS.overview),
            ADMIN_DEDUP_KEYS.timeseries("24h"),
            ADMIN_ENDPOINTS.timeseries("24h"),
            (data) => adminClientCache.setSeries("24h", data),
        );
        warmSlot<AdminUptimeResponse>(
            adminClientCache.isUptimeFresh(activeWindow, ADMIN_CACHE_TTLS.uptime),
            ADMIN_DEDUP_KEYS.uptime(activeWindow),
            ADMIN_ENDPOINTS.uptime(activeWindow),
            (data) => adminClientCache.setUptime(activeWindow, data),
        );
    },
    "/admin/usage": () => {
        warmSlot<OverviewEnvelope>(
            adminClientCache.isOverviewFresh(ADMIN_CACHE_TTLS.overview),
            ADMIN_DEDUP_KEYS.overview,
            ADMIN_ENDPOINTS.overview(),
            (data) => adminClientCache.setOverview(data),
        );
        warmSlot<AdminTimeSeriesResponse>(
            adminClientCache.isSeriesFresh("7d", ADMIN_CACHE_TTLS.range),
            ADMIN_DEDUP_KEYS.timeseries("7d"),
            ADMIN_ENDPOINTS.timeseries("7d"),
            (data) => adminClientCache.setSeries("7d", data),
        );
        warmSlot<AdminGuildsResponse>(
            adminClientCache.isGuildsFresh("7d", ADMIN_CACHE_TTLS.range),
            ADMIN_DEDUP_KEYS.guilds("7d"),
            ADMIN_ENDPOINTS.guilds("7d"),
            (data) => adminClientCache.setGuilds("7d", data),
        );
        warmSlot<AdminDailyActivityResponse>(
            adminClientCache.isDailyActivityFresh(ADMIN_CACHE_TTLS.activity),
            ADMIN_DEDUP_KEYS.activity(),
            ADMIN_ENDPOINTS.activity(),
            (data) => adminClientCache.setDailyActivity(data),
        );
    },
    "/admin/cost": () => {
        warmSlot<RailwayCostSnapshot>(
            adminClientCache.isRailwayFresh("24h", ADMIN_CACHE_TTLS.cost),
            ADMIN_DEDUP_KEYS.railway("24h"),
            ADMIN_ENDPOINTS.railway("24h"),
            (data) => {
                if (data.range === "24h") {
                    adminClientCache.setRailway("24h", data);
                }
            },
        );
        warmSlot<CloudflareCostSnapshot>(
            adminClientCache.isCloudflareFresh("24h", ADMIN_CACHE_TTLS.cost),
            ADMIN_DEDUP_KEYS.cloudflare("24h"),
            ADMIN_ENDPOINTS.cloudflare("24h"),
            (data) => {
                if (data.range === "24h") {
                    adminClientCache.setCloudflare("24h", data);
                }
            },
        );
    },
    "/admin/feedback": () => {
        warmSlot<AdminFeedbackListResponse>(
            adminClientCache.isFeedbackFresh("open", ADMIN_CACHE_TTLS.feedback),
            ADMIN_DEDUP_KEYS.feedback("open"),
            ADMIN_ENDPOINTS.feedback("open"),
            (data) => adminClientCache.setFeedback("open", data),
        );
    },
    "/admin/changelog": () => {
        warmSlot<AdminChangelogListResponse>(
            adminClientCache.isChangelogFresh("all", ADMIN_CACHE_TTLS.changelog),
            ADMIN_DEDUP_KEYS.changelog("all"),
            ADMIN_ENDPOINTS.changelog("all"),
            (data) => adminClientCache.setChangelog("all", data),
        );
    },
    "/admin/security": () => {
        warmSlot<AdminSecuritySnapshot>(
            adminClientCache.isSecurityFresh("active", ADMIN_CACHE_TTLS.security),
            ADMIN_DEDUP_KEYS.security("active"),
            ADMIN_ENDPOINTS.security("active"),
            (data) => adminClientCache.setSecurity("active", data),
        );
    },
    "/admin/source-control": () => {
        warmSlot<SourceControlSnapshot>(
            adminClientCache.isSourceControlFresh("open", ADMIN_CACHE_TTLS.sourceControl),
            ADMIN_DEDUP_KEYS.sourceControlCacheOnly("open"),
            ADMIN_ENDPOINTS.sourceControlCacheOnly("open"),
            (data) => adminClientCache.setSourceControl("open", data),
        );
        warmSlot<SourceControlPackagesSnapshot>(
            adminClientCache.isSourceControlPackagesFresh(ADMIN_CACHE_TTLS.sourceControlPackages),
            ADMIN_DEDUP_KEYS.sourceControlPackagesCacheOnly,
            ADMIN_ENDPOINTS.sourceControlPackagesCacheOnly,
            (data) => adminClientCache.setSourceControlPackages(data),
        );
    },
    "/admin/infra": () => {
        warmSlot<InfraSnapshot>(
            adminClientCache.isInfraFresh(ADMIN_CACHE_TTLS.infra),
            ADMIN_DEDUP_KEYS.infra,
            ADMIN_ENDPOINTS.infra(),
            (data) => adminClientCache.setInfra(data),
        );
        warmSlot<RailwayCostSnapshot>(
            adminClientCache.isRailwayFresh("1h", ADMIN_CACHE_TTLS.cost1h),
            ADMIN_DEDUP_KEYS.railway("1h"),
            ADMIN_ENDPOINTS.railway("1h"),
            (data) => {
                if (data.range === "1h") {
                    adminClientCache.setRailway("1h", data);
                }
            },
        );
    },
    "/admin/settings": () => {
        warmSlot<AdminPresenceResponse>(
            adminClientCache.isPresenceFresh(ADMIN_CACHE_TTLS.presence),
            ADMIN_DEDUP_KEYS.presence,
            ADMIN_ENDPOINTS.presence(),
            (data) => adminClientCache.setPresence(data),
        );
    },
};

export function prefetchAdminRoute(rawPath: string): void {
    if (typeof window === "undefined" || isSaveDataEnabled()) {
        return;
    }
    ROUTE_PREFETCHERS[normalizePath(rawPath)]?.();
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
