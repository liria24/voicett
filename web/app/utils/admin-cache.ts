import type { CloudflareCostSnapshot } from "~~/shared/types/cloudflare";
import type { OverviewEnvelope } from "~~/shared/types/dashboard";
import type { InfraSnapshot } from "~~/shared/types/infra";
import type { CostRange, RailwayCostSnapshot } from "~~/shared/types/railway";
import type { AdminSecuritySnapshot, SecurityIncidentStatusFilter } from "~~/shared/types/security";
import type {
    SourceControlPackagesSnapshot,
    SourceControlSnapshot,
    SourceControlThreadState,
} from "~~/shared/types/source-control";
import type {
    AdminChangelogListResponse,
    AdminDailyActivityResponse,
    AdminFeatureFlagsResponse,
    AdminFeedbackListResponse,
    AdminGuildsResponse,
    AdminOfficialServerResponse,
    AdminPresenceResponse,
    AdminTimeSeriesResponse,
    AdminUptimeResponse,
    ChangelogFilter,
    FeedbackFilter,
    TimeRange,
    UptimeWindow,
} from "~~/shared/types/voicett";

const AUTO_REFRESH_STORAGE_KEY = "voicett:auto-refresh";

export interface TimedCacheEntry<T> {
    value: T;
    storedAt: number;
}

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

export interface CacheSlot<T> {
    get: () => T | null;
    isFresh: (maxAgeMs: number) => boolean;
    set: (value: T) => TimedCacheEntry<T> | null;
    setEntry: (entry: TimedCacheEntry<T> | null) => void;
    clear: () => void;
}

export interface KeyedCacheSlot<K extends string, T> {
    get: (key: K) => T | null;
    isFresh: (key: K, maxAgeMs: number) => boolean;
    set: (key: K, value: T) => TimedCacheEntry<T> | null;
    clear: (key?: K) => void;
    clearExcept: (keep?: K) => void;
    values: () => Array<TimedCacheEntry<T> | undefined>;
}

const slotResetters: Array<() => void> = [];

export function createCacheSlot<T>(registerReset = true): CacheSlot<T> {
    let entry: TimedCacheEntry<T> | null = null;
    const reset = (): void => {
        entry = null;
    };
    if (registerReset) {
        slotResetters.push(reset);
    }

    return {
        get: () => readTimed(entry),
        isFresh: (maxAgeMs) => isFresh(entry, maxAgeMs),
        set(value: T): TimedCacheEntry<T> | null {
            if (!isBrowser()) {
                return null;
            }
            entry = wrapEntry(value);
            return entry;
        },
        setEntry(next: TimedCacheEntry<T> | null): void {
            if (isBrowser()) {
                entry = next;
            }
        },
        clear(): void {
            if (isBrowser()) {
                entry = null;
            }
        },
    };
}

export function createKeyedCacheSlot<K extends string, T>(
    registerReset = true,
): KeyedCacheSlot<K, T> {
    let entries: Partial<Record<K, TimedCacheEntry<T>>> = {};
    const reset = (): void => {
        entries = {};
    };
    if (registerReset) {
        slotResetters.push(reset);
    }

    return {
        get: (key) => readTimed(entries[key]),
        isFresh: (key, maxAgeMs) => isFresh(entries[key], maxAgeMs),
        set(key: K, value: T): TimedCacheEntry<T> | null {
            if (!isBrowser()) {
                return null;
            }
            const wrapped = wrapEntry(value);
            entries[key] = wrapped;
            return wrapped;
        },
        clear(key?: K): void {
            if (!isBrowser()) {
                return;
            }
            if (key !== undefined) {
                delete entries[key];
            } else {
                entries = {};
            }
        },
        clearExcept(keep?: K): void {
            if (!isBrowser()) {
                return;
            }
            for (const key of Object.keys(entries) as K[]) {
                if (key !== keep) {
                    delete entries[key];
                }
            }
        },
        values: () => Object.values(entries),
    };
}

/**
 * Browser-only SWR cache so revisited admin tabs render immediately while fresh
 * snapshots stream in. Guarded against SSR isolate cross-request leakage.
 */
const overviewSlot = createCacheSlot<OverviewEnvelope>();
const seriesSlot = createKeyedCacheSlot<TimeRange, AdminTimeSeriesResponse>();
const guildsSlot = createKeyedCacheSlot<TimeRange, AdminGuildsResponse>();
const uptimeSlot = createKeyedCacheSlot<UptimeWindow, AdminUptimeResponse>();
const dailyActivitySlot = createCacheSlot<AdminDailyActivityResponse>();
const railwaySummarySlot = createCacheSlot<RailwayCostSnapshot>();
const railwaySlot = createKeyedCacheSlot<CostRange, RailwayCostSnapshot>();
const cloudflareSummarySlot = createCacheSlot<CloudflareCostSnapshot>();
const cloudflareSlot = createKeyedCacheSlot<CostRange, CloudflareCostSnapshot>();
const feedbackSlot = createKeyedCacheSlot<FeedbackFilter, AdminFeedbackListResponse>();
const changelogSlot = createKeyedCacheSlot<ChangelogFilter, AdminChangelogListResponse>();
const sourceControlSlot = createKeyedCacheSlot<SourceControlThreadState, SourceControlSnapshot>();
const sourceControlPackagesSlot = createCacheSlot<SourceControlPackagesSnapshot>();
const securitySummarySlot = createCacheSlot<AdminSecuritySnapshot>();
const securitySlot = createKeyedCacheSlot<SecurityIncidentStatusFilter, AdminSecuritySnapshot>();
const infraSlot = createCacheSlot<InfraSnapshot>();
const presenceSlot = createCacheSlot<AdminPresenceResponse>();
const flagsSlot = createCacheSlot<AdminFeatureFlagsResponse>();
const officialServerSlot = createCacheSlot<AdminOfficialServerResponse>();

let selectedUptimeWindow: UptimeWindow = "72h";
slotResetters.push(() => {
    selectedUptimeWindow = "72h";
});

const inFlightRequests = new Map<string, Promise<unknown>>();
const cacheRevision = ref(0);

function bumpCacheRevision(): void {
    if (isBrowser()) {
        cacheRevision.value++;
    }
}

export const adminClientCache = {
    getRevision: (): number => cacheRevision.value,

    getOverview: overviewSlot.get,
    isOverviewFresh: overviewSlot.isFresh,
    setOverview(value: OverviewEnvelope): void {
        overviewSlot.set(value);
        bumpCacheRevision();
    },
    clearOverview(): void {
        overviewSlot.clear();
        bumpCacheRevision();
    },

    getSeries: seriesSlot.get,
    isSeriesFresh: seriesSlot.isFresh,
    setSeries(range: TimeRange, value: AdminTimeSeriesResponse): void {
        seriesSlot.set(range, value);
        if (range === "24h") {
            bumpCacheRevision();
        }
    },

    getGuilds: guildsSlot.get,
    isGuildsFresh: guildsSlot.isFresh,
    setGuilds(range: TimeRange, value: AdminGuildsResponse): void {
        guildsSlot.set(range, value);
    },

    getUptime: uptimeSlot.get,
    isUptimeFresh: uptimeSlot.isFresh,
    setUptime(window: UptimeWindow, value: AdminUptimeResponse): void {
        uptimeSlot.set(window, value);
        bumpCacheRevision();
    },

    getDailyActivity: dailyActivitySlot.get,
    isDailyActivityFresh: dailyActivitySlot.isFresh,
    setDailyActivity(value: AdminDailyActivityResponse): void {
        dailyActivitySlot.set(value);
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
        railwaySummarySlot.get() ??
        railwaySlot.get("24h") ??
        railwaySlot.get("7d") ??
        readTimed(railwaySlot.values()[0]),
    isRailwaySummaryFresh: (maxAgeMs: number): boolean =>
        railwaySummarySlot.isFresh(maxAgeMs) ||
        railwaySlot.values().some((entry) => isFresh(entry, maxAgeMs)),
    setRailwaySummary(value: RailwayCostSnapshot): void {
        railwaySummarySlot.set(value);
    },

    getRailway: railwaySlot.get,
    isRailwayFresh: railwaySlot.isFresh,
    setRailway(range: CostRange, value: RailwayCostSnapshot): void {
        const wrapped = railwaySlot.set(range, value);
        if (wrapped) {
            railwaySummarySlot.setEntry(wrapped);
        }
    },
    clearRailway(range?: CostRange): void {
        if (range) {
            railwaySlot.clear(range);
        } else {
            railwaySlot.clear();
            railwaySummarySlot.clear();
        }
    },

    getCloudflareSummary: (): CloudflareCostSnapshot | null =>
        cloudflareSummarySlot.get() ??
        cloudflareSlot.get("24h") ??
        cloudflareSlot.get("7d") ??
        readTimed(cloudflareSlot.values()[0]),
    isCloudflareSummaryFresh: (maxAgeMs: number): boolean =>
        cloudflareSummarySlot.isFresh(maxAgeMs) ||
        cloudflareSlot.values().some((entry) => isFresh(entry, maxAgeMs)),
    setCloudflareSummary(value: CloudflareCostSnapshot): void {
        cloudflareSummarySlot.set(value);
    },

    getCloudflare: cloudflareSlot.get,
    isCloudflareFresh: cloudflareSlot.isFresh,
    setCloudflare(range: CostRange, value: CloudflareCostSnapshot): void {
        const wrapped = cloudflareSlot.set(range, value);
        if (wrapped) {
            cloudflareSummarySlot.setEntry(wrapped);
        }
    },
    clearCloudflare(range?: CostRange): void {
        if (range) {
            cloudflareSlot.clear(range);
        } else {
            cloudflareSlot.clear();
            cloudflareSummarySlot.clear();
        }
    },

    getFeedback: feedbackSlot.get,
    isFeedbackFresh: feedbackSlot.isFresh,
    setFeedback(filter: FeedbackFilter, value: AdminFeedbackListResponse): void {
        feedbackSlot.set(filter, value);
    },
    clearFeedbackExcept: feedbackSlot.clearExcept,

    getChangelog: changelogSlot.get,
    isChangelogFresh: changelogSlot.isFresh,
    setChangelog(filter: ChangelogFilter, value: AdminChangelogListResponse): void {
        changelogSlot.set(filter, value);
    },
    clearChangelog: changelogSlot.clear,
    clearChangelogExcept: changelogSlot.clearExcept,

    getSelectedUptimeWindow: (): UptimeWindow => (isBrowser() ? selectedUptimeWindow : "72h"),
    setSelectedUptimeWindow(window: UptimeWindow): void {
        if (isBrowser()) {
            selectedUptimeWindow = window;
        }
    },

    getSourceControl: sourceControlSlot.get,
    isSourceControlFresh: sourceControlSlot.isFresh,
    setSourceControl(state: SourceControlThreadState, value: SourceControlSnapshot): void {
        sourceControlSlot.set(state, value);
    },
    clearSourceControl: sourceControlSlot.clear,

    getSourceControlPackages: sourceControlPackagesSlot.get,
    isSourceControlPackagesFresh: sourceControlPackagesSlot.isFresh,
    setSourceControlPackages(value: SourceControlPackagesSnapshot): void {
        sourceControlPackagesSlot.set(value);
    },
    clearSourceControlPackages: sourceControlPackagesSlot.clear,

    getSecuritySummary: (): AdminSecuritySnapshot | null =>
        securitySummarySlot.get() ?? securitySlot.get("active"),
    isSecuritySummaryFresh: (maxAgeMs: number): boolean =>
        securitySummarySlot.isFresh(maxAgeMs) || securitySlot.isFresh("active", maxAgeMs),
    setSecuritySummary(value: AdminSecuritySnapshot): void {
        securitySummarySlot.set(value);
    },

    getSecurity: securitySlot.get,
    isSecurityFresh: securitySlot.isFresh,
    setSecurity(filter: SecurityIncidentStatusFilter, value: AdminSecuritySnapshot): void {
        const wrapped = securitySlot.set(filter, value);
        if (wrapped && filter === "active") {
            securitySummarySlot.setEntry(wrapped);
        }
    },
    clearSecurityExcept(keep?: SecurityIncidentStatusFilter): void {
        if (keep !== "active") {
            securitySummarySlot.clear();
        }
        securitySlot.clearExcept(keep);
    },

    getInfra: infraSlot.get,
    isInfraFresh: infraSlot.isFresh,
    setInfra(value: InfraSnapshot): void {
        infraSlot.set(value);
    },
    clearInfra: infraSlot.clear,

    getPresence: presenceSlot.get,
    isPresenceFresh: presenceSlot.isFresh,
    setPresence(value: AdminPresenceResponse): void {
        presenceSlot.set(value);
    },
    clearPresence: presenceSlot.clear,

    getFlags: flagsSlot.get,
    isFlagsFresh: flagsSlot.isFresh,
    setFlags(value: AdminFeatureFlagsResponse): void {
        flagsSlot.set(value);
    },
    clearFlags: flagsSlot.clear,

    getOfficialServer: officialServerSlot.get,
    isOfficialServerFresh: officialServerSlot.isFresh,
    setOfficialServer(value: AdminOfficialServerResponse): void {
        officialServerSlot.set(value);
    },
    clearOfficialServer: officialServerSlot.clear,

    /**
     * Clears all registered admin cache slots and in-flight dedup entries (e.g. on sign-out)
     * so no previous session telemetry lingers across SPA navigations.
     */
    clearAll(): void {
        for (const resetSlot of slotResetters) {
            resetSlot();
        }
        inFlightRequests.clear();
        bumpCacheRevision();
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
