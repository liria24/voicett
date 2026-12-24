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
    layout: "admin",
    auth: "user",
});

useHead({
    title: "Security - voicett",
});

type ViewTab = "incidents" | "events" | "origins" | "bot";

const SECURITY_CACHE_TTL_MS = 15_000;

const selectedTab = ref<ViewTab>("incidents");
const selectedFilter = ref<SecurityIncidentStatusFilter>("active");
const errorMessage = ref<string | null>(null);
const bannerNotice = ref<string | null>(null);
const busyIncidents = useBusySet<number>();
const busyOrigins = useBusySet<string>();
const sendingTest = ref(false);

const tabOptions: readonly SegmentedOption<ViewTab>[] = [
    { value: "incidents", label: "Incidents" },
    { value: "events", label: "Events" },
    { value: "origins", label: "Origins" },
    { value: "bot", label: "Bot Signals" },
];

const filterOptions: readonly SegmentedOption<SecurityIncidentStatusFilter>[] = [
    { value: "active", label: "Active" },
    { value: "open", label: "Open" },
    { value: "resolved", label: "Resolved" },
    { value: "false_positive", label: "False positive" },
    { value: "all", label: "All" },
];

const reqFetch = useRequestFetch();
const { handleAuthFailure } = useAdminAuth();

const { data: initialSnapshot } = await useAsyncData<AdminSecuritySnapshot | null>(
    "admin-security-active",
    () =>
        adminClientCache.isSecurityFresh("active", SECURITY_CACHE_TTL_MS)
            ? Promise.resolve(adminClientCache.getSecurity("active"))
            : adminClientCache.dedup("security:active", () =>
                  reqFetch<AdminSecuritySnapshot>("/api/admin/security", {
                      query: {
                          status: "active",
                          limit: 100,
                          event_limit: 80,
                          include_bot: "0",
                      },
                  }).catch(() => null),
              ),
);

const snapshot = shallowRef<AdminSecuritySnapshot | null>(
    initialSnapshot.value ?? adminClientCache.getSecurity("active"),
);
const botSecurityState = shallowRef<GoAdminSecurityResponse | null>(
    snapshot.value?.bot_security ?? null,
);
const botSecurityError = ref<string | null>(snapshot.value?.bot_security_error ?? null);

seedClientCache(
    initialSnapshot.value,
    () => adminClientCache.isSecurityFresh("active", SECURITY_CACHE_TTL_MS),
    (v) => adminClientCache.setSecurity("active", v),
);

const loadTask = useAbortableTask();
const botTask = useAbortableTask();

async function loadSecurity(filter: SecurityIncidentStatusFilter, force = false): Promise<void> {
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

onMounted(() => {
    if (
        !snapshot.value ||
        !adminClientCache.isSecurityFresh(selectedFilter.value, SECURITY_CACHE_TTL_MS)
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
const pending = computed(() => snapshot.value === null && !errorMessage.value);
const snapshotNowMs = computed(() => {
    const parsed = snapshot.value ? Date.parse(snapshot.value.timestamp) : Number.NaN;
    return Number.isFinite(parsed) ? parsed : undefined;
});

const openHighPlus = computed(
    () => (counts.value?.open_critical ?? 0) + (counts.value?.open_high ?? 0),
);
</script>

<template>
    <AdminPanel
        id="security"
        title="Security"
        :loading="loadTask.loading.value || botTask.loading.value"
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
                    class="bg-white dark:bg-neutral-950"
                    @click="sendTestWebhook"
                >
                    <span class="hidden sm:inline">Test alert</span>
                </UButton>
            </UTooltip>
            <ResponsiveSegmentedControl
                v-model="selectedTab"
                :options="tabOptions"
                label="Security view"
                breakpoint="sm"
                select-class="w-[126px] bg-white dark:bg-neutral-950"
            />
        </template>

        <UAlert
            v-if="errorMessage"
            color="error"
            variant="subtle"
            :description="errorMessage"
            class="mb-6"
        />

        <UAlert
            v-if="bannerNotice"
            color="success"
            variant="subtle"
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

        <AdminSecurityIncidentsTab
            v-if="selectedTab === 'incidents'"
            :incidents="incidents"
            :selected-filter="selectedFilter"
            :filter-options="filterOptions"
            :pending="pending"
            :busy-ids="busyIncidents.busy.value"
            :snapshot-now-ms="snapshotNowMs"
            @select-filter="loadSecurity($event, false)"
            @update-incident="updateIncident"
        />

        <AdminSecurityEventsTab v-else-if="selectedTab === 'events'" :events="recentEvents" />

        <AdminSecurityOriginsTab
            v-else-if="selectedTab === 'origins'"
            :origins="knownOrigins"
            :baseline-initialized="Boolean(monitor?.baseline_initialized)"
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
    </AdminPanel>
</template>
