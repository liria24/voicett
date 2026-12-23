<script setup lang="ts">
import type { PublicUptimeResponse, UptimeWindow } from "~~/shared/types/voicett";
import {
    formatCalendarDayUtc,
    formatClockTime,
    formatDurationMinutes,
} from "~~/shared/utils/format";

definePageMeta({
    auth: false,
});

useHead({
    title: "Status - voicett",
    meta: [
        {
            name: "description",
            content: "Live availability and uptime history for the voicett Discord TTS bot.",
        },
        { name: "robots", content: "index, follow" },
    ],
});

const CLIENT_CACHE_TTL_MS = 30_000;

interface CachedWindowEntry {
    data: PublicUptimeResponse;
    storedAt: number;
}

const selectedWindow = ref<UptimeWindow>("72h");
const errorMessage = ref<string | null>(null);
const mounted = ref(false);
const windowCache = new Map<UptimeWindow, CachedWindowEntry>();

const { data: initialData } = await useFetch<PublicUptimeResponse>("/api/public/uptime", {
    query: { window: "72h" },
    key: "public-uptime-72h",
});

const currentData = ref<PublicUptimeResponse | null>(initialData.value ?? null);
if (initialData.value && import.meta.client) {
    windowCache.set("72h", { data: initialData.value, storedAt: Date.now() });
}

const fetchTask = useAbortableTask();

onMounted(() => {
    mounted.value = true;
    if (currentData.value && !windowCache.has("72h")) {
        windowCache.set("72h", { data: currentData.value, storedAt: Date.now() });
    }
});

async function loadWindow(nextWindow: UptimeWindow, force = false): Promise<void> {
    selectedWindow.value = nextWindow;
    errorMessage.value = null;

    const cached = windowCache.get(nextWindow);
    if (cached) {
        currentData.value = cached.data;
        if (!force && Date.now() - cached.storedAt < CLIENT_CACHE_TTL_MS) {
            fetchTask.abort();
            return;
        }
    }

    await fetchTask.run(async ({ signal, isCurrent }) => {
        try {
            const res = await fetch(`/api/public/uptime?window=${nextWindow}`, { signal });
            if (!isCurrent()) {
                return;
            }
            if (!res.ok) {
                errorMessage.value = "Unable to refresh status right now.";
                return;
            }
            const json = (await res.json()) as PublicUptimeResponse;
            if (!isCurrent()) {
                return;
            }
            windowCache.set(nextWindow, { data: json, storedAt: Date.now() });
            if (selectedWindow.value === nextWindow) {
                currentData.value = json;
            }
        } catch {
            if (isCurrent()) {
                errorMessage.value = "Unable to refresh status right now.";
            }
        }
    });
}

const statusMeta = computed(() => {
    switch (currentData.value?.status) {
        case "operational":
            return {
                heading: "All systems operational",
                dotClass: "bg-emerald-500",
                detail: "Discord voice & slash commands are running normally.",
            };
        case "degraded":
            return {
                heading: "Degraded performance",
                dotClass: "bg-amber-500",
                detail: "Some Discord connections may experience intermittent issues.",
            };
        case "outage":
            return {
                heading: "Service outage",
                dotClass: "bg-rose-500",
                detail: "The bot is currently unreachable.",
            };
        default:
            return {
                heading: "Checking status",
                dotClass: "bg-neutral-400 dark:bg-neutral-600",
                detail: "Loading service availability.",
            };
    }
});

const uptime = computed(() => currentData.value?.uptime ?? null);

const windowLabel = computed(() => {
    if (selectedWindow.value === "30d") {
        return "Past 30 days";
    }
    if (selectedWindow.value === "90d") {
        return "Past 90 days";
    }
    return "Past 72 hours";
});

const availabilityValue = computed(() => {
    if (!uptime.value || !uptime.value.has_data) {
        return "-";
    }
    return `${uptime.value.overall_pct.toFixed(2)}%`;
});

const downtimeValue = computed(() => {
    if (!uptime.value || !uptime.value.has_data) {
        return "-";
    }
    if (uptime.value.total_downtime_minutes <= 0) {
        return "0m";
    }
    return formatDurationMinutes(uptime.value.total_downtime_minutes);
});

const trackedSinceValue = computed(() => {
    const raw = uptime.value?.tracked_since;
    if (!raw) {
        return "-";
    }
    return formatCalendarDayUtc(raw.slice(0, 10));
});

const checkedTimeLabel = computed(() => {
    if (!mounted.value || !currentData.value?.checked_at) {
        return "";
    }
    return formatClockTime(currentData.value.checked_at);
});
</script>

<template>
    <main class="min-h-dvh bg-neutral-50 text-neutral-950 dark:bg-black dark:text-neutral-50">
        <header
            class="border-b border-neutral-200 bg-white/90 backdrop-blur-md dark:border-neutral-800 dark:bg-black/90"
        >
            <div
                class="mx-auto flex h-14 max-w-4xl items-center justify-between gap-4 px-4 sm:px-6"
            >
                <div class="flex items-center gap-2.5">
                    <BrandIcon size="sm" />
                    <span
                        class="text-[15px] font-semibold tracking-[-0.025em] text-neutral-950 dark:text-white"
                    >
                        voicett
                    </span>
                    <span class="text-[13px] text-neutral-500 dark:text-neutral-400">Status</span>
                </div>

                <UButton
                    to="/invite"
                    external
                    color="neutral"
                    variant="ghost"
                    size="sm"
                    trailing-icon="i-ph-arrow-up-right"
                    label="Invite bot"
                    class="text-neutral-600 hover:text-neutral-950 dark:text-neutral-400 dark:hover:text-white"
                />
            </div>
        </header>

        <div class="mx-auto max-w-4xl px-4 py-8 sm:px-6 sm:py-10">
            <section
                class="flex flex-wrap items-center justify-between gap-4 rounded-xl border border-neutral-200 bg-white p-5 sm:p-6 dark:border-neutral-800 dark:bg-neutral-950"
            >
                <div class="min-w-0">
                    <div class="flex items-center gap-2.5">
                        <span
                            class="h-2.5 w-2.5 shrink-0 rounded-full"
                            :class="statusMeta.dotClass"
                        />
                        <h1
                            class="text-[19px] font-semibold tracking-[-0.025em] text-neutral-950 sm:text-[21px] dark:text-white"
                        >
                            {{ statusMeta.heading }}
                        </h1>
                    </div>
                    <p class="mt-1.5 text-[14px] text-neutral-500 dark:text-neutral-400">
                        {{ statusMeta.detail }}
                    </p>
                </div>

                <div class="flex items-center gap-2">
                    <span
                        v-if="checkedTimeLabel"
                        class="text-[13px] text-neutral-500 tabular-nums dark:text-neutral-400"
                    >
                        {{ checkedTimeLabel }}
                    </span>
                    <UTooltip text="Refresh status">
                        <UButton
                            icon="i-ph-arrows-clockwise"
                            color="neutral"
                            variant="outline"
                            size="sm"
                            square
                            aria-label="Refresh status"
                            :disabled="fetchTask.loading.value"
                            class="bg-white dark:bg-neutral-950"
                            :ui="{ leadingIcon: fetchTask.loading.value ? 'animate-spin' : '' }"
                            @click="loadWindow(selectedWindow, true)"
                        />
                    </UTooltip>
                </div>
            </section>

            <UAlert
                v-if="errorMessage"
                color="error"
                variant="subtle"
                :description="errorMessage"
                class="mt-4"
            />

            <UAlert
                v-else-if="currentData?.stale"
                color="warning"
                variant="subtle"
                description="Showing cached uptime history while the bot is unreachable."
                class="mt-4"
            />

            <div class="mt-6">
                <UptimeStrip
                    :uptime="uptime"
                    :window="selectedWindow"
                    :loading="fetchTask.loading.value && !uptime"
                    @update:window="loadWindow($event)"
                />
            </div>

            <div class="mt-6">
                <StatGrid :cols="3">
                    <StatCard
                        label="Availability"
                        :value="availabilityValue"
                        :detail="windowLabel"
                    />
                    <StatCard
                        label="Downtime"
                        :value="downtimeValue"
                        :detail="
                            uptime?.has_data && uptime.total_downtime_minutes <= 0
                                ? 'No incidents recorded'
                                : windowLabel
                        "
                    />
                    <StatCard
                        label="Tracked since"
                        :value="trackedSinceValue"
                        detail="UTC heartbeat monitor"
                    />
                </StatGrid>
            </div>

            <footer
                class="mt-8 flex flex-wrap items-center justify-between gap-2 text-[13px] text-neutral-500 dark:text-neutral-400"
            >
                <span>Updated every minute</span>
                <span>voicett</span>
            </footer>
        </div>
    </main>
</template>
