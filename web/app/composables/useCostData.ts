import type { CloudflareCostSnapshot } from "~~/shared/types/cloudflare";
import type { SegmentedOption } from "~~/shared/types/dashboard";
import { COST_RANGES } from "~~/shared/types/railway";
import type { CostRange, RailwayCostSnapshot } from "~~/shared/types/railway";
import {
    computeBurnPaceSummary,
    computeCoreCostDrivers,
    computeQuotaPeakSummary,
} from "~~/shared/utils/cost-summary";

import { adminClientCache } from "~/utils/admin-cache";
import { ADMIN_DEDUP_KEYS, ADMIN_ENDPOINTS, costRangeCacheTtl } from "~/utils/admin-resources";
import {
    buildCoreCostChartModel,
    buildCoreSectionMeta,
    buildCoreUsageSummary,
    buildDailyCostChartModel,
    buildMonthlyBillSummary,
    buildWebCostChartModel,
    buildWebSectionMeta,
} from "~/utils/cost-view-models";
import type { CoreChartMode } from "~/utils/cost-view-models";

export const COST_RANGE_OPTIONS: readonly SegmentedOption<CostRange>[] = [
    { value: "1h", label: "1h" },
    { value: "6h", label: "6h" },
    { value: "24h", label: "24h" },
    { value: "3d", label: "3d" },
    { value: "7d", label: "7d" },
    { value: "30d", label: "30d" },
];

export const CORE_CHART_MODE_OPTIONS: readonly SegmentedOption<CoreChartMode>[] = [
    { value: "resource", label: "Resources" },
    { value: "cost", label: "Cost" },
];

interface PrefetchResult {
    core: RailwayCostSnapshot | null;
    web: CloudflareCostSnapshot | null;
    aborted: boolean;
}

interface InFlightPrefetch {
    range: CostRange;
    controller: AbortController;
    promise: Promise<PrefetchResult>;
}

function buildInitialRangeMap<T>(
    getter: (range: CostRange) => T | null,
): Partial<Record<CostRange, T>> {
    const out: Partial<Record<CostRange, T>> = {};
    for (const r of COST_RANGES) {
        const val = getter(r);
        if (val) {
            out[r] = val;
        }
    }
    return out;
}

export function useCostData() {
    const selectedRange = ref<CostRange>("24h");
    const coreChartMode = ref<CoreChartMode>("resource");
    const errorMessage = ref<string | null>(null);
    const { handleAuthFailure, handleFetchError } = useAdminAuth();
    const { timeZone, timeZoneLabel } = useAdminTimeZone();
    const { syncDailyBurnUsd } = useAdminNavBadges();
    const fetchTask = useAbortableTask();

    const railwayByRange = shallowRef<Partial<Record<CostRange, RailwayCostSnapshot>>>(
        buildInitialRangeMap((r) => adminClientCache.getRailway(r)),
    );
    const cloudflareByRange = shallowRef<Partial<Record<CostRange, CloudflareCostSnapshot>>>(
        buildInitialRangeMap((r) => adminClientCache.getCloudflare(r)),
    );
    const railwaySummary = shallowRef<RailwayCostSnapshot | null>(
        adminClientCache.getRailwaySummary(),
    );
    const cloudflareSummary = shallowRef<CloudflareCostSnapshot | null>(
        adminClientCache.getCloudflareSummary(),
    );
    const coreAttempted = ref<boolean>(railwaySummary.value !== null);
    const webAttempted = ref<boolean>(cloudflareSummary.value !== null);

    let prefetchController: AbortController | null = null;
    let inFlightPrefetch: InFlightPrefetch | null = null;

    function storeCoreSnapshot(snap: RailwayCostSnapshot, clearOtherRanges = false): void {
        if (clearOtherRanges) {
            adminClientCache.clearRailway();
            railwayByRange.value = { [snap.range]: snap };
        } else {
            railwayByRange.value = { ...railwayByRange.value, [snap.range]: snap };
        }
        adminClientCache.setRailway(snap.range, snap);
        railwaySummary.value = snap;
    }

    function storeWebSnapshot(snap: CloudflareCostSnapshot, clearOtherRanges = false): void {
        if (clearOtherRanges) {
            adminClientCache.clearCloudflare();
            cloudflareByRange.value = { [snap.range]: snap };
        } else {
            cloudflareByRange.value = { ...cloudflareByRange.value, [snap.range]: snap };
        }
        adminClientCache.setCloudflare(snap.range, snap);
        cloudflareSummary.value = snap;
    }

    function getRangeFreshness(range: CostRange): { coreFresh: boolean; webFresh: boolean } {
        const ttl = costRangeCacheTtl(range);
        return {
            coreFresh:
                Boolean(railwayByRange.value[range]) && adminClientCache.isRailwayFresh(range, ttl),
            webFresh:
                Boolean(cloudflareByRange.value[range]) &&
                adminClientCache.isCloudflareFresh(range, ttl),
        };
    }

    async function fetchCostPair(options: {
        range: CostRange;
        fetchCore: boolean;
        fetchWeb: boolean;
        refresh: boolean;
        signal: AbortSignal;
        isActive: () => boolean;
        clearOtherRanges?: boolean;
        coreErrorMsg?: string;
    }): Promise<{ core: RailwayCostSnapshot | null; web: CloudflareCostSnapshot | null }> {
        const [rwRes, cfRes] = await Promise.all([
            options.fetchCore
                ? fetch(ADMIN_ENDPOINTS.railway(options.range, options.refresh), {
                      signal: options.signal,
                  })
                : Promise.resolve(null),
            options.fetchWeb
                ? fetch(ADMIN_ENDPOINTS.cloudflare(options.range, options.refresh), {
                      signal: options.signal,
                  })
                : Promise.resolve(null),
        ]);
        for (const res of [rwRes, cfRes]) {
            if (res && handleAuthFailure(res)) {
                return { core: null, web: null };
            }
        }
        if (!options.isActive() || options.signal.aborted) {
            return { core: null, web: null };
        }

        let coreSnap: RailwayCostSnapshot | null = railwayByRange.value[options.range] ?? null;
        let webSnap: CloudflareCostSnapshot | null = cloudflareByRange.value[options.range] ?? null;

        if (rwRes) {
            if (!rwRes.ok) {
                if (options.coreErrorMsg) {
                    errorMessage.value = options.coreErrorMsg;
                }
            } else {
                const data = (await rwRes.json()) as RailwayCostSnapshot;
                if (options.isActive() && !options.signal.aborted && data.range === options.range) {
                    storeCoreSnapshot(data, options.clearOtherRanges);
                    coreSnap = data;
                }
            }
        }
        if (cfRes?.ok) {
            const data = (await cfRes.json()) as CloudflareCostSnapshot;
            if (options.isActive() && !options.signal.aborted && data.range === options.range) {
                storeWebSnapshot(data, options.clearOtherRanges);
                webSnap = data;
            }
        }
        return { core: coreSnap, web: webSnap };
    }

    function handleRangeHover(range: CostRange): void {
        if (range !== selectedRange.value) {
            void prefetchRange(range);
        }
    }

    function prefetchRange(range: CostRange): Promise<PrefetchResult> {
        const { coreFresh, webFresh } = getRangeFreshness(range);
        if (coreFresh && webFresh) {
            return Promise.resolve({
                core: railwayByRange.value[range] ?? null,
                web: cloudflareByRange.value[range] ?? null,
                aborted: false,
            });
        }
        if (inFlightPrefetch && inFlightPrefetch.range === range) {
            return inFlightPrefetch.promise;
        }

        prefetchController?.abort();
        const controller = new AbortController();
        prefetchController = controller;

        const workPromise: Promise<PrefetchResult> = (async () => {
            try {
                const result = await fetchCostPair({
                    range,
                    fetchCore: !coreFresh,
                    fetchWeb: !webFresh,
                    refresh: false,
                    signal: controller.signal,
                    isActive: () => !controller.signal.aborted,
                });
                return { ...result, aborted: controller.signal.aborted };
            } catch {
                return { core: null, web: null, aborted: controller.signal.aborted };
            }
        })();

        inFlightPrefetch = { range, controller, promise: workPromise };
        void workPromise.finally(() => {
            if (inFlightPrefetch?.promise === workPromise) {
                inFlightPrefetch = null;
            }
            if (prefetchController === controller) {
                prefetchController = null;
            }
        });
        return workPromise;
    }

    async function selectRange(range: CostRange): Promise<void> {
        selectedRange.value = range;
        errorMessage.value = null;

        const { coreFresh, webFresh } = getRangeFreshness(range);
        if (coreFresh && webFresh) {
            fetchTask.abort();
            return;
        }

        if (inFlightPrefetch && inFlightPrefetch.range === range) {
            const adopted = inFlightPrefetch;
            inFlightPrefetch = null;
            if (prefetchController === adopted.controller) {
                prefetchController = null;
            }

            await fetchTask.run(async ({ signal, isCurrent }) => {
                const onTaskAbort = (): void => {
                    adopted.controller.abort();
                };
                signal.addEventListener("abort", onTaskAbort, { once: true });
                try {
                    const prefetched = await adopted.promise;
                    if (!isCurrent() || signal.aborted || prefetched.aborted) {
                        return;
                    }
                    if (!prefetched.core && !railwayByRange.value[range]) {
                        errorMessage.value = "Failed to load cost metrics for this range.";
                    }
                } finally {
                    signal.removeEventListener("abort", onTaskAbort);
                }
            });
            return;
        }

        await fetchTask.run(async ({ signal, isCurrent }) => {
            try {
                await fetchCostPair({
                    range,
                    fetchCore: !coreFresh,
                    fetchWeb: !webFresh,
                    refresh: false,
                    signal,
                    isActive: isCurrent,
                    coreErrorMsg: "Failed to load Core metrics for this range.",
                });
            } catch {
                if (isCurrent() && !signal.aborted) {
                    errorMessage.value = "Failed to load cost metrics for this range.";
                }
            }
        });
    }

    async function loadInitial(): Promise<void> {
        const range = selectedRange.value;
        const { coreFresh, webFresh } = getRangeFreshness(range);
        if (coreFresh && webFresh) {
            coreAttempted.value = true;
            webAttempted.value = true;
            return;
        }

        await fetchTask.run(async ({ isCurrent }) => {
            const epoch = adminClientCache.getClearEpoch();
            try {
                let authRedirected = false;
                let failedCore = false;
                const fetchDeduped = async <T extends { range: CostRange }>(
                    key: string,
                    url: string,
                    onStore: (data: T) => void,
                    markCoreError: boolean,
                ): Promise<T | null> =>
                    adminClientCache
                        .dedup(key, async () => {
                            const res = await fetch(url);
                            if (handleAuthFailure(res)) {
                                authRedirected = true;
                                return null;
                            }
                            if (!res.ok) {
                                throw new Error(`HTTP ${res.status}`);
                            }
                            const data = (await res.json()) as T;
                            if (
                                data.range === range &&
                                isCurrent() &&
                                adminClientCache.getClearEpoch() === epoch
                            ) {
                                onStore(data);
                            }
                            return data;
                        })
                        .catch((err: unknown) => {
                            if (handleFetchError(err)) {
                                authRedirected = true;
                            } else if (markCoreError) {
                                failedCore = true;
                            }
                            return null;
                        });

                const [rwData, cfData] = await Promise.all([
                    coreFresh
                        ? Promise.resolve(null)
                        : fetchDeduped<RailwayCostSnapshot>(
                              ADMIN_DEDUP_KEYS.railway(range),
                              ADMIN_ENDPOINTS.railway(range),
                              (d) => adminClientCache.setRailway(range, d),
                              true,
                          ),
                    webFresh
                        ? Promise.resolve(null)
                        : fetchDeduped<CloudflareCostSnapshot>(
                              ADMIN_DEDUP_KEYS.cloudflare(range),
                              ADMIN_ENDPOINTS.cloudflare(range),
                              (d) => adminClientCache.setCloudflare(range, d),
                              false,
                          ),
                ]);
                if (!isCurrent() || authRedirected) {
                    return;
                }
                if (rwData && rwData.range === range) {
                    storeCoreSnapshot(rwData);
                } else if (failedCore && !core.value) {
                    errorMessage.value = "Failed to load Core billing and metrics.";
                }
                if (cfData && cfData.range === range) {
                    storeWebSnapshot(cfData);
                }
            } catch {
                // Handled cleanly on manual refresh.
            } finally {
                if (isCurrent()) {
                    coreAttempted.value = true;
                    webAttempted.value = true;
                }
            }
        });
    }

    async function refreshAll(): Promise<void> {
        const range = selectedRange.value;
        errorMessage.value = null;
        prefetchController?.abort();
        inFlightPrefetch = null;

        await fetchTask.run(async ({ signal, isCurrent }) => {
            try {
                await fetchCostPair({
                    range,
                    fetchCore: true,
                    fetchWeb: true,
                    refresh: true,
                    signal,
                    isActive: isCurrent,
                    clearOtherRanges: true,
                    coreErrorMsg: "Failed to refresh Core billing and metrics.",
                });
            } catch {
                if (isCurrent()) {
                    errorMessage.value = "Failed to refresh billing and metrics.";
                }
            }
        });
    }

    onMounted(() => {
        void loadInitial();
    });

    onBeforeUnmount(() => {
        prefetchController?.abort();
        prefetchController = null;
        inFlightPrefetch = null;
    });

    const activeCoreRange = computed<RailwayCostSnapshot | null>(
        () => railwayByRange.value[selectedRange.value] ?? null,
    );
    const activeWebRange = computed<CloudflareCostSnapshot | null>(
        () => cloudflareByRange.value[selectedRange.value] ?? null,
    );

    const core = computed<RailwayCostSnapshot | null>(
        () =>
            activeCoreRange.value ??
            railwayByRange.value["24h"] ??
            Object.values(railwayByRange.value)[0] ??
            railwaySummary.value,
    );

    const web = computed<CloudflareCostSnapshot | null>(
        () =>
            activeWebRange.value ??
            cloudflareByRange.value["24h"] ??
            Object.values(cloudflareByRange.value)[0] ??
            cloudflareSummary.value,
    );

    const monthlyBill = computed(() => buildMonthlyBillSummary(core.value, web.value));
    const coreUsageCard = computed(() => buildCoreUsageSummary(core.value, timeZone.value));
    const burnPaceSummary = computed(() => computeBurnPaceSummary(core.value));
    const quotaPeakSummary = computed(() => computeQuotaPeakSummary(core.value, web.value));

    watch(
        burnPaceSummary,
        (summary) => {
            if (summary) {
                syncDailyBurnUsd(summary.daily7dUsd);
            }
        },
        { immediate: true },
    );

    const coreCostDrivers = computed(() => computeCoreCostDrivers(core.value?.breakdown ?? []));
    const coreSectionMeta = computed(() => buildCoreSectionMeta(core.value));
    const webSectionMeta = computed(() => buildWebSectionMeta(web.value));

    const lastUpdated = computed(() => core.value?.fetched_at ?? web.value?.fetched_at);
    const corePending = computed(
        () =>
            core.value === null &&
            !errorMessage.value &&
            (import.meta.server || fetchTask.loading.value || !coreAttempted.value),
    );
    const coreChartPending = computed(
        () =>
            (import.meta.server || fetchTask.loading.value || !coreAttempted.value) &&
            (activeCoreRange.value === null || activeCoreRange.value.metrics.length === 0),
    );
    const dailyCostSource = computed<RailwayCostSnapshot | null>(() => {
        if (core.value?.daily_costs !== undefined) {
            return core.value;
        }
        for (const snap of Object.values(railwayByRange.value)) {
            if (snap?.daily_costs !== undefined) {
                return snap;
            }
        }
        return core.value;
    });
    const dailyCostPending = computed(
        () =>
            (import.meta.server || fetchTask.loading.value || !coreAttempted.value) &&
            (dailyCostSource.value?.daily_costs === undefined ||
                dailyCostSource.value.daily_costs.length === 0),
    );
    const webPending = computed(
        () =>
            web.value === null &&
            !errorMessage.value &&
            (import.meta.server || fetchTask.loading.value || !webAttempted.value),
    );
    const webChartPending = computed(
        () =>
            (import.meta.server || fetchTask.loading.value || !webAttempted.value) &&
            (activeWebRange.value === null ||
                (activeWebRange.value.configured && activeWebRange.value.metrics.length === 0)),
    );

    const dailyCostChart = computed(() =>
        buildDailyCostChartModel({
            core: dailyCostSource.value,
            pending: dailyCostPending.value,
        }),
    );

    const coreChart = computed(() =>
        buildCoreCostChartModel({
            core: core.value,
            activeRange: activeCoreRange.value,
            range: selectedRange.value,
            mode: coreChartMode.value,
            timeZone: timeZone.value,
            timeZoneLabel: timeZoneLabel.value,
            pending: coreChartPending.value,
        }),
    );

    const webChart = computed(() =>
        buildWebCostChartModel({
            web: web.value,
            activeRange: activeWebRange.value,
            range: selectedRange.value,
            timeZone: timeZone.value,
            timeZoneLabel: timeZoneLabel.value,
            pending: webChartPending.value,
        }),
    );

    return {
        selectedRange,
        coreChartMode,
        timeZone,
        errorMessage,
        loading: fetchTask.loading,
        lastUpdated,
        core,
        web,
        monthlyBill,
        coreUsageCard,
        burnPaceSummary,
        quotaPeakSummary,
        dailyCostChart,
        coreSectionMeta,
        webSectionMeta,
        coreCostDrivers,
        coreChart,
        webChart,
        corePending,
        webPending,
        handleRangeHover,
        selectRange,
        refreshAll,
    };
}
