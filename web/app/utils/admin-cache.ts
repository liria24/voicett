import { onMounted, ref } from "vue";
import type { CloudflareCostSnapshot } from "~~/shared/types/cloudflare";
import type { OverviewEnvelope } from "~~/shared/types/dashboard";
import type { CostRange, RailwayCostSnapshot } from "~~/shared/types/railway";
import type {
    AdminSecuritySnapshot,
    SecurityIncidentStatusFilter,
} from "~~/shared/types/security";
import type {
    SourceControlPackagesSnapshot,
    SourceControlSnapshot,
    SourceControlThreadState,
} from "~~/shared/types/source-control";
import type {
    AdminDailyActivityResponse,
    AdminFeedbackListResponse,
    AdminGuildsResponse,
    AdminTimeSeriesResponse,
    AdminUptimeResponse,
    FeedbackFilter,
    TimeRange,
    UptimeWindow,
} from "~~/shared/types/voicett";

const AUTO_REFRESH_STORAGE_KEY = "voicett:auto-refresh";

export interface TimedCacheEntry<T> {
    value: T;
    storedAt: number;
}

/**
 * Browser-only SWR cache so revisited admin tabs render immediately while fresh
 * snapshots stream in. Guarded against SSR isolate cross-request leakage.
 */
interface AdminClientCacheStore {
    overview: TimedCacheEntry<OverviewEnvelope> | null;
    seriesByRange: Partial<Record<TimeRange, TimedCacheEntry<AdminTimeSeriesResponse>>>;
    guildsByRange: Partial<Record<TimeRange, TimedCacheEntry<AdminGuildsResponse>>>;
    uptimeByWindow: Partial<Record<UptimeWindow, TimedCacheEntry<AdminUptimeResponse>>>;
    dailyActivity: TimedCacheEntry<AdminDailyActivityResponse> | null;
    railwaySummary: TimedCacheEntry<RailwayCostSnapshot> | null;
    railwayByRange: Partial<Record<CostRange, TimedCacheEntry<RailwayCostSnapshot>>>;
    cloudflareByRange: Partial<Record<CostRange, TimedCacheEntry<CloudflareCostSnapshot>>>;
    feedbackByFilter: Partial<Record<FeedbackFilter, TimedCacheEntry<AdminFeedbackListResponse>>>;
    sourceControlByState: Partial<
        Record<SourceControlThreadState, TimedCacheEntry<SourceControlSnapshot>>
    >;
    sourceControlPackages: TimedCacheEntry<SourceControlPackagesSnapshot> | null;
    securitySummary: TimedCacheEntry<AdminSecuritySnapshot> | null;
    securityByFilter: Partial<
        Record<SecurityIncidentStatusFilter, TimedCacheEntry<AdminSecuritySnapshot>>
    >;
    selectedUptimeWindow: UptimeWindow;
}

const store: AdminClientCacheStore = {
    overview: null,
    seriesByRange: {},
    guildsByRange: {},
    uptimeByWindow: {},
    dailyActivity: null,
    railwaySummary: null,
    railwayByRange: {},
    cloudflareByRange: {},
    feedbackByFilter: {},
    sourceControlByState: {},
    sourceControlPackages: null,
    securitySummary: null,
    securityByFilter: {},
    selectedUptimeWindow: "72h",
};

const inFlightRequests = new Map<string, Promise<unknown>>();

const isBrowser = (): boolean => typeof window !== "undefined";

export function readTimed<T>(entry: TimedCacheEntry<T> | null | undefined): T | null {
    if (!isBrowser() || !entry) {
        return null;
    }
    return entry.value;
}

export function isFresh<T>(
    entry: TimedCacheEntry<T> | null | undefined,
    maxAgeMs: number,
    nowMs = Date.now(),
): boolean {
    if (!isBrowser() || !entry) {
        return false;
    }
    return nowMs - entry.storedAt < maxAgeMs;
}

function wrapEntry<T>(value: T): TimedCacheEntry<T> {
    return { value, storedAt: Date.now() };
}

export const adminClientCache = {
    getOverview: (): OverviewEnvelope | null => readTimed(store.overview),
    isOverviewFresh: (maxAgeMs: number): boolean => isFresh(store.overview, maxAgeMs),
    setOverview(value: OverviewEnvelope): void {
        if (isBrowser()) {
            store.overview = wrapEntry(value);
        }
    },

    getSeries: (range: TimeRange): AdminTimeSeriesResponse | null =>
        readTimed(store.seriesByRange[range]),
    isSeriesFresh: (range: TimeRange, maxAgeMs: number): boolean =>
        isFresh(store.seriesByRange[range], maxAgeMs),
    setSeries(range: TimeRange, value: AdminTimeSeriesResponse): void {
        if (isBrowser()) {
            store.seriesByRange[range] = wrapEntry(value);
        }
    },

    getGuilds: (range: TimeRange): AdminGuildsResponse | null =>
        readTimed(store.guildsByRange[range]),
    isGuildsFresh: (range: TimeRange, maxAgeMs: number): boolean =>
        isFresh(store.guildsByRange[range], maxAgeMs),
    setGuilds(range: TimeRange, value: AdminGuildsResponse): void {
        if (isBrowser()) {
            store.guildsByRange[range] = wrapEntry(value);
        }
    },

    getUptime: (window: UptimeWindow): AdminUptimeResponse | null =>
        readTimed(store.uptimeByWindow[window]),
    isUptimeFresh: (window: UptimeWindow, maxAgeMs: number): boolean =>
        isFresh(store.uptimeByWindow[window], maxAgeMs),
    setUptime(window: UptimeWindow, value: AdminUptimeResponse): void {
        if (isBrowser()) {
            store.uptimeByWindow[window] = wrapEntry(value);
        }
    },

    getDailyActivity: (): AdminDailyActivityResponse | null => readTimed(store.dailyActivity),
    isDailyActivityFresh: (maxAgeMs: number): boolean => isFresh(store.dailyActivity, maxAgeMs),
    setDailyActivity(value: AdminDailyActivityResponse): void {
        if (isBrowser()) {
            store.dailyActivity = wrapEntry(value);
        }
    },

    /**
     * Deduplicates concurrent client-side fetches sharing the same cache key so rapid
     * tab switches never fire overlapping requests for identical admin endpoints.
     */
    dedup<T>(key: string, factory: () => Promise<T>): Promise<T> {
        if (!isBrowser()) {
            return factory();
        }
        const existing = inFlightRequests.get(key);
        if (existing) {
            return existing as Promise<T>;
        }
        const work = factory().finally(() => {
            if (inFlightRequests.get(key) === work) {
                inFlightRequests.delete(key);
            }
        });
        inFlightRequests.set(key, work);
        return work;
    },

    getRailwaySummary: (): RailwayCostSnapshot | null =>
        readTimed(store.railwaySummary) ??
        readTimed(store.railwayByRange["24h"]) ??
        readTimed(store.railwayByRange["7d"]) ??
        readTimed(Object.values(store.railwayByRange)[0]),
    isRailwaySummaryFresh: (maxAgeMs: number): boolean =>
        isFresh(store.railwaySummary, maxAgeMs) ||
        Object.values(store.railwayByRange).some((entry) => isFresh(entry, maxAgeMs)),
    setRailwaySummary(value: RailwayCostSnapshot): void {
        if (isBrowser()) {
            store.railwaySummary = wrapEntry(value);
        }
    },

    getRailway: (range: CostRange): RailwayCostSnapshot | null =>
        readTimed(store.railwayByRange[range]),
    isRailwayFresh: (range: CostRange, maxAgeMs: number): boolean =>
        isFresh(store.railwayByRange[range], maxAgeMs),
    setRailway(range: CostRange, value: RailwayCostSnapshot): void {
        if (isBrowser()) {
            const wrapped = wrapEntry(value);
            store.railwayByRange[range] = wrapped;
            store.railwaySummary = wrapped;
        }
    },
    clearRailway(range?: CostRange): void {
        if (!isBrowser()) {
            return;
        }
        if (range) {
            delete store.railwayByRange[range];
        } else {
            store.railwayByRange = {};
            store.railwaySummary = null;
        }
    },

    getCloudflare: (range: CostRange): CloudflareCostSnapshot | null =>
        readTimed(store.cloudflareByRange[range]),
    isCloudflareFresh: (range: CostRange, maxAgeMs: number): boolean =>
        isFresh(store.cloudflareByRange[range], maxAgeMs),
    setCloudflare(range: CostRange, value: CloudflareCostSnapshot): void {
        if (isBrowser()) {
            store.cloudflareByRange[range] = wrapEntry(value);
        }
    },
    clearCloudflare(range?: CostRange): void {
        if (!isBrowser()) {
            return;
        }
        if (range) {
            delete store.cloudflareByRange[range];
        } else {
            store.cloudflareByRange = {};
        }
    },

    getFeedback: (filter: FeedbackFilter): AdminFeedbackListResponse | null =>
        readTimed(store.feedbackByFilter[filter]),
    isFeedbackFresh: (filter: FeedbackFilter, maxAgeMs: number): boolean =>
        isFresh(store.feedbackByFilter[filter], maxAgeMs),
    setFeedback(filter: FeedbackFilter, value: AdminFeedbackListResponse): void {
        if (isBrowser()) {
            store.feedbackByFilter[filter] = wrapEntry(value);
        }
    },
    clearFeedbackExcept(keep?: FeedbackFilter): void {
        if (!isBrowser()) {
            return;
        }
        for (const f of ["open", "resolved", "all"] as FeedbackFilter[]) {
            if (f !== keep) {
                delete store.feedbackByFilter[f];
            }
        }
    },

    getSelectedUptimeWindow: (): UptimeWindow =>
        isBrowser() ? store.selectedUptimeWindow : "72h",
    setSelectedUptimeWindow(window: UptimeWindow): void {
        if (isBrowser()) {
            store.selectedUptimeWindow = window;
        }
    },

    getSourceControl: (state: SourceControlThreadState): SourceControlSnapshot | null =>
        readTimed(store.sourceControlByState[state]),
    isSourceControlFresh: (state: SourceControlThreadState, maxAgeMs: number): boolean =>
        isFresh(store.sourceControlByState[state], maxAgeMs),
    setSourceControl(state: SourceControlThreadState, value: SourceControlSnapshot): void {
        if (isBrowser()) {
            store.sourceControlByState[state] = wrapEntry(value);
        }
    },
    clearSourceControl(state?: SourceControlThreadState): void {
        if (!isBrowser()) {
            return;
        }
        if (state) {
            delete store.sourceControlByState[state];
        } else {
            store.sourceControlByState = {};
        }
    },

    getSourceControlPackages: (): SourceControlPackagesSnapshot | null =>
        readTimed(store.sourceControlPackages),
    isSourceControlPackagesFresh: (maxAgeMs: number): boolean =>
        isFresh(store.sourceControlPackages, maxAgeMs),
    setSourceControlPackages(value: SourceControlPackagesSnapshot): void {
        if (isBrowser()) {
            store.sourceControlPackages = wrapEntry(value);
        }
    },
    clearSourceControlPackages(): void {
        if (isBrowser()) {
            store.sourceControlPackages = null;
        }
    },

    getSecuritySummary: (): AdminSecuritySnapshot | null =>
        readTimed(store.securitySummary) ?? readTimed(store.securityByFilter.active),
    isSecuritySummaryFresh: (maxAgeMs: number): boolean =>
        isFresh(store.securitySummary, maxAgeMs) || isFresh(store.securityByFilter.active, maxAgeMs),
    setSecuritySummary(value: AdminSecuritySnapshot): void {
        if (isBrowser()) {
            store.securitySummary = wrapEntry(value);
        }
    },

    getSecurity: (filter: SecurityIncidentStatusFilter): AdminSecuritySnapshot | null =>
        readTimed(store.securityByFilter[filter]),
    isSecurityFresh: (filter: SecurityIncidentStatusFilter, maxAgeMs: number): boolean =>
        isFresh(store.securityByFilter[filter], maxAgeMs),
    setSecurity(filter: SecurityIncidentStatusFilter, value: AdminSecuritySnapshot): void {
        if (isBrowser()) {
            const wrapped = wrapEntry(value);
            store.securityByFilter[filter] = wrapped;
            if (filter === "active") {
                store.securitySummary = wrapped;
            }
        }
    },
    clearSecurityExcept(keep?: SecurityIncidentStatusFilter): void {
        if (!isBrowser()) {
            return;
        }
        if (keep !== "active") {
            store.securitySummary = null;
        }
        for (const f of [
            "active",
            "open",
            "acknowledged",
            "resolved",
            "false_positive",
            "all",
        ] as SecurityIncidentStatusFilter[]) {
            if (f !== keep) {
                delete store.securityByFilter[f];
            }
        }
    },

    /**
     * Clears all cached admin snapshots and in-flight dedup entries (e.g. on sign-out)
     * so no previous session telemetry lingers across SPA navigations.
     */
    clearAll(): void {
        store.overview = null;
        store.seriesByRange = {};
        store.guildsByRange = {};
        store.uptimeByWindow = {};
        store.dailyActivity = null;
        store.railwaySummary = null;
        store.railwayByRange = {};
        store.cloudflareByRange = {};
        store.feedbackByFilter = {};
        store.sourceControlByState = {};
        store.sourceControlPackages = null;
        store.securitySummary = null;
        store.securityByFilter = {};
        store.selectedUptimeWindow = "72h";
        inFlightRequests.clear();
    },
};

const autoRefreshState = ref<boolean>(true);
let autoRefreshHydrated = false;

/**
 * Hydrates persisted Auto-refresh preference only after mount so SSR and initial
 * client hydration HTML always match with zero hydration warnings.
 */
export function useAutoRefreshState() {
    onMounted(() => {
        if (autoRefreshHydrated || !isBrowser()) {
            return;
        }
        autoRefreshHydrated = true;
        try {
            const raw = window.localStorage.getItem(AUTO_REFRESH_STORAGE_KEY);
            if (raw === "0" || raw === "false") {
                autoRefreshState.value = false;
            } else if (raw === "1" || raw === "true") {
                autoRefreshState.value = true;
            }
        } catch {
            // Ignore restricted storage environments.
        }
    });

    function setAutoRefresh(next: boolean): void {
        autoRefreshState.value = next;
        if (isBrowser()) {
            try {
                window.localStorage.setItem(AUTO_REFRESH_STORAGE_KEY, next ? "1" : "0");
            } catch {
                // Ignore restricted storage environments.
            }
        }
    }

    return {
        autoRefresh: autoRefreshState,
        setAutoRefresh,
    };
}
