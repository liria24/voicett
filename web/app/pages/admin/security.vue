<script setup lang="ts">
import type { SegmentedOption } from "~/components/SegmentedControl.vue";
import { adminClientCache } from "~/utils/admin-cache";
import type {
    AdminSecurityIncidentUpdateResponse,
    AdminSecuritySnapshot,
    GoAdminSecurityResponse,
    SecurityIncidentItem,
    SecurityIncidentSeverity,
    SecurityIncidentStatus,
    SecurityIncidentStatusFilter,
    SecurityKnownOriginItem,
} from "~~/shared/types/security";
import { formatDateTime, formatNumber, formatRelativeTime } from "~~/shared/utils/format";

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
const busyIncidentIds = ref<Set<number>>(new Set());
const busyOrigins = ref<Set<string>>(new Set());
const sendingTest = ref(false);

const tabOptions: readonly SegmentedOption<ViewTab>[] = [
    { value: "incidents", label: "Incidents" },
    { value: "events", label: "Events" },
    { value: "origins", label: "Origins" },
    { value: "bot", label: "Bot Signals" },
];

const tabSelectItems = tabOptions.map((opt) => ({
    value: opt.value,
    label: opt.label,
}));

const filterOptions: readonly SegmentedOption<SecurityIncidentStatusFilter>[] = [
    { value: "active", label: "Active" },
    { value: "open", label: "Open" },
    { value: "resolved", label: "Resolved" },
    { value: "false_positive", label: "False positive" },
    { value: "all", label: "All" },
];

const filterSelectItems = filterOptions.map((opt) => ({
    value: opt.value,
    label: opt.label,
}));

const reqFetch = useRequestFetch();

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

if (
    import.meta.client &&
    initialSnapshot.value &&
    !adminClientCache.isSecurityFresh("active", SECURITY_CACHE_TTL_MS)
) {
    adminClientCache.setSecurity("active", initialSnapshot.value);
}

const loadTask = useAbortableTask();
const botTask = useAbortableTask();

function handleAuthFailure(res: Response): boolean {
    if (res.status === 401 || res.status === 403) {
        window.location.href = "/login";
        return true;
    }
    return false;
}

async function loadSecurity(
    filter: SecurityIncidentStatusFilter,
    force = false,
): Promise<void> {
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
            if (force) params.set("refresh", "1");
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
            if (force) params.set("refresh", "1");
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
    if (busyIncidentIds.value.has(item.id)) {
        return;
    }
    const nextBusy = new Set(busyIncidentIds.value);
    nextBusy.add(item.id);
    busyIncidentIds.value = nextBusy;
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
            errorMessage.value = "Failed to update incident status.";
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
    } finally {
        const cleaned = new Set(busyIncidentIds.value);
        cleaned.delete(item.id);
        busyIncidentIds.value = cleaned;
    }
}

async function mutateOrigin(
    origin: SecurityKnownOriginItem,
    action: "trust" | "untrust" | "delete",
): Promise<void> {
    const key = `${origin.kind}:${origin.value}`;
    if (busyOrigins.value.has(key)) {
        return;
    }
    const nextBusy = new Set(busyOrigins.value);
    nextBusy.add(key);
    busyOrigins.value = nextBusy;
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
    } finally {
        const cleaned = new Set(busyOrigins.value);
        cleaned.delete(key);
        busyOrigins.value = cleaned;
    }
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
    if (!snapshot.value || !adminClientCache.isSecurityFresh(selectedFilter.value, SECURITY_CACHE_TTL_MS)) {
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
const botSecurity = computed(() => botSecurityState.value);
const pending = computed(() => snapshot.value === null && !errorMessage.value);
const snapshotNowMs = computed(() => {
    const parsed = snapshot.value ? Date.parse(snapshot.value.timestamp) : Number.NaN;
    return Number.isFinite(parsed) ? parsed : undefined;
});

const openHighPlus = computed(
    () => (counts.value?.open_critical ?? 0) + (counts.value?.open_high ?? 0),
);

function severityBadgeColor(
    sev: SecurityIncidentSeverity | "info",
): "error" | "warning" | "info" | "neutral" {
    if (sev === "critical" || sev === "high") return "error";
    if (sev === "medium") return "warning";
    if (sev === "low") return "info";
    return "neutral";
}

const botCounterRows = computed(() => {
    const c = botSecurity.value?.counters;
    if (!c) return [];
    return [
        { label: "HTTP Auth Failures (401)", value: c.http_auth_failures },
        { label: "HTTP Static Bearer Uses", value: c.http_static_bearer_uses },
        { label: "HTTP 404 Probes", value: c.http_not_found_probes },
        { label: "DM Interactions Rejected", value: c.dm_rejected },
        { label: "Permission Denied", value: c.permission_denied },
        { label: "/feedback Cooldown Hits", value: c.feedback_cooldown_hits },
        { label: "Invalid Regex Attempts", value: c.dict_invalid_regex },
        { label: "Dictionary Mutations", value: c.dict_mutations },
        { label: "Guild Joins / Leaves", value: `${c.guild_joins} / ${c.guild_leaves}` },
        { label: "TTS Enqueue Errors", value: c.tts_enqueue_errors },
    ];
});

const recentBotEvents = computed(() => (botSecurity.value?.recent_events ?? []).slice(0, 20));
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
            <div class="hidden sm:block">
                <SegmentedControl
                    :model-value="selectedTab"
                    :options="tabOptions"
                    label="Security view"
                    @update:model-value="selectedTab = $event"
                />
            </div>
            <div class="sm:hidden">
                <USelect
                    :model-value="selectedTab"
                    :items="tabSelectItems"
                    value-key="value"
                    label-key="label"
                    color="neutral"
                    variant="outline"
                    size="sm"
                    aria-label="Security view"
                    class="w-[126px] bg-white dark:bg-neutral-950"
                    @update:model-value="selectedTab = $event as ViewTab"
                />
            </div>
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

        <!-- Incidents tab -->
        <section
            v-if="selectedTab === 'incidents'"
            class="mt-6 rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div class="mb-4 flex flex-wrap items-center justify-between gap-3">
                <div class="flex items-baseline gap-2">
                    <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                        Incidents
                    </h2>
                    <span class="text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400">
                        {{ formatNumber(incidents.length) }}
                    </span>
                </div>
                <div class="hidden sm:block">
                    <SegmentedControl
                        :model-value="selectedFilter"
                        :options="filterOptions"
                        label="Filter incident status"
                        @update:model-value="loadSecurity($event, false)"
                    />
                </div>
                <div class="sm:hidden">
                    <USelect
                        :model-value="selectedFilter"
                        :items="filterSelectItems"
                        value-key="value"
                        label-key="label"
                        color="neutral"
                        variant="outline"
                        size="sm"
                        aria-label="Filter incident status"
                        class="w-[140px] bg-white dark:bg-neutral-950"
                        @update:model-value="loadSecurity($event as SecurityIncidentStatusFilter, false)"
                    />
                </div>
            </div>

            <div v-if="pending" class="space-y-3" aria-hidden="true">
                <USkeleton class="h-24 w-full rounded-lg" />
                <USkeleton class="h-24 w-full rounded-lg" />
            </div>

            <UEmpty
                v-else-if="incidents.length === 0"
                variant="naked"
                description="No security incidents match this filter."
                :ui="{ root: 'py-12', description: 'text-[13px] text-neutral-500 dark:text-neutral-400' }"
            />

            <ul v-else class="divide-y divide-neutral-100 dark:divide-neutral-900">
                <li
                    v-for="item in incidents"
                    :key="item.id"
                    class="flex flex-col justify-between gap-4 py-4 first:pt-1 last:pb-1 lg:flex-row lg:items-start [content-visibility:auto] [contain-intrinsic-size:120px]"
                >
                    <div class="min-w-0 flex-1">
                        <div class="flex flex-wrap items-center gap-2 text-[12px]">
                            <UBadge
                                :color="severityBadgeColor(item.severity)"
                                variant="subtle"
                                size="xs"
                                class="uppercase"
                            >
                                {{ item.severity }}
                            </UBadge>
                            <UBadge color="neutral" variant="outline" size="xs">
                                {{ item.category }}
                            </UBadge>
                            <UBadge color="neutral" variant="soft" size="xs">
                                {{ item.status }}
                            </UBadge>
                            <span class="text-neutral-500 tabular-nums dark:text-neutral-400">
                                #{{ item.id }} · {{ item.occurrence_count }}x ·
                                {{ formatRelativeTime(item.last_seen_at, snapshotNowMs) }}
                            </span>
                        </div>

                        <p class="mt-2 text-[14px] font-medium text-neutral-950 dark:text-white">
                            {{ item.title }}
                        </p>
                        <p class="mt-1 max-w-[75ch] text-[13px] leading-relaxed text-neutral-600 dark:text-neutral-400">
                            {{ item.description }}
                        </p>

                        <div
                            v-if="item.evidence && Object.keys(item.evidence).length > 0"
                            class="mt-2.5 flex flex-wrap gap-1.5"
                        >
                            <span
                                v-for="(val, key) in item.evidence"
                                :key="String(key)"
                                class="rounded border border-neutral-200 bg-neutral-50 px-2 py-0.5 font-mono text-[11px] text-neutral-700 dark:border-neutral-800 dark:bg-neutral-900 dark:text-neutral-300"
                            >
                                {{ key }}={{ typeof val === "string" ? val : JSON.stringify(val) }}
                            </span>
                        </div>

                        <p
                            v-if="item.resolution_note"
                            class="mt-2 text-[12px] text-neutral-500 dark:text-neutral-400"
                        >
                            Note: {{ item.resolution_note }}
                        </p>
                    </div>

                    <div class="flex shrink-0 flex-wrap items-center gap-1.5">
                        <UButton
                            v-if="item.status === 'open'"
                            color="neutral"
                            variant="outline"
                            size="xs"
                            label="Acknowledge"
                            :loading="busyIncidentIds.has(item.id)"
                            class="bg-white dark:bg-neutral-950"
                            @click="updateIncident(item, 'acknowledged')"
                        />
                        <UButton
                            v-if="item.status !== 'resolved'"
                            color="neutral"
                            variant="outline"
                            size="xs"
                            label="Resolve"
                            :loading="busyIncidentIds.has(item.id)"
                            class="bg-white dark:bg-neutral-950"
                            @click="updateIncident(item, 'resolved')"
                        />
                        <UButton
                            v-if="item.status !== 'false_positive'"
                            color="neutral"
                            variant="ghost"
                            size="xs"
                            label="False positive"
                            :loading="busyIncidentIds.has(item.id)"
                            @click="updateIncident(item, 'false_positive')"
                        />
                        <UButton
                            v-if="item.status === 'resolved' || item.status === 'false_positive'"
                            color="neutral"
                            variant="ghost"
                            size="xs"
                            label="Reopen"
                            :loading="busyIncidentIds.has(item.id)"
                            @click="updateIncident(item, 'open')"
                        />
                    </div>
                </li>
            </ul>
        </section>

        <!-- Audit events tab -->
        <section
            v-else-if="selectedTab === 'events'"
            class="mt-6 rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div class="mb-4 flex items-baseline justify-between gap-2">
                <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                    Recent security events
                </h2>
                <span class="text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400">
                    {{ formatNumber(recentEvents.length) }}
                </span>
            </div>

            <UEmpty
                v-if="recentEvents.length === 0"
                variant="naked"
                description="No recorded security events yet."
                :ui="{ root: 'py-10', description: 'text-[13px] text-neutral-500 dark:text-neutral-400' }"
            />

            <div v-else class="overflow-x-auto">
                <table class="w-full text-left text-[13px]">
                    <thead>
                        <tr class="border-b border-neutral-200 text-[12px] text-neutral-500 dark:border-neutral-800 dark:text-neutral-400">
                            <th class="pb-2 pr-3 font-medium">Time (UTC)</th>
                            <th class="pb-2 pr-3 font-medium">Severity</th>
                            <th class="pb-2 pr-3 font-medium">Source / Type</th>
                            <th class="pb-2 pr-3 font-medium">Origin</th>
                            <th class="pb-2 font-medium">Summary</th>
                        </tr>
                    </thead>
                    <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                        <tr v-for="ev in recentEvents" :key="ev.id">
                            <td class="py-2.5 pr-3 whitespace-nowrap tabular-nums text-neutral-500 dark:text-neutral-400">
                                {{ formatDateTime(ev.occurred_at) }}
                            </td>
                            <td class="py-2.5 pr-3">
                                <UBadge :color="severityBadgeColor(ev.severity)" variant="subtle" size="xs">
                                    {{ ev.severity }}
                                </UBadge>
                            </td>
                            <td class="py-2.5 pr-3 font-mono text-[12px] text-neutral-700 dark:text-neutral-300">
                                {{ ev.source }}:{{ ev.event_type }}
                            </td>
                            <td class="py-2.5 pr-3 font-mono text-[12px] text-neutral-500 dark:text-neutral-400">
                                {{ [ev.ip_address, ev.country].filter(Boolean).join(" / ") || "-" }}
                            </td>
                            <td class="py-2.5 text-neutral-900 dark:text-neutral-100">
                                {{ ev.summary }}
                            </td>
                        </tr>
                    </tbody>
                </table>
            </div>
        </section>

        <!-- Known origins tab -->
        <section
            v-else-if="selectedTab === 'origins'"
            class="mt-6 rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div class="mb-4 flex items-baseline justify-between gap-2">
                <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                    Known owner &amp; OAuth origins
                </h2>
                <span class="text-[13px] text-neutral-500 dark:text-neutral-400">
                    Baseline: {{ monitor?.baseline_initialized ? "Initialized" : "Pending first Cron" }}
                </span>
            </div>

            <UEmpty
                v-if="knownOrigins.length === 0"
                variant="naked"
                description="No learned origins yet."
                :ui="{ root: 'py-10', description: 'text-[13px] text-neutral-500 dark:text-neutral-400' }"
            />

            <div v-else class="overflow-x-auto">
                <table class="w-full text-left text-[13px]">
                    <thead>
                        <tr class="border-b border-neutral-200 text-[12px] text-neutral-500 dark:border-neutral-800 dark:text-neutral-400">
                            <th class="pb-2 pr-3 font-medium">Kind</th>
                            <th class="pb-2 pr-3 font-medium">Value</th>
                            <th class="pb-2 pr-3 font-medium">Seen</th>
                            <th class="pb-2 pr-3 font-medium">Status</th>
                            <th class="pb-2 text-right font-medium">Action</th>
                        </tr>
                    </thead>
                    <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                        <tr v-for="origin in knownOrigins" :key="`${origin.kind}:${origin.value}`">
                            <td class="py-2.5 pr-3 font-mono text-[12px] text-neutral-600 dark:text-neutral-400">
                                {{ origin.kind }}
                            </td>
                            <td class="max-w-xs truncate py-2.5 pr-3 font-mono text-[12px] text-neutral-900 dark:text-neutral-100" :title="origin.value">
                                {{ origin.value }}
                            </td>
                            <td class="py-2.5 pr-3 whitespace-nowrap tabular-nums text-neutral-500 dark:text-neutral-400">
                                {{ origin.seen_count }}x · {{ formatRelativeTime(origin.last_seen_at, snapshotNowMs) }}
                            </td>
                            <td class="py-2.5 pr-3">
                                <UBadge :color="origin.trusted ? 'success' : 'neutral'" variant="subtle" size="xs">
                                    {{ origin.trusted ? "Trusted" : "Observed" }}
                                </UBadge>
                            </td>
                            <td class="py-2.5 text-right whitespace-nowrap">
                                <UButton
                                    color="neutral"
                                    variant="ghost"
                                    size="xs"
                                    :label="origin.trusted ? 'Untrust' : 'Trust'"
                                    :loading="busyOrigins.has(`${origin.kind}:${origin.value}`)"
                                    @click="mutateOrigin(origin, origin.trusted ? 'untrust' : 'trust')"
                                />
                                <UButton
                                    color="neutral"
                                    variant="ghost"
                                    size="xs"
                                    label="Remove"
                                    :loading="busyOrigins.has(`${origin.kind}:${origin.value}`)"
                                    @click="mutateOrigin(origin, 'delete')"
                                />
                            </td>
                        </tr>
                    </tbody>
                </table>
            </div>
        </section>

        <!-- Bot signals tab -->
        <section
            v-else
            class="mt-6 rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div class="mb-4 flex items-baseline justify-between gap-2">
                <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                    Go Bot &amp; Railway HTTP Runtime Signals
                </h2>
                <span class="font-mono text-[12px] text-neutral-500 dark:text-neutral-400">
                    {{
                        botSecurity?.boot_id
                            ? `boot ${botSecurity.boot_id.slice(0, 8)}`
                            : botTask.loading.value
                              ? "loading..."
                              : "unavailable"
                    }}
                </span>
            </div>

            <UAlert
                v-if="botSecurityError"
                color="warning"
                variant="subtle"
                :description="botSecurityError"
                class="mb-4"
            >
                <template #actions>
                    <UButton
                        color="neutral"
                        variant="outline"
                        size="xs"
                        icon="i-ph-arrows-clockwise"
                        label="Retry"
                        :loading="botTask.loading.value"
                        @click="loadBotSignals(true)"
                    />
                </template>
            </UAlert>

            <div v-if="botTask.loading.value && !botSecurity" class="space-y-3" aria-hidden="true">
                <USkeleton class="h-10 w-full rounded-lg" />
                <USkeleton class="h-44 w-full rounded-lg" />
            </div>

            <div v-else-if="botSecurity" class="grid grid-cols-1 gap-6 lg:grid-cols-2">
                <div class="overflow-x-auto">
                    <table class="w-full text-left text-[13px]">
                        <thead>
                            <tr class="border-b border-neutral-200 text-[12px] text-neutral-500 dark:border-neutral-800 dark:text-neutral-400">
                                <th class="pb-2 pr-3 font-medium">Counter (since boot)</th>
                                <th class="pb-2 text-right font-medium">Value</th>
                            </tr>
                        </thead>
                        <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                            <tr v-for="row in botCounterRows" :key="row.label">
                                <td class="py-2 pr-3 text-neutral-700 dark:text-neutral-300">
                                    {{ row.label }}
                                </td>
                                <td class="py-2 text-right font-mono tabular-nums text-neutral-950 dark:text-white">
                                    {{ row.value }}
                                </td>
                            </tr>
                        </tbody>
                    </table>
                </div>

                <div>
                    <h3 class="mb-2 text-[12px] font-medium text-neutral-500 dark:text-neutral-400">
                        Recent Go runtime events (ring buffer)
                    </h3>
                    <UEmpty
                        v-if="botSecurity.recent_events.length === 0"
                        variant="naked"
                        description="No security signals recorded since boot."
                        :ui="{ root: 'py-8', description: 'text-[13px] text-neutral-500 dark:text-neutral-400' }"
                    />
                    <ul v-else class="divide-y divide-neutral-100 text-[12px] dark:divide-neutral-900">
                        <li
                            v-for="(ev, idx) in recentBotEvents"
                            :key="`${ev.timestamp}-${idx}`"
                            class="py-2"
                        >
                            <div class="flex items-center justify-between gap-2">
                                <span class="font-mono font-medium text-neutral-900 dark:text-neutral-100">
                                    {{ ev.kind }}
                                </span>
                                <span class="tabular-nums text-neutral-500 dark:text-neutral-400">
                                    {{ formatRelativeTime(ev.timestamp, snapshotNowMs) }}
                                </span>
                            </div>
                            <p class="mt-0.5 truncate font-mono text-neutral-500 dark:text-neutral-400">
                                {{ [ev.target, ev.actor, ev.detail].filter(Boolean).join(" · ") }}
                            </p>
                        </li>
                    </ul>
                </div>
            </div>

            <div v-else class="flex flex-col items-center justify-center gap-3 py-10">
                <UEmpty
                    variant="naked"
                    description="Runtime bot signals are currently unavailable."
                    :ui="{
                        root: 'p-0',
                        description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
                    }"
                />
                <UButton
                    color="neutral"
                    variant="outline"
                    size="sm"
                    icon="i-ph-arrows-clockwise"
                    label="Retry"
                    :loading="botTask.loading.value"
                    class="bg-white dark:bg-neutral-950"
                    @click="loadBotSignals(true)"
                />
            </div>
        </section>
    </AdminPanel>
</template>
