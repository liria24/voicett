<script setup lang="ts">
import { t } from "vite-hub/i18n";
import type { PublicUptimeResponse, UptimeWindow } from "~~/shared/types/voicett";

definePageMeta({
    auth: false,
});

const { locale } = useLocale();

useHead({
    title: () => t`Status - voicett`,
    htmlAttrs: {
        lang: () => locale.value,
    },
    meta: [
        {
            name: "description",
            content: () =>
                t`Live availability and uptime history for the voicett Discord text-to-speech bot.`,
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
const windowCache = new Map<UptimeWindow, CachedWindowEntry>();

const { data: initialData } = await useFetch<PublicUptimeResponse>("/api/public/uptime", {
    query: { window: "72h" },
    key: "public-uptime-72h",
});

if (import.meta.server) {
    const cacheControl = useResponseHeader("Cache-Control");
    const cdnCacheControl = useResponseHeader("CDN-Cache-Control");
    const vary = useResponseHeader("Vary");
    vary.value = "Accept-Language, Cookie";
    if (!initialData.value) {
        cacheControl.value = "no-store";
        cdnCacheControl.value = "no-store";
    } else if (initialData.value.status === "outage") {
        cacheControl.value = "public, max-age=15, s-maxage=15, stale-while-revalidate=60";
        cdnCacheControl.value = "public, max-age=15, stale-while-revalidate=60";
    } else {
        cacheControl.value = "public, max-age=30, s-maxage=60, stale-while-revalidate=300";
        cdnCacheControl.value = "public, max-age=60, stale-while-revalidate=300";
    }
}

const currentData = ref<PublicUptimeResponse | null>(initialData.value ?? null);
if (initialData.value && import.meta.client) {
    windowCache.set("72h", { data: initialData.value, storedAt: Date.now() });
}

const fetchTask = useAbortableTask();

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
                errorMessage.value = t`Unable to refresh status right now.`;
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
                errorMessage.value = t`Unable to refresh status right now.`;
            }
        }
    });
}

const statusMeta = computed(() => {
    switch (currentData.value?.status) {
        case "operational":
            return {
                heading: t`All systems operational`,
                dotClass: "bg-emerald-500 dark:bg-emerald-400",
                ringClass: "bg-emerald-500/45 dark:bg-emerald-400/40",
                detail: t`Discord voice reading and slash commands are running normally.`,
                animate: true,
            };
        case "degraded":
            return {
                heading: t`Degraded performance`,
                dotClass: "bg-amber-500 dark:bg-amber-400",
                ringClass: "bg-amber-500/45 dark:bg-amber-400/40",
                detail: t`Some Discord voice channels may experience intermittent interruptions.`,
                animate: false,
            };
        case "outage":
            return {
                heading: t`Service outage`,
                dotClass: "bg-rose-500 dark:bg-rose-400",
                ringClass: "bg-rose-500/45 dark:bg-rose-400/40",
                detail: t`The bot is currently unreachable. Service recovery is underway.`,
                animate: false,
            };
        default:
            return {
                heading: t`Checking status`,
                dotClass: "bg-(--pub-ink-muted)",
                ringClass: "bg-(--pub-ink-muted)/30",
                detail: t`Loading current service availability.`,
                animate: false,
            };
    }
});

const uptime = computed(() => currentData.value?.uptime ?? null);

const windowLabel = computed(() => {
    if (selectedWindow.value === "30d") {
        return t`Past 30 days`;
    }
    if (selectedWindow.value === "90d") {
        return t`Past 90 days`;
    }
    return t`Past 72 hours`;
});

const availabilityValue = computed(() => {
    if (!uptime.value || !uptime.value.has_data) {
        return "-";
    }
    return `${uptime.value.overall_pct.toFixed(2)}%`;
});

function formatDowntime(totalMinutes: number): string {
    const rounded = Math.max(0, Math.round(totalMinutes));
    const hours = Math.floor(rounded / 60);
    const mins = rounded % 60;
    if (hours === 0) {
        return t`${mins}m`;
    }
    if (mins === 0) {
        return t`${hours}h`;
    }
    return t`${hours}h ${mins}m`;
}

const downtimeValue = computed(() => {
    if (!uptime.value || !uptime.value.has_data) {
        return "-";
    }
    return formatDowntime(uptime.value.total_downtime_minutes);
});

const downtimeDetail = computed(() => {
    if (uptime.value?.has_data && uptime.value.total_downtime_minutes <= 0) {
        return t`No incidents recorded`;
    }
    return windowLabel.value;
});

const trackedSinceValue = computed(() => {
    const raw = uptime.value?.tracked_since;
    if (!raw) {
        return "-";
    }
    const parsed = new Date(`${raw.slice(0, 10)}T00:00:00Z`);
    if (Number.isNaN(parsed.getTime())) {
        return raw.slice(0, 10);
    }
    return new Intl.DateTimeFormat(locale.value, {
        year: "numeric",
        month: "short",
        day: "numeric",
        timeZone: "UTC",
    }).format(parsed);
});
</script>

<template>
    <div class="voicett-public flex min-h-dvh flex-col">
        <PublicStatusHeader />

        <main class="mx-auto w-full max-w-4xl flex-1 px-4 py-8 sm:px-6 sm:py-12">
            <section
                class="flex flex-wrap items-start justify-between gap-6 pb-8 border-b border-(--pub-divider)"
            >
                <div class="min-w-0 max-w-xl">
                    <div class="flex items-center gap-3.5">
                        <span
                            class="relative inline-flex h-3.5 w-3.5 shrink-0 items-center justify-center"
                            aria-hidden="true"
                        >
                            <span
                                v-if="statusMeta.animate"
                                class="voicett-status-ping absolute inset-0 rounded-full"
                                :class="statusMeta.ringClass"
                            />
                            <span
                                class="relative h-3 w-3 rounded-full"
                                :class="statusMeta.dotClass"
                            />
                        </span>
                        <h1
                            class="text-[26px] font-semibold leading-tight tracking-[-0.03em] text-(--pub-ink) sm:text-[32px]"
                        >
                            {{ statusMeta.heading }}
                        </h1>
                    </div>
                    <p class="mt-2.5 text-[15px] leading-relaxed text-(--pub-ink-muted)">
                        {{ statusMeta.detail }}
                    </p>
                </div>

                <button
                    type="button"
                    :disabled="fetchTask.loading.value"
                    class="inline-flex h-9 shrink-0 cursor-pointer items-center gap-2 rounded-lg border border-(--pub-border) bg-(--pub-surface) px-3.5 text-[14px] font-medium text-(--pub-ink) shadow-xs transition-colors duration-150 hover:bg-(--pub-surface-subtle) disabled:cursor-not-allowed disabled:opacity-60 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                    @click="loadWindow(selectedWindow, true)"
                >
                    <UIcon
                        name="i-ph-arrows-clockwise"
                        class="h-4 w-4 shrink-0 text-(--pub-ink-muted)"
                        :class="fetchTask.loading.value ? 'animate-spin' : ''"
                        aria-hidden="true"
                    />
                    <span>{{ t`Refresh` }}</span>
                </button>
            </section>

            <UAlert
                v-if="errorMessage"
                color="error"
                variant="subtle"
                :description="errorMessage"
                class="mt-6"
            />

            <UAlert
                v-else-if="currentData?.stale"
                color="warning"
                variant="subtle"
                :description="t`Status monitor sync is delayed. Showing latest recorded history.`"
                class="mt-6"
            />

            <div class="mt-8">
                <PublicUptimeTimeline
                    :uptime="uptime"
                    :window="selectedWindow"
                    :locale="locale"
                    :loading="fetchTask.loading.value && !uptime"
                    @update:window="loadWindow($event)"
                />
            </div>

            <section
                :aria-label="t`Availability summary`"
                class="mt-8 grid grid-cols-1 divide-y divide-(--pub-divider) rounded-2xl border border-(--pub-border) bg-(--pub-surface) shadow-xs sm:grid-cols-3 sm:divide-x sm:divide-y-0"
            >
                <div class="p-5 sm:p-6">
                    <p class="text-[13px] font-medium text-(--pub-ink-muted)">
                        {{ t`Availability` }}
                    </p>
                    <p
                        class="mt-2 text-[24px] font-semibold leading-none tracking-[-0.02em] tabular-nums text-(--pub-ink)"
                    >
                        {{ availabilityValue }}
                    </p>
                    <p class="mt-2 text-[13px] text-(--pub-ink-muted)">
                        {{ windowLabel }}
                    </p>
                </div>

                <div class="p-5 sm:p-6">
                    <p class="text-[13px] font-medium text-(--pub-ink-muted)">
                        {{ t`Downtime` }}
                    </p>
                    <p
                        class="mt-2 text-[24px] font-semibold leading-none tracking-[-0.02em] tabular-nums text-(--pub-ink)"
                    >
                        {{ downtimeValue }}
                    </p>
                    <p class="mt-2 text-[13px] text-(--pub-ink-muted)">
                        {{ downtimeDetail }}
                    </p>
                </div>

                <div class="p-5 sm:p-6">
                    <p class="text-[13px] font-medium text-(--pub-ink-muted)">
                        {{ t`Monitoring since` }}
                    </p>
                    <p
                        class="mt-2 text-[24px] font-semibold leading-none tracking-[-0.02em] tabular-nums text-(--pub-ink)"
                    >
                        {{ trackedSinceValue }}
                    </p>
                    <p class="mt-2 text-[13px] text-(--pub-ink-muted)">
                        {{ t`Checked every minute` }}
                    </p>
                </div>
            </section>
        </main>

        <footer class="border-t border-(--pub-divider)">
            <div
                class="mx-auto flex max-w-4xl flex-wrap items-center justify-between gap-3 px-4 py-6 text-[13px] text-(--pub-ink-muted) sm:px-6"
            >
                <span>{{ t`Checked automatically every minute` }}</span>
                <span>voicett</span>
            </div>
        </footer>
    </div>
</template>
