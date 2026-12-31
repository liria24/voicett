import type { ChartSeries, ChartVerticalMarker, SegmentedOption } from "~~/shared/types/dashboard";
import type {
    InfraScope,
    InfraSnapshot,
    InfraWorkspaceTab,
    RailwayDeploymentDetail,
} from "~~/shared/types/infra";
import type { RailwayCostSnapshot } from "~~/shared/types/railway";
import { mergeDualMetricSeries, projectEventsToChartMarkers } from "~~/shared/utils/chart-markers";
import { formatDateTime, formatShortTime } from "~~/shared/utils/format";

import { adminClientCache } from "~/utils/admin-cache";
import { ADMIN_CACHE_TTLS, ADMIN_DEDUP_KEYS, ADMIN_ENDPOINTS } from "~/utils/admin-resources";
import { NON_LIVE_RAILWAY_DEPLOY_STATUSES } from "~/utils/cost-view-models";
import { formatCloudflareTrigger } from "~/utils/infra-styles";

const LOAD_STRIP_COOKIE_KEY = "voicett:infra-load-strip";

export const INFRA_SCOPE_OPTIONS: readonly SegmentedOption<InfraScope>[] = [
    { value: "all", label: "All" },
    { value: "core", label: "Core" },
    { value: "web", label: "Web" },
];

export interface UnifiedDeploymentRow {
    key: string;
    platform: "core" | "web";
    platformLabel: string;
    id: string;
    status: string;
    createdAt: string;
    title: string;
    commitSha: string | null;
    commitUrl: string | null;
    meta: string;
    coreDetail: RailwayDeploymentDetail | null;
}

export interface CoreLoad1hSummary {
    latestCpu: number | null;
    latestMemMb: number | null;
    peakMemMb: number | null;
}

export interface CoreLoad1hModel {
    labels: string[];
    series: ChartSeries[];
    markers: ChartVerticalMarker[];
    loading: boolean;
    summary: CoreLoad1hSummary | null;
}

const INFRA_TABS: readonly InfraWorkspaceTab[] = ["topology", "logs", "deployments"];

function parseInfraTab(raw: unknown): InfraWorkspaceTab {
    const val: unknown = Array.isArray(raw) ? raw[0] : raw;
    if (typeof val === "string" && (INFRA_TABS as readonly string[]).includes(val)) {
        return val as InfraWorkspaceTab;
    }
    return "topology";
}

export function useInfraData() {
    const route = useRoute();
    const router = useRouter();
    const deploymentsFilter = ref<InfraScope>("all");
    const activeTab = ref<InfraWorkspaceTab>(parseInfraTab(route.query.tab));
    // Persist collapse preference in a cookie so SSR and client hydration agree with zero CLS.
    const loadStripCookie = useCookie<string>(LOAD_STRIP_COOKIE_KEY, {
        default: () => "0",
        sameSite: "lax",
    });
    const loadStripOpen = computed<boolean>(() => loadStripCookie.value === "1");
    const errorMessage = ref<string | null>(null);

    watch(
        () => route.query.tab,
        (next) => {
            const parsed = parseInfraTab(next);
            if (parsed !== activeTab.value) {
                activeTab.value = parsed;
            }
        },
    );

    watch(activeTab, (tab) => {
        const current = parseInfraTab(route.query.tab);
        if (tab !== current) {
            const nextQuery = { ...route.query };
            if (tab === "topology") {
                delete nextQuery.tab;
            } else {
                nextQuery.tab = tab;
            }
            void router.replace({ query: nextQuery });
        }
    });

    const { handleAuthFailure, handleFetchError } = useAdminAuth();
    const { timeZone, timeZoneLabel } = useAdminTimeZone();
    const fetchTask = useAbortableTask();
    const metricsTask = useAbortableTask();

    const infra = shallowRef<InfraSnapshot | null>(adminClientCache.getInfra());
    // Use only the explicit `1h` slot (never `getRailwaySummary()`, which `/admin` seeds with `metrics: []`).
    const railway1h = shallowRef<RailwayCostSnapshot | null>(adminClientCache.getRailway("1h"));
    const attempted = ref<boolean>(infra.value !== null);
    const metricsAttempted = ref<boolean>(railway1h.value !== null);

    function setLoadStripOpen(next: boolean): void {
        loadStripCookie.value = next ? "1" : "0";
    }

    async function loadInitial(): Promise<void> {
        const infraFresh =
            Boolean(infra.value) && adminClientCache.isInfraFresh(ADMIN_CACHE_TTLS.infra);
        const metricsFresh =
            Boolean(railway1h.value) &&
            adminClientCache.isRailwayFresh("1h", ADMIN_CACHE_TTLS.cost1h);

        if (infraFresh && metricsFresh) {
            attempted.value = true;
            metricsAttempted.value = true;
            return;
        }

        await fetchTask.run(async ({ isCurrent }) => {
            try {
                let authRedirected = false;
                let failedInfra = false;
                const [infraData, rw1hData] = await Promise.all([
                    infraFresh
                        ? Promise.resolve(null)
                        : adminClientCache
                              .dedup(ADMIN_DEDUP_KEYS.infra, async () => {
                                  const res = await fetch(ADMIN_ENDPOINTS.infra());
                                  if (handleAuthFailure(res)) {
                                      authRedirected = true;
                                      return null;
                                  }
                                  if (!res.ok) {
                                      throw new Error(`HTTP ${res.status}`);
                                  }
                                  const data = (await res.json()) as InfraSnapshot;
                                  adminClientCache.setInfra(data);
                                  return data;
                              })
                              .catch((err: unknown) => {
                                  if (handleFetchError(err)) {
                                      authRedirected = true;
                                  } else {
                                      failedInfra = true;
                                  }
                                  return null;
                              }),
                    metricsFresh
                        ? Promise.resolve(null)
                        : adminClientCache
                              .dedup(ADMIN_DEDUP_KEYS.railway("1h"), async () => {
                                  const res = await fetch(ADMIN_ENDPOINTS.railway("1h"));
                                  if (handleAuthFailure(res)) {
                                      authRedirected = true;
                                      return null;
                                  }
                                  if (!res.ok) {
                                      throw new Error(`HTTP ${res.status}`);
                                  }
                                  const data = (await res.json()) as RailwayCostSnapshot;
                                  if (data.range === "1h") {
                                      adminClientCache.setRailway("1h", data);
                                  }
                                  return data;
                              })
                              .catch((err: unknown) => {
                                  if (handleFetchError(err)) {
                                      authRedirected = true;
                                  }
                                  return null;
                              }),
                ]);

                if (!isCurrent() || authRedirected) {
                    return;
                }
                if (infraData) {
                    infra.value = infraData;
                } else if (failedInfra && !infra.value) {
                    errorMessage.value = "Failed to load infrastructure status.";
                }
                if (rw1hData && rw1hData.range === "1h") {
                    railway1h.value = rw1hData;
                }
            } finally {
                if (isCurrent()) {
                    attempted.value = true;
                    metricsAttempted.value = true;
                }
            }
        });
    }

    async function refreshMetrics1h(force = false): Promise<void> {
        if (!force && adminClientCache.isRailwayFresh("1h", ADMIN_CACHE_TTLS.cost1h)) {
            const cached = adminClientCache.getRailway("1h");
            if (cached) {
                railway1h.value = cached;
            }
            return;
        }
        await metricsTask.run(async ({ signal, isCurrent }) => {
            try {
                const res = await fetch(
                    `/api/admin/railway?range=1h&refresh=${force ? "1" : "0"}`,
                    { signal },
                );
                if (handleAuthFailure(res) || !res.ok || !isCurrent()) {
                    return;
                }
                const data = (await res.json()) as RailwayCostSnapshot;
                if (isCurrent() && data.range === "1h") {
                    adminClientCache.setRailway("1h", data);
                    railway1h.value = data;
                }
            } catch {
                // Keep existing 1h metrics on transient refresh errors.
            } finally {
                if (isCurrent()) {
                    metricsAttempted.value = true;
                }
            }
        });
    }

    async function refreshAll(): Promise<void> {
        errorMessage.value = null;
        await fetchTask.run(async ({ signal, isCurrent }) => {
            try {
                const [infraRes, rwRes] = await Promise.all([
                    fetch("/api/admin/infra?refresh=1", { signal }),
                    fetch("/api/admin/railway?range=1h&refresh=1", { signal }),
                ]);
                for (const res of [infraRes, rwRes]) {
                    if (handleAuthFailure(res)) {
                        return;
                    }
                }
                if (!isCurrent()) {
                    return;
                }
                if (!infraRes.ok) {
                    errorMessage.value = "Failed to refresh infrastructure status.";
                } else {
                    const data = (await infraRes.json()) as InfraSnapshot;
                    if (isCurrent()) {
                        adminClientCache.setInfra(data);
                        infra.value = data;
                    }
                }
                if (rwRes.ok) {
                    const data = (await rwRes.json()) as RailwayCostSnapshot;
                    if (isCurrent() && data.range === "1h") {
                        adminClientCache.setRailway("1h", data);
                        railway1h.value = data;
                    }
                }
            } catch {
                if (isCurrent()) {
                    errorMessage.value = "Failed to refresh infrastructure status.";
                }
            } finally {
                if (isCurrent()) {
                    attempted.value = true;
                    metricsAttempted.value = true;
                }
            }
        });
    }

    onMounted(() => {
        void loadInitial();
    });

    const core = computed(() => infra.value?.core ?? null);
    const web = computed(() => infra.value?.web ?? null);

    const snapshotNowMs = computed(() => {
        const parsed = infra.value ? Date.parse(infra.value.fetched_at) : Number.NaN;
        return Number.isFinite(parsed) ? parsed : undefined;
    });

    const lastUpdated = computed(() => infra.value?.fetched_at ?? railway1h.value?.fetched_at);

    const mergedMetrics1h = computed(() => {
        const list = railway1h.value?.metrics ?? [];
        const cpuPoints = list.find((m) => m.measurement === "CPU_USAGE")?.points ?? [];
        const memPoints = list.find((m) => m.measurement === "MEMORY_USAGE_GB")?.points ?? [];
        return mergeDualMetricSeries(cpuPoints, memPoints);
    });

    const chartLabels1h = computed(() =>
        mergedMetrics1h.value.timestamps.map((ts) => formatShortTime(ts, "1h", timeZone.value)),
    );

    const chartSeries1h = computed<ChartSeries[]>(() => [
        {
            id: "cpu",
            label: "CPU (vCPU)",
            color: "var(--chart-1)",
            values: mergedMetrics1h.value.leftValues,
            yAxis: "left",
            unit: "vCPU",
        },
        {
            id: "memory",
            label: "Memory (GB)",
            color: "var(--chart-secondary)",
            values: mergedMetrics1h.value.rightValues,
            yAxis: "right",
            unit: "GB",
        },
    ]);

    const chartMarkers1h = computed<ChartVerticalMarker[]>(() => {
        const list = core.value?.deployments ?? [];
        const liveDeploys = list.filter(
            (d) => !NON_LIVE_RAILWAY_DEPLOY_STATUSES.has(d.status.toUpperCase()),
        );
        return projectEventsToChartMarkers(
            mergedMetrics1h.value.timestamps,
            liveDeploys.map((d) => ({
                id: d.id,
                createdAt: d.created_at,
                label: "Deployed",
                detail: formatDateTime(d.created_at, timeZone.value),
            })),
        );
    });

    const loadSummary1h = computed(() => {
        const cpuVals = mergedMetrics1h.value.leftValues.filter(
            (v): v is number => typeof v === "number" && Number.isFinite(v),
        );
        const memVals = mergedMetrics1h.value.rightValues.filter(
            (v): v is number => typeof v === "number" && Number.isFinite(v),
        );
        if (cpuVals.length === 0 && memVals.length === 0) {
            return null;
        }
        const latestCpu = cpuVals.at(-1) ?? null;
        const latestMemGb = memVals.at(-1) ?? null;
        const peakMemGb = memVals.length > 0 ? Math.max(...memVals) : null;
        return {
            latestCpu,
            latestMemMb: latestMemGb !== null ? Math.round(latestMemGb * 1024) : null,
            peakMemMb: peakMemGb !== null ? Math.round(peakMemGb * 1024) : null,
        };
    });

    function sortDeploymentRows(rows: UnifiedDeploymentRow[]): UnifiedDeploymentRow[] {
        return rows.sort((a, b) => {
            const ta = Date.parse(a.createdAt);
            const tb = Date.parse(b.createdAt);
            if (Number.isFinite(ta) && Number.isFinite(tb) && ta !== tb) {
                return tb - ta;
            }
            return b.createdAt.localeCompare(a.createdAt);
        });
    }

    const coreDeploymentRows = computed<UnifiedDeploymentRow[]>(() => {
        const rows: UnifiedDeploymentRow[] = [];
        for (const dep of core.value?.deployments ?? []) {
            const metaParts: string[] = [];
            if (dep.branch) {
                metaParts.push(dep.branch);
            }
            if (dep.commit_author) {
                metaParts.push(dep.commit_author);
            } else if (dep.creator_name) {
                metaParts.push(dep.creator_name);
            }
            if (dep.reason) {
                metaParts.push(dep.reason);
            }
            rows.push({
                key: `core:${dep.id}`,
                platform: "core",
                platformLabel: "Core · Railway",
                id: dep.id,
                status: dep.status,
                createdAt: dep.created_at,
                title: dep.commit_message ?? `Deployment ${dep.id.slice(0, 8)}`,
                commitSha: dep.commit_hash ? dep.commit_hash.slice(0, 7) : null,
                commitUrl: dep.commit_url,
                meta: metaParts.join(" · ") || "Railway deployment",
                coreDetail: dep,
            });
        }
        return sortDeploymentRows(rows);
    });

    const webDeploymentRows = computed<UnifiedDeploymentRow[]>(() => {
        const rows: UnifiedDeploymentRow[] = [];
        const webDeps = web.value?.deployments ?? [];
        webDeps.forEach((dep, idx) => {
            const triggerLabel = formatCloudflareTrigger(dep.triggered_by);
            const metaParts: string[] = [triggerLabel];
            if (dep.source) {
                metaParts.push(dep.source);
            }
            rows.push({
                key: `web:${dep.id}`,
                platform: "web",
                platformLabel: "Web · Cloudflare",
                id: dep.id,
                status: idx === 0 ? "ACTIVE" : "REPLACED",
                createdAt: dep.created_at,
                title: `${web.value?.script_name ?? "voicett-web"} (${triggerLabel})`,
                commitSha: dep.version_id ? dep.version_id.slice(0, 8) : dep.id.slice(0, 8),
                commitUrl: null,
                meta: metaParts.join(" · "),
                coreDetail: null,
            });
        });
        return sortDeploymentRows(rows);
    });

    const unifiedDeployments = computed<UnifiedDeploymentRow[]>(() => {
        const rows: UnifiedDeploymentRow[] = [];
        if (deploymentsFilter.value !== "web") {
            rows.push(...coreDeploymentRows.value);
        }
        if (deploymentsFilter.value !== "core") {
            rows.push(...webDeploymentRows.value);
        }
        return sortDeploymentRows(rows);
    });

    const coreSubtitle = computed(() => {
        const region =
            core.value?.service?.region ?? core.value?.latest_deployment?.instances[0]?.region;
        return region ? `Railway · ${region}` : "Railway";
    });

    const webSubtitle = computed(() => {
        const script = web.value?.script_name;
        return script ? `Cloudflare Workers · ${script}` : "Cloudflare Workers";
    });

    const infraPending = computed(
        () =>
            infra.value === null &&
            !errorMessage.value &&
            (import.meta.server || fetchTask.loading.value || !attempted.value),
    );

    const chartPending1h = computed(
        () =>
            (import.meta.server || fetchTask.loading.value || !metricsAttempted.value) &&
            (railway1h.value === null || railway1h.value.metrics.length === 0),
    );

    const totalDeploymentsCount = computed(
        () => (core.value?.deployments.length ?? 0) + (web.value?.deployments.length ?? 0),
    );

    const showLoadStrip = computed(() => core.value === null || core.value.configured);

    const coreLoad1h = computed<CoreLoad1hModel>(() => ({
        labels: chartLabels1h.value,
        series: chartSeries1h.value,
        markers: chartMarkers1h.value,
        loading: chartPending1h.value,
        summary: loadSummary1h.value,
    }));

    return {
        deploymentsFilter,
        activeTab,
        loadStripOpen,
        setLoadStripOpen,
        timeZone,
        timeZoneLabel,
        errorMessage,
        loading: computed(() => fetchTask.loading.value || metricsTask.loading.value),
        infraPending,
        lastUpdated,
        snapshotNowMs,
        infra,
        core,
        web,
        railway1h,
        showLoadStrip,
        coreLoad1h,
        coreDeploymentRows,
        webDeploymentRows,
        coreSubtitle,
        webSubtitle,
        unifiedDeployments,
        totalDeploymentsCount,
        refreshAll,
        refreshMetrics1h,
    };
}
