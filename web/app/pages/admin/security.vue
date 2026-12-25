<script setup lang="ts">
import type {
    AdminSecurityIncidentUpdateResponse,
    AdminSecuritySnapshot,
    GoAdminSecurityResponse,
    SecurityIncidentItem,
    SecurityIncidentStatus,
    SecurityIncidentStatusFilter,
    SecurityKnownOriginItem,
} from "~~/shared/types/security";
import { formatNumber } from "~~/shared/utils/format";

import type { SegmentedOption } from "~/components/SegmentedControl.vue";
import { adminClientCache } from "~/utils/admin-cache";

definePageMeta({
    auth: "user",
});

useHead({
    title: "Security - voicett",
});

type ViewTab = "incidents" | "events" | "origins" | "bot";

const SECURITY_CACHE_TTL_MS = 15_000;

const route = useRoute();
const router = useRouter();

const selectedTab = ref<ViewTab>("incidents");
const selectedFilter = ref<SecurityIncidentStatusFilter>("active");
const selectedIncidentId = ref<number | null>(null);
const expandedForQueryId = ref<number | null>(null);
const errorMessage = ref<string | null>(null);
const bannerNotice = ref<string | null>(null);
const busyIncidents = useBusySet<number>();
const busyOrigins = useBusySet<string>();
const sendingTest = ref(false);
let stateRevision = 0;

function parseIncidentQueryId(raw: unknown): number | null {
    const val = Array.isArray(raw) ? raw[0] : raw;
    if (typeof val !== "string" || !/^[1-9]\d*$/.test(val)) {
        return null;
    }
    const n = Number(val);
    return Number.isSafeInteger(n) && n > 0 ? n : null;
}

const { timeZone, timeZoneLabel } = useAdminTimeZone();
const { syncSecurityIncidentCounts } = useAdminNavBadges();

const filterOptions: readonly SegmentedOption<SecurityIncidentStatusFilter>[] = [
    { value: "active", label: "Active" },
    { value: "open", label: "Open" },
    { value: "resolved", label: "Resolved" },
    { value: "false_positive", label: "False positive" },
    { value: "all", label: "All" },
];

const reqFetch = useRequestFetch();
const { handleAuthFailure, handleFetchError } = useAdminAuth();

const { data: initialSnapshot, pending: initialPending } =
    await useAsyncData<AdminSecuritySnapshot | null>(
        "admin-security-active",
        () =>
            adminClientCache.isSecurityFresh("active", SECURITY_CACHE_TTL_MS)
                ? Promise.resolve(adminClientCache.getSecurity("active"))
                : adminClientCache
                      .dedup("security:active", () =>
                          reqFetch<AdminSecuritySnapshot>("/api/admin/security", {
                              query: {
                                  status: "active",
                                  limit: 100,
                                  event_limit: 80,
                                  include_bot: "0",
                              },
                          }),
                      )
                      .catch((err: unknown) => {
                          if (!handleFetchError(err) && import.meta.client) {
                              errorMessage.value = "Failed to load security snapshot.";
                          }
                          return null;
                      }),
        { lazy: true },
    );

const snapshot = shallowRef<AdminSecuritySnapshot | null>(
    initialSnapshot.value ?? adminClientCache.getSecurity("active"),
);
const botSecurityState = shallowRef<GoAdminSecurityResponse | null>(
    snapshot.value?.bot_security ?? null,
);
const botSecurityError = ref<string | null>(snapshot.value?.bot_security_error ?? null);

function applyInitialSecuritySnapshot(next: AdminSecuritySnapshot | null | undefined): void {
    if (!next || stateRevision > 0) {
        return;
    }
    syncSecurityIncidentCounts(next.counts);
    if (selectedFilter.value === "active") {
        snapshot.value =
            botSecurityState.value || botSecurityError.value
                ? {
                      ...next,
                      bot_security: botSecurityState.value,
                      ...(botSecurityError.value
                          ? { bot_security_error: botSecurityError.value }
                          : {}),
                  }
                : next;
    }
    seedClientCache(
        next,
        () => adminClientCache.isSecurityFresh("active", SECURITY_CACHE_TTL_MS),
        (v) => adminClientCache.setSecurity("active", v),
    );
}

applyInitialSecuritySnapshot(initialSnapshot.value);
watch(initialSnapshot, (next) => {
    applyInitialSecuritySnapshot(next);
});

const loadTask = useAbortableTask();
const botTask = useAbortableTask();

async function loadSecurity(filter: SecurityIncidentStatusFilter, force = false): Promise<void> {
    stateRevision++;
    selectedFilter.value = filter;
    errorMessage.value = null;

    const cached = adminClientCache.getSecurity(filter);
    if (!force && cached && adminClientCache.isSecurityFresh(filter, SECURITY_CACHE_TTL_MS)) {
        snapshot.value = cached;
        loadTask.abort();
        return;
    }

    await loadTask.run(async ({ signal, isCurrent }) => {
        try {
            const params = new URLSearchParams({
                status: filter,
                limit: "100",
                event_limit: "80",
                include_bot: "0",
            });
            if (force) {
                params.set("refresh", "1");
            }
            const res = await fetch(`/api/admin/security?${params.toString()}`, { signal });
            if (handleAuthFailure(res) || !isCurrent()) {
                return;
            }
            if (!res.ok) {
                errorMessage.value = "Failed to load security snapshot.";
                return;
            }
            const next = (await res.json()) as AdminSecuritySnapshot;
            if (!isCurrent()) {
                return;
            }
            syncSecurityIncidentCounts(next.counts);
            if (force) {
                const freshSnap: AdminSecuritySnapshot = {
                    ...next,
                    bot_security: botSecurityState.value,
                    ...(botSecurityError.value
                        ? { bot_security_error: botSecurityError.value }
                        : {}),
                };
                snapshot.value = freshSnap;
                adminClientCache.setSecurity(filter, freshSnap);
                adminClientCache.clearSecurityExcept(filter);
            } else {
                const merged: AdminSecuritySnapshot =
                    botSecurityState.value || botSecurityError.value
                        ? {
                              ...next,
                              bot_security: botSecurityState.value,
                              ...(botSecurityError.value
                                  ? { bot_security_error: botSecurityError.value }
                                  : {}),
                          }
                        : next;
                snapshot.value = merged;
                adminClientCache.setSecurity(filter, merged);
            }
        } catch {
            if (isCurrent()) {
                errorMessage.value = "Failed to load security snapshot.";
            }
        }
    });
}

async function loadBotSignals(force = false): Promise<void> {
    botSecurityError.value = null;
    await botTask.run(async ({ signal, isCurrent }) => {
        try {
            const params = new URLSearchParams({
                status: selectedFilter.value,
                limit: "1",
                event_limit: "0",
                include_origins: "0",
                include_bot: "1",
            });
            if (force) {
                params.set("refresh", "1");
            }
            const res = await fetch(`/api/admin/security?${params.toString()}`, { signal });
            if (handleAuthFailure(res) || !isCurrent()) {
                return;
            }
            if (!res.ok) {
                botSecurityError.value = "Unable to load runtime bot signals. Try again shortly.";
                return;
            }
            const next = (await res.json()) as AdminSecuritySnapshot;
            if (!isCurrent()) {
                return;
            }
            syncSecurityIncidentCounts(next.counts);
            botSecurityState.value = next.bot_security ?? null;
            botSecurityError.value = next.bot_security_error ?? null;
            if (snapshot.value) {
                const { bot_security_error: _prevErr, ...rest } = snapshot.value;
                const updated: AdminSecuritySnapshot = {
                    ...rest,
                    bot_security: botSecurityState.value,
                    ...(botSecurityError.value
                        ? { bot_security_error: botSecurityError.value }
                        : {}),
                };
                snapshot.value = updated;
                adminClientCache.setSecurity(selectedFilter.value, updated);
            }
        } catch {
            if (isCurrent()) {
                botSecurityError.value =
                    "Unable to load runtime bot signals. Check your connection.";
            }
        }
    });
}

async function handleRefresh(): Promise<void> {
    if (selectedTab.value === "bot") {
        await Promise.all([loadSecurity(selectedFilter.value, true), loadBotSignals(true)]);
        return;
    }
    // Invalidate cached bot telemetry when refreshing from another tab so stale
    // signals/errors are never carried forward into the new cache entry.
    botTask.abort();
    botSecurityState.value = null;
    botSecurityError.value = null;
    await loadSecurity(selectedFilter.value, true);
}

async function updateIncident(
    item: SecurityIncidentItem,
    nextStatus: SecurityIncidentStatus,
): Promise<void> {
    await busyIncidents.run(item.id, async () => {
        errorMessage.value = null;
        bannerNotice.value = null;

        try {
            const res = await fetch("/api/admin/security/incidents", {
                method: "PATCH",
                headers: { "Content-Type": "application/json" },
                body: JSON.stringify({ id: item.id, status: nextStatus }),
            });
            if (handleAuthFailure(res)) {
                return;
            }
            if (!res.ok) {
                const errPayload = (await res.json().catch(() => null)) as {
                    message?: string;
                } | null;
                errorMessage.value = errPayload?.message ?? "Failed to update incident status.";
                return;
            }
            const updated = (await res.json()) as AdminSecurityIncidentUpdateResponse;
            stateRevision++;
            syncSecurityIncidentCounts(updated.counts);
            if (activeSlideoverIncident.value?.id === updated.incident.id) {
                activeSlideoverIncident.value = updated.incident;
            }
            const cur = snapshot.value;
            const filter = selectedFilter.value;
            if (cur && cur.status_filter === filter) {
                const matches =
                    filter === "all" ||
                    (filter === "active"
                        ? updated.incident.status === "open" ||
                          updated.incident.status === "acknowledged"
                        : updated.incident.status === filter);
                const nextIncidents = matches
                    ? cur.incidents.map((entry) =>
                          entry.id === updated.incident.id ? updated.incident : entry,
                      )
                    : cur.incidents.filter((entry) => entry.id !== updated.incident.id);
                const nextSnap: AdminSecuritySnapshot = {
                    ...cur,
                    timestamp: updated.timestamp,
                    counts: updated.counts,
                    incidents: nextIncidents,
                };
                snapshot.value = nextSnap;
                adminClientCache.setSecurity(filter, nextSnap);
                adminClientCache.clearSecurityExcept(filter);
            } else {
                adminClientCache.clearSecurityExcept();
                await loadSecurity(filter, true);
            }
        } catch {
            errorMessage.value = "Failed to update incident status.";
        }
    });
}

async function mutateOrigin(
    origin: SecurityKnownOriginItem,
    action: "trust" | "untrust" | "delete",
): Promise<void> {
    const key = `${origin.kind}:${origin.value}`;
    await busyOrigins.run(key, async () => {
        errorMessage.value = null;

        try {
            const res = await fetch("/api/admin/security/origins", {
                method: "POST",
                headers: { "Content-Type": "application/json" },
                body: JSON.stringify({
                    action,
                    kind: origin.kind,
                    value: origin.value,
                }),
            });
            if (handleAuthFailure(res)) {
                return;
            }
            if (!res.ok) {
                errorMessage.value = "Failed to update known origin.";
                return;
            }
            adminClientCache.clearSecurityExcept();
            await loadSecurity(selectedFilter.value, true);
        } catch {
            errorMessage.value = "Failed to update known origin.";
        }
    });
}

async function sendTestWebhook(): Promise<void> {
    if (sendingTest.value) {
        return;
    }
    sendingTest.value = true;
    errorMessage.value = null;
    bannerNotice.value = null;
    try {
        const res = await fetch("/api/admin/security/test-webhook", {
            method: "POST",
        });
        if (handleAuthFailure(res)) {
            return;
        }
        if (!res.ok) {
            const errBody = (await res.json().catch(() => null)) as { message?: string } | null;
            errorMessage.value = errBody?.message ?? "Failed to send test webhook.";
            return;
        }
        bannerNotice.value = "Test security alert delivered to Discord webhook.";
        await loadSecurity(selectedFilter.value, true);
    } catch {
        errorMessage.value = "Failed to send test webhook.";
    } finally {
        sendingTest.value = false;
    }
}

const activeSlideoverIncident = shallowRef<SecurityIncidentItem | null>(null);

function selectIncident(item: SecurityIncidentItem): void {
    selectedIncidentId.value = item.id;
    activeSlideoverIncident.value = item;
    if (parseIncidentQueryId(route.query.incident) !== item.id) {
        void router.replace({ query: { ...route.query, incident: String(item.id) } });
    }
}

function closeIncidentSlideover(): void {
    selectedIncidentId.value = null;
    activeSlideoverIncident.value = null;
    if ("incident" in route.query) {
        const nextQuery = { ...route.query };
        delete nextQuery.incident;
        void router.replace({ query: nextQuery });
    }
}

onMounted(() => {
    const queryId = parseIncidentQueryId(route.query.incident);
    if (queryId !== null) {
        selectedIncidentId.value = queryId;
    }
    if (
        !initialPending.value &&
        (!snapshot.value ||
            !adminClientCache.isSecurityFresh(selectedFilter.value, SECURITY_CACHE_TTL_MS))
    ) {
        void loadSecurity(selectedFilter.value, false);
    }
    if (selectedTab.value === "bot" && botSecurityState.value === null) {
        void loadBotSignals(false);
    }
});

watch(selectedTab, (tab) => {
    if (tab === "bot" && (botSecurityState.value === null || botSecurityError.value !== null)) {
        void loadBotSignals(false);
    }
});

const counts = computed(() => snapshot.value?.counts);
const monitor = computed(() => snapshot.value?.monitor);
const incidents = computed(() => snapshot.value?.incidents ?? []);
const recentEvents = computed(() => snapshot.value?.recent_events ?? []);
const knownOrigins = computed(() => snapshot.value?.known_origins ?? []);
const pending = computed(
    () =>
        snapshot.value === null &&
        !errorMessage.value &&
        (initialPending.value || loadTask.loading.value || import.meta.server),
);

watch(
    () => route.query.incident,
    (rawQueryId, prevRawQueryId) => {
        const queryId = parseIncidentQueryId(rawQueryId);
        const prevQueryId = parseIncidentQueryId(prevRawQueryId);
        if (queryId === null && prevQueryId !== null) {
            selectedIncidentId.value = null;
            activeSlideoverIncident.value = null;
            expandedForQueryId.value = null;
        }
    },
);

watch(
    [() => route.query.incident, incidents, snapshot],
    ([rawQueryId, list, snap]) => {
        const queryId = parseIncidentQueryId(rawQueryId);
        const targetId = queryId ?? selectedIncidentId.value;
        if (targetId === null) {
            return;
        }
        const matched = list.find((entry) => entry.id === targetId);
        if (matched) {
            selectedIncidentId.value = matched.id;
            activeSlideoverIncident.value = matched;
            return;
        }
        // Only auto-expand to `all` on the client when resolving an unmounted deep-link target;
        // never hijack the active filter after resolving an already-open incident in the slideover.
        if (
            import.meta.client &&
            queryId !== null &&
            activeSlideoverIncident.value?.id !== queryId &&
            snap &&
            selectedFilter.value !== "all" &&
            expandedForQueryId.value !== queryId
        ) {
            expandedForQueryId.value = queryId;
            selectedTab.value = "incidents";
            void loadSecurity("all", false);
        }
    },
    { immediate: true },
);
const snapshotNowMs = computed(() => {
    const parsed = snapshot.value ? Date.parse(snapshot.value.timestamp) : Number.NaN;
    return Number.isFinite(parsed) ? parsed : undefined;
});

const openHighPlus = computed(
    () => (counts.value?.open_critical ?? 0) + (counts.value?.open_high ?? 0),
);

const workspaceTabs = computed<
    Array<{ id: ViewTab; label: string; count: string; dotClass?: string }>
>(() => [
    {
        id: "incidents",
        label: "Incidents",
        count: snapshot.value ? formatNumber(incidents.value.length) : "-",
        dotClass:
            openHighPlus.value > 0
                ? "bg-rose-500"
                : (counts.value?.open_total ?? 0) > 0
                  ? "bg-amber-500"
                  : undefined,
    },
    {
        id: "events",
        label: "Events",
        count: snapshot.value ? formatNumber(recentEvents.value.length) : "-",
    },
    {
        id: "origins",
        label: "Origins",
        count: snapshot.value ? formatNumber(knownOrigins.value.length) : "-",
    },
    {
        id: "bot",
        label: "Bot signals",
        count: botSecurityState.value
            ? formatNumber(botSecurityState.value.recent_events.length)
            : "-",
    },
]);
</script>

<template>
    <AdminPanel
        id="security"
        title="Security"
        :loading="initialPending || loadTask.loading.value || botTask.loading.value"
        :last-updated="snapshot?.timestamp"
        @refresh="handleRefresh"
    >
        <template #controls>
            <UTooltip v-if="monitor?.webhook_configured" text="Send test alert">
                <UButton
                    color="neutral"
                    variant="outline"
                    size="sm"
                    icon="i-ph-bell-ringing"
                    aria-label="Test alert"
                    :loading="sendingTest"
                    class="touch-target max-sm:size-8 max-sm:justify-center max-sm:px-0"
                    @click="sendTestWebhook"
                >
                    <span class="hidden sm:inline">Test alert</span>
                </UButton>
            </UTooltip>
        </template>

        <UAlert
            v-if="errorMessage"
            color="error"
            variant="subtle"
            icon="i-ph-warning-circle"
            :description="errorMessage"
            class="mb-6"
        />

        <UAlert
            v-if="bannerNotice"
            color="success"
            variant="subtle"
            icon="i-ph-check-circle"
            :description="bannerNotice"
            class="mb-6"
        />

        <StatGrid :cols="4">
            <StatCard
                label="Critical / High"
                :value="counts ? formatNumber(openHighPlus) : '-'"
                :status-dot="openHighPlus > 0 ? 'error' : 'online'"
                :detail="
                    counts
                        ? `${counts.open_critical} critical · ${counts.open_high} high`
                        : 'Loading...'
                "
            />
            <StatCard
                label="Open incidents"
                :value="counts ? formatNumber(counts.open_total) : '-'"
                :status-dot="(counts?.open_total ?? 0) > 0 ? 'warn' : 'online'"
                :detail="
                    counts
                        ? `${counts.acknowledged_total} ack · ${counts.resolved_total} resolved`
                        : undefined
                "
            />
            <StatCard
                label="Events (24h)"
                :value="snapshot ? formatNumber(snapshot.events_24h) : '-'"
                detail="Balanced audit & anomaly log"
            />
            <StatCard
                label="Alert webhook"
                :value="monitor ? (monitor.webhook_configured ? 'Active' : 'Unset') : '-'"
                :status-dot="monitor?.webhook_configured ? 'online' : 'idle'"
                :detail="
                    monitor
                        ? `Min severity: ${monitor.alert_min_severity} · $${monitor.railway_monthly_usd_threshold}/mo cap`
                        : undefined
                "
            />
        </StatGrid>

        <AdminTabbedCard
            v-model="selectedTab"
            :tabs="workspaceTabs"
            label="Security views"
            id-prefix="sec"
            :body-class="
                selectedTab === 'incidents' && incidents.length > 0 && !pending
                    ? 'p-0'
                    : 'p-4 sm:p-5'
            "
            class="mt-6 flex-1"
        >
            <template #controls>
                <ResponsiveSegmentedControl
                    v-if="selectedTab === 'incidents'"
                    :model-value="selectedFilter"
                    :options="filterOptions"
                    label="Filter incident status"
                    breakpoint="md"
                    select-class="w-36"
                    @update:model-value="loadSecurity($event, false)"
                />
                <span
                    v-else-if="selectedTab === 'origins'"
                    class="text-[13px]/5 text-neutral-500 @xl:pe-2 dark:text-neutral-400"
                >
                    Baseline:
                    {{ monitor?.baseline_initialized ? "Initialized" : "Pending first cron" }}
                </span>
                <span
                    v-else-if="selectedTab === 'bot'"
                    class="font-id text-[13px]/5 text-neutral-500 @xl:pe-2 dark:text-neutral-400"
                >
                    {{
                        botSecurityState?.boot_id
                            ? `boot ${botSecurityState.boot_id.slice(0, 8)}`
                            : botTask.loading.value
                              ? "loading..."
                              : "unavailable"
                    }}
                </span>
                <span
                    v-else-if="selectedTab === 'events'"
                    class="text-[13px]/5 text-neutral-500 @xl:pe-2 dark:text-neutral-400"
                >
                    Latest audit log
                </span>
            </template>

            <AdminSecurityIncidentsTab
                v-if="selectedTab === 'incidents'"
                :incidents="incidents"
                :selected-id="selectedIncidentId"
                :pending="pending"
                :snapshot-now-ms="snapshotNowMs"
                @select="selectIncident"
            />

            <AdminSecurityEventsTab
                v-else-if="selectedTab === 'events'"
                :events="recentEvents"
                :time-zone="timeZone"
                :time-zone-label="timeZoneLabel"
            />

            <AdminSecurityOriginsTab
                v-else-if="selectedTab === 'origins'"
                :origins="knownOrigins"
                :busy-keys="busyOrigins.busy.value"
                :snapshot-now-ms="snapshotNowMs"
                @mutate-origin="mutateOrigin"
            />

            <AdminSecurityBotSignalsTab
                v-else
                :bot-security="botSecurityState"
                :bot-security-error="botSecurityError"
                :loading="botTask.loading.value"
                :snapshot-now-ms="snapshotNowMs"
                @retry="loadBotSignals(true)"
            />
        </AdminTabbedCard>

        <AdminSecurityIncidentDetailSlideover
            :incident="activeSlideoverIncident"
            :busy="
                activeSlideoverIncident !== null &&
                busyIncidents.busy.value.has(activeSlideoverIncident.id)
            "
            :time-zone="timeZone"
            :snapshot-now-ms="snapshotNowMs"
            @close="closeIncidentSlideover"
            @update-incident="updateIncident"
        />
    </AdminPanel>
</template>
