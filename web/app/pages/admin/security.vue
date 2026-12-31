<script setup lang="ts">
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
import type {
    AdminBanListResponse,
    ModerationBanItem,
    ModerationBanTargetFilter,
} from "~~/shared/types/voicett";
import { formatNumber } from "~~/shared/utils/format";

import type { IncidentTriageUpdatePayload } from "~/components/admin/security/IncidentInspector.vue";
import type { InlineSwitchOption } from "~/components/InlineSwitch.vue";
import type { SegmentedOption } from "~/components/SegmentedControl.vue";
import { adminClientCache } from "~/utils/admin-cache";
import {
    ADMIN_CACHE_TTLS,
    ADMIN_DEDUP_KEYS,
    ADMIN_ENDPOINTS,
    readAdminResponseError,
} from "~/utils/admin-resources";

definePageMeta({
    auth: "user",
});

useHead({
    title: "Security - voicett",
});

type ViewTab = "incidents" | "events" | "origins" | "bot" | "bans";
type IncidentSeverityFilter = "all" | SecurityIncidentSeverity;
type EventSeverityFilter = "all" | "high_plus" | "medium_plus" | "info";
type OriginTrustFilter = "all" | "trusted" | "observed";

function parseTabQuery(raw: unknown): ViewTab | null {
    const val = Array.isArray(raw) ? raw[0] : raw;
    if (
        val === "incidents" ||
        val === "events" ||
        val === "origins" ||
        val === "bot" ||
        val === "bans"
    ) {
        return val;
    }
    return null;
}

function parseStatusQuery(raw: unknown): SecurityIncidentStatus | null {
    const val = Array.isArray(raw) ? raw[0] : raw;
    if (val === "open" || val === "resolved" || val === "dismissed") {
        return val;
    }
    return null;
}

const route = useRoute();
const router = useRouter();
const { user } = useUserSession();

const selectedTab = ref<ViewTab>(parseTabQuery(route.query.tab) ?? "incidents");
const selectedFilter = ref<SecurityIncidentStatus>(parseStatusQuery(route.query.status) ?? "open");
const incidentSeverityFilter = ref<IncidentSeverityFilter>("all");
const eventSeverityFilter = ref<EventSeverityFilter>("all");
const originTrustFilter = ref<OriginTrustFilter>("all");
const banTargetFilter = ref<ModerationBanTargetFilter>("all");
const includeExpiredBans = ref(false);
const selectedIncidentId = ref<number | null>(null);
const expandedQueryTargets = ref<Set<string>>(new Set());
const errorMessage = ref<string | null>(null);
const bannerNotice = ref<string | null>(null);
const busyIncidents = useBusySet<number>();
const busyOrigins = useBusySet<string>();
const busyBans = useBusySet<number>();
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

const incidentSeverityOptions: Array<{ label: string; value: IncidentSeverityFilter }> = [
    { label: "All severities", value: "all" },
    { label: "Critical", value: "critical" },
    { label: "High", value: "high" },
    { label: "Medium", value: "medium" },
    { label: "Low", value: "low" },
];

const eventSeverityOptions: Array<{ label: string; value: EventSeverityFilter }> = [
    { label: "All severities", value: "all" },
    { label: "Critical & High", value: "high_plus" },
    { label: "Medium+", value: "medium_plus" },
    { label: "Info only", value: "info" },
];

const originTrustOptions: readonly SegmentedOption<OriginTrustFilter>[] = [
    { value: "all", label: "All" },
    { value: "trusted", label: "Trusted" },
    { value: "observed", label: "Observed" },
];

const banTargetFilterOptions: Array<{ label: string; value: ModerationBanTargetFilter }> = [
    { label: "All targets", value: "all" },
    { label: "Discord users", value: "discord_user" },
    { label: "Discord guilds", value: "discord_guild" },
    { label: "Live TTS accounts", value: "stream_account" },
    { label: "Livestream channels", value: "stream_source" },
    { label: "Livestream viewers", value: "stream_viewer" },
];

const reqFetch = useRequestFetch();
const { handleAuthFailure, handleFetchError } = useAdminAuth();

const { data: initialSnapshot, pending: initialPending } =
    await useAsyncData<AdminSecuritySnapshot | null>(
        "admin-security-open",
        () =>
            adminClientCache.isSecurityFresh("open", ADMIN_CACHE_TTLS.security)
                ? Promise.resolve(adminClientCache.getSecurity("open"))
                : adminClientCache
                      .dedup(ADMIN_DEDUP_KEYS.security("open"), () =>
                          reqFetch<AdminSecuritySnapshot>("/api/admin/security", {
                              query: {
                                  status: "open",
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
    initialSnapshot.value ?? adminClientCache.getSecurity("open"),
);
const botSecurityState = shallowRef<GoAdminSecurityResponse | null>(
    snapshot.value?.bot_security ?? null,
);
const botSecurityError = ref<string | null>(snapshot.value?.bot_security_error ?? null);

function mergeBotSecurityState(
    base: AdminSecuritySnapshot,
    preserveIfEmpty: boolean,
): AdminSecuritySnapshot {
    if (preserveIfEmpty && !botSecurityState.value && !botSecurityError.value) {
        return base;
    }
    const { bot_security_error: _prevErr, ...rest } = base;
    return {
        ...rest,
        bot_security: botSecurityState.value,
        ...(botSecurityError.value ? { bot_security_error: botSecurityError.value } : {}),
    };
}

function applyInitialSecuritySnapshot(next: AdminSecuritySnapshot | null | undefined): void {
    if (!next || stateRevision > 0) {
        return;
    }
    syncSecurityIncidentCounts(next.counts);
    if (selectedFilter.value === "open") {
        snapshot.value = mergeBotSecurityState(next, true);
    }
    seedClientCache(
        next,
        () => adminClientCache.isSecurityFresh("open", ADMIN_CACHE_TTLS.security),
        (v) => adminClientCache.setSecurity("open", v),
    );
}

applyInitialSecuritySnapshot(initialSnapshot.value);
watch(initialSnapshot, (next) => {
    applyInitialSecuritySnapshot(next);
});

const loadTask = useAbortableTask();
const botTask = useAbortableTask();
const bansTask = useAbortableTask();
const bansData = shallowRef<AdminBanListResponse | null>(null);
const bansError = ref<string | null>(null);

async function loadSecurity(filter: SecurityIncidentStatus, force = false): Promise<void> {
    stateRevision++;
    selectedFilter.value = filter;
    errorMessage.value = null;

    const cached = adminClientCache.getSecurity(filter);
    if (!force && cached && adminClientCache.isSecurityFresh(filter, ADMIN_CACHE_TTLS.security)) {
        snapshot.value = cached;
        loadTask.abort();
        return;
    }

    await loadTask.run(async ({ signal, isCurrent }) => {
        try {
            const res = await fetch(ADMIN_ENDPOINTS.security(filter, force), { signal });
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
            const merged = mergeBotSecurityState(next, !force);
            snapshot.value = merged;
            adminClientCache.setSecurity(filter, merged);
            if (force) {
                adminClientCache.clearSecurityExcept(filter);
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
                const updated = mergeBotSecurityState(snapshot.value, false);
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

async function loadBans(force = false): Promise<void> {
    bansError.value = null;
    await bansTask.run(async ({ signal, isCurrent }) => {
        try {
            const params = new URLSearchParams({
                target_type: banTargetFilter.value,
                include_expired: includeExpiredBans.value ? "1" : "0",
            });
            if (force) {
                params.set("refresh", "1");
            }
            const res = await fetch(`/api/admin/bans?${params.toString()}`, { signal });
            if (handleAuthFailure(res) || !isCurrent()) {
                return;
            }
            if (!res.ok) {
                bansError.value = "Unable to load moderation bans. Try again shortly.";
                return;
            }
            const next = (await res.json()) as AdminBanListResponse;
            if (!isCurrent()) {
                return;
            }
            bansData.value = next;
        } catch {
            if (isCurrent()) {
                bansError.value = "Unable to load moderation bans. Check your connection.";
            }
        }
    });
}

async function handleRemoveBan(item: ModerationBanItem): Promise<void> {
    await busyBans.run(item.id, async () => {
        errorMessage.value = null;
        bannerNotice.value = null;
        try {
            const res = await fetch(`/api/admin/bans/${item.id}`, {
                method: "DELETE",
            });
            if (handleAuthFailure(res)) {
                return;
            }
            if (!res.ok) {
                errorMessage.value = await readAdminResponseError(
                    res,
                    "Failed to remove moderation ban.",
                );
                return;
            }
            bannerNotice.value = `Removed ban for ${item.subject_key}.`;
            if (bansData.value) {
                const nextItems = bansData.value.items.filter((entry) => entry.id !== item.id);
                bansData.value = {
                    ...bansData.value,
                    total: Math.max(0, bansData.value.total - 1),
                    items: nextItems,
                };
            }
            await loadBans(true);
        } catch {
            errorMessage.value = "Failed to remove moderation ban.";
        }
    });
}

async function handleRefresh(): Promise<void> {
    if (selectedTab.value === "bot") {
        await Promise.all([loadSecurity(selectedFilter.value, true), loadBotSignals(true)]);
        return;
    }
    if (selectedTab.value === "bans") {
        await Promise.all([loadSecurity(selectedFilter.value, true), loadBans(true)]);
        return;
    }
    // Invalidate cached bot telemetry when refreshing from another tab so stale
    // signals/errors are never carried forward into the new cache entry.
    botTask.abort();
    botSecurityState.value = null;
    botSecurityError.value = null;
    await loadSecurity(selectedFilter.value, true);
}

function matchesIncidentFilter(
    filter: SecurityIncidentStatusFilter,
    status: SecurityIncidentItem["status"],
): boolean {
    if (filter === "all") {
        return true;
    }
    if (filter === "closed") {
        return status === "resolved" || status === "dismissed";
    }
    return status === filter;
}

async function handleUpdateIncident(payload: IncidentTriageUpdatePayload): Promise<void> {
    await busyIncidents.run(payload.id, async () => {
        errorMessage.value = null;
        bannerNotice.value = null;

        try {
            const res = await fetch("/api/admin/security/incidents", {
                method: "PATCH",
                headers: { "Content-Type": "application/json" },
                body: JSON.stringify(payload),
            });
            if (handleAuthFailure(res)) {
                return;
            }
            if (!res.ok) {
                errorMessage.value = await readAdminResponseError(
                    res,
                    "Failed to update security incident.",
                );
                return;
            }
            const updated = (await res.json()) as AdminSecurityIncidentUpdateResponse;
            stateRevision++;
            syncSecurityIncidentCounts(updated.counts);
            const cur = snapshot.value;
            const filter = selectedFilter.value;
            if (cur && cur.status_filter === filter) {
                const matches = matchesIncidentFilter(filter, updated.incident.status);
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
                if (!matches) {
                    const nextFirst = nextIncidents[0];
                    selectedIncidentId.value = nextFirst ? nextFirst.id : null;
                }
            } else {
                adminClientCache.clearSecurityExcept();
                await loadSecurity(filter, true);
            }
        } catch {
            errorMessage.value = "Failed to update security incident.";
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
            errorMessage.value = await readAdminResponseError(res, "Failed to send test webhook.");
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

function selectIncident(item: SecurityIncidentItem): void {
    selectedIncidentId.value = item.id;
    if (parseIncidentQueryId(route.query.incident) !== item.id) {
        void router.replace({ query: { ...route.query, incident: String(item.id) } });
    }
}

const {
    open: banModalOpen,
    targetType: banTargetType,
    subjectKey: banSubjectKey,
    scope: banScope,
    submitting: banSubmitting,
    error: banError,
    openBanModal,
    submitBan,
} = useAdminBanAction({
    onCreated(res) {
        const suffix =
            res.disconnected_sessions > 0
                ? ` Disconnected ${res.disconnected_sessions} active session(s).`
                : "";
        bannerNotice.value = `Banned ${res.item.subject_key} (${res.item.scope}).${suffix}`;
        if (selectedTab.value === "bans" || bansData.value !== null) {
            void loadBans(true);
        }
    },
});

onMounted(() => {
    const queryId = parseIncidentQueryId(route.query.incident);
    if (queryId !== null) {
        selectedIncidentId.value = queryId;
    }
    if (
        !initialPending.value &&
        (!snapshot.value ||
            !adminClientCache.isSecurityFresh(selectedFilter.value, ADMIN_CACHE_TTLS.security))
    ) {
        void loadSecurity(selectedFilter.value, false);
    }
    if (selectedTab.value === "bot" && botSecurityState.value === null) {
        void loadBotSignals(false);
    }
    if (selectedTab.value === "bans" && bansData.value === null) {
        void loadBans(false);
    }
});

watch(
    () => route.query.tab,
    (raw) => {
        const next = parseTabQuery(raw);
        if (next) {
            selectedTab.value = next;
        }
    },
);

watch(
    () => route.query.status,
    (raw) => {
        const next = parseStatusQuery(raw);
        if (next && next !== selectedFilter.value) {
            void loadSecurity(next, false);
        }
    },
);

watch(selectedTab, (tab) => {
    if (tab === "bot" && (botSecurityState.value === null || botSecurityError.value !== null)) {
        void loadBotSignals(false);
    }
    if (tab === "bans" && (bansData.value === null || bansError.value !== null)) {
        void loadBans(false);
    }
});

watch([banTargetFilter, includeExpiredBans], () => {
    if (selectedTab.value === "bans") {
        void loadBans(true);
    }
});

const counts = computed(() => snapshot.value?.counts);
const monitor = computed(() => snapshot.value?.monitor);
const incidents = computed(() => snapshot.value?.incidents ?? []);
const assignableOwners = computed(() => snapshot.value?.assignable_owners ?? []);
const currentOwnerId = computed(() => user.value?.id ?? null);
const recentEvents = computed(() => snapshot.value?.recent_events ?? []);
const knownOrigins = computed(() => snapshot.value?.known_origins ?? []);

const filteredIncidents = computed(() => {
    const sev = incidentSeverityFilter.value;
    if (sev === "all") {
        return incidents.value;
    }
    return incidents.value.filter((item) => item.severity === sev);
});

const incidentStatusOptions = computed<readonly InlineSwitchOption<SecurityIncidentStatus>[]>(
    () => [
        {
            value: "open",
            label: "Open",
            count: counts.value ? formatNumber(counts.value.open_total) : null,
        },
        {
            value: "resolved",
            label: "Resolved",
            count: counts.value ? formatNumber(counts.value.resolved_total) : null,
        },
        {
            value: "dismissed",
            label: "Dismissed",
            count: counts.value ? formatNumber(counts.value.dismissed_total) : null,
        },
    ],
);

const filteredEvents = computed(() => {
    const f = eventSeverityFilter.value;
    if (f === "all") {
        return recentEvents.value;
    }
    if (f === "high_plus") {
        return recentEvents.value.filter(
            (ev) => ev.severity === "critical" || ev.severity === "high",
        );
    }
    if (f === "medium_plus") {
        return recentEvents.value.filter(
            (ev) =>
                ev.severity === "critical" || ev.severity === "high" || ev.severity === "medium",
        );
    }
    return recentEvents.value.filter((ev) => ev.severity === "info");
});

const filteredOrigins = computed(() => {
    const f = originTrustFilter.value;
    if (f === "trusted") {
        return knownOrigins.value.filter((o) => o.trusted);
    }
    if (f === "observed") {
        return knownOrigins.value.filter((o) => !o.trusted);
    }
    return knownOrigins.value;
});

const pending = computed(
    () =>
        snapshot.value === null &&
        !errorMessage.value &&
        (initialPending.value || loadTask.loading.value || import.meta.server),
);

const selectedIncident = computed<SecurityIncidentItem | null>(() => {
    if (filteredIncidents.value.length === 0) {
        return null;
    }
    if (selectedIncidentId.value !== null) {
        const matched = filteredIncidents.value.find(
            (entry) => entry.id === selectedIncidentId.value,
        );
        if (matched) {
            return matched;
        }
    }
    return filteredIncidents.value[0] ?? null;
});

watch(
    [() => route.query.incident, filteredIncidents, snapshot],
    ([rawQueryId, list, snap]) => {
        const queryId = parseIncidentQueryId(rawQueryId);
        if (queryId !== null) {
            const matched = list.find((entry) => entry.id === queryId);
            if (matched) {
                selectedIncidentId.value = matched.id;
                return;
            }
            if (import.meta.client && snap) {
                const probeOrder: readonly SecurityIncidentStatus[] = [
                    "open",
                    "resolved",
                    "dismissed",
                ];
                const nextStatus = probeOrder.find(
                    (st) =>
                        st !== selectedFilter.value &&
                        !expandedQueryTargets.value.has(`${queryId}:${st}`),
                );
                if (nextStatus) {
                    expandedQueryTargets.value.add(`${queryId}:${selectedFilter.value}`);
                    expandedQueryTargets.value.add(`${queryId}:${nextStatus}`);
                    selectedTab.value = "incidents";
                    incidentSeverityFilter.value = "all";
                    void loadSecurity(nextStatus, false);
                    return;
                }
            }
        }
        if (list.length > 0 && !list.some((entry) => entry.id === selectedIncidentId.value)) {
            selectedIncidentId.value = list[0]!.id;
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
        count: counts.value ? formatNumber(counts.value.open_total) : "-",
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
        count: snapshot.value ? formatNumber(filteredEvents.value.length) : "-",
    },
    {
        id: "origins",
        label: "Origins",
        count: snapshot.value ? formatNumber(filteredOrigins.value.length) : "-",
    },
    {
        id: "bot",
        label: "Bot signals",
        count: botSecurityState.value
            ? formatNumber(botSecurityState.value.recent_events.length)
            : "-",
    },
    {
        id: "bans",
        label: "Bans",
        count: bansData.value ? formatNumber(bansData.value.items.length) : "-",
    },
]);
</script>

<template>
    <AdminPanel
        id="security"
        title="Security"
        :loading="
            initialPending ||
            loadTask.loading.value ||
            botTask.loading.value ||
            bansTask.loading.value
        "
        :last-updated="snapshot?.timestamp"
        :flush="true"
        @refresh="handleRefresh"
    >
        <template #controls>
            <UButton
                to="/admin/settings?tab=security"
                color="neutral"
                variant="ghost"
                size="sm"
                icon="i-ph-sliders-horizontal"
                aria-label="Alert settings"
                class="touch-target max-sm:size-8 max-sm:justify-center max-sm:px-0"
            >
                <span class="hidden sm:inline">Alert settings</span>
            </UButton>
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

        <AdminFlushBanner v-if="errorMessage" tone="error" :description="errorMessage" />

        <AdminFlushBanner v-if="bannerNotice" tone="success" :description="bannerNotice" />

        <AdminTabbedCard
            v-model="selectedTab"
            :tabs="workspaceTabs"
            label="Security views"
            id-prefix="sec"
            :flush="true"
            body-class="p-0"
            min-height-class="min-h-0"
        >
            <template #controls>
                <div v-if="selectedTab === 'incidents'" class="flex flex-wrap items-center gap-3.5">
                    <InlineSwitch
                        :model-value="selectedFilter"
                        :options="incidentStatusOptions"
                        label="Filter incident status"
                        @update:model-value="loadSecurity($event, false)"
                    />
                    <USelect
                        v-model="incidentSeverityFilter"
                        :items="incidentSeverityOptions"
                        value-key="value"
                        label-key="label"
                        color="neutral"
                        variant="outline"
                        size="xs"
                        aria-label="Filter incident severity"
                        class="w-34"
                    />
                </div>
                <USelect
                    v-else-if="selectedTab === 'events'"
                    v-model="eventSeverityFilter"
                    :items="eventSeverityOptions"
                    value-key="value"
                    label-key="label"
                    color="neutral"
                    variant="outline"
                    size="sm"
                    aria-label="Filter event severity"
                    class="w-36"
                />
                <template v-else-if="selectedTab === 'origins'">
                    <span
                        class="hidden font-mono text-[12px]/4 text-neutral-500 @xl:inline dark:text-neutral-400"
                    >
                        Baseline:
                        {{ monitor?.baseline_initialized ? "Initialized" : "Pending" }}
                    </span>
                    <SegmentedControl
                        v-model="originTrustFilter"
                        :options="originTrustOptions"
                        label="Filter origin status"
                    />
                </template>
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
                <template v-else-if="selectedTab === 'bans'">
                    <USelect
                        v-model="banTargetFilter"
                        :items="banTargetFilterOptions"
                        value-key="value"
                        label-key="label"
                        color="neutral"
                        variant="outline"
                        size="sm"
                        aria-label="Filter ban target type"
                        class="w-40"
                    />
                    <UCheckbox v-model="includeExpiredBans" label="Expired" size="sm" />
                    <UButton
                        color="neutral"
                        variant="outline"
                        size="sm"
                        icon="i-ph-prohibit"
                        label="Add ban"
                        @click="openBanModal()"
                    />
                </template>
            </template>

            <AdminSecurityIncidentsTab
                v-if="selectedTab === 'incidents'"
                :incidents="filteredIncidents"
                :selected-incident="selectedIncident"
                :deep-linked-id="parseIncidentQueryId(route.query.incident)"
                :assignable-owners="assignableOwners"
                :current-owner-id="currentOwnerId"
                :busy-ids="busyIncidents.busy.value"
                :pending="pending"
                :time-zone="timeZone"
                :snapshot-now-ms="snapshotNowMs"
                @select="selectIncident"
                @update="handleUpdateIncident"
            />

            <AdminSecurityEventsTab
                v-else-if="selectedTab === 'events'"
                :events="filteredEvents"
                :time-zone="timeZone"
                :time-zone-label="timeZoneLabel"
                :empty-description="
                    eventSeverityFilter === 'all'
                        ? 'No recorded security events yet.'
                        : 'No security events match this severity filter.'
                "
            />

            <AdminSecurityOriginsTab
                v-else-if="selectedTab === 'origins'"
                :origins="filteredOrigins"
                :busy-keys="busyOrigins.busy.value"
                :snapshot-now-ms="snapshotNowMs"
                :empty-description="
                    originTrustFilter === 'all'
                        ? 'No learned origins yet.'
                        : 'No origins match this status filter.'
                "
                @mutate-origin="mutateOrigin"
            />

            <AdminSecurityBotSignalsTab
                v-else-if="selectedTab === 'bot'"
                :bot-security="botSecurityState"
                :bot-security-error="botSecurityError"
                :loading="botTask.loading.value"
                :snapshot-now-ms="snapshotNowMs"
                @retry="loadBotSignals(true)"
                @ban-subject="
                    openBanModal({
                        targetType: $event.targetType,
                        subjectKey: $event.subjectKey,
                        scope: 'all',
                    })
                "
            />

            <div v-else class="flex flex-1 flex-col">
                <AdminFlushBanner
                    v-if="bansError"
                    tone="warning"
                    role="alert"
                    :description="bansError"
                >
                    <template #actions>
                        <UButton
                            color="neutral"
                            variant="outline"
                            size="xs"
                            icon="i-ph-arrows-clockwise"
                            label="Retry"
                            :loading="bansTask.loading.value"
                            @click="loadBans(true)"
                        />
                    </template>
                </AdminFlushBanner>

                <AdminSecurityBansTab
                    :bans="bansData?.items ?? []"
                    :loading="bansTask.loading.value"
                    :busy-ids="busyBans.busy.value"
                    :time-zone="timeZone"
                    :snapshot-now-ms="snapshotNowMs"
                    @add="openBanModal()"
                    @remove="handleRemoveBan"
                />
            </div>
        </AdminTabbedCard>

        <AdminSecurityBanModal
            v-model:open="banModalOpen"
            v-model:error="banError"
            :preset-target-type="banTargetType"
            :preset-subject-key="banSubjectKey"
            :preset-scope="banScope"
            :submitting="banSubmitting"
            @submit="submitBan($event)"
        />
    </AdminPanel>
</template>
