<script setup lang="ts">
import { t } from "vite-hub/i18n";
import type { CSSProperties } from "vue";
import type {
    AdminUptimeBucket,
    AdminUptimeResponse,
    UptimeStatus,
    UptimeWindow,
} from "~~/shared/types/voicett";

const props = defineProps<{
    uptime: AdminUptimeResponse | null;
    window: UptimeWindow;
    locale: string;
    loading?: boolean;
}>();

const emit = defineEmits<{
    "update:window": [value: UptimeWindow];
}>();

const windowOptions = computed<readonly { value: UptimeWindow; label: string }[]>(() => [
    { value: "72h", label: t`72h` },
    { value: "30d", label: t`30d` },
    { value: "90d", label: t`90d` },
]);

const activeIndex = ref<number | null>(null);
const barsContainerRef = ref<HTMLElement | null>(null);
let cachedBarsRect: { left: number; width: number } | null = null;
let resizeObserver: ResizeObserver | null = null;

function syncBarsRect(): { left: number; width: number } | null {
    const el = barsContainerRef.value;
    if (!el) {
        cachedBarsRect = null;
        return null;
    }
    const rect = el.getBoundingClientRect();
    cachedBarsRect = rect.width > 0 ? { left: rect.left, width: rect.width } : null;
    return cachedBarsRect;
}

function onBarsPointerEnter(): void {
    syncBarsRect();
}

function onBarsPointerLeave(): void {
    activeIndex.value = null;
    cachedBarsRect = null;
}

function onBarsPointerMove(event: PointerEvent): void {
    const count = buckets.value.length;
    if (count === 0) {
        return;
    }
    const rect = cachedBarsRect ?? syncBarsRect();
    if (!rect || rect.width <= 0) {
        return;
    }
    const ratio = (event.clientX - rect.left) / rect.width;
    const idx = Math.min(count - 1, Math.max(0, Math.floor(ratio * count)));
    if (activeIndex.value !== idx) {
        activeIndex.value = idx;
    }
}

function onBarsKeydown(event: KeyboardEvent): void {
    const count = buckets.value.length;
    if (count === 0) {
        return;
    }
    if (event.key === "ArrowRight") {
        event.preventDefault();
        activeIndex.value =
            activeIndex.value === null ? 0 : Math.min(count - 1, activeIndex.value + 1);
    } else if (event.key === "ArrowLeft") {
        event.preventDefault();
        activeIndex.value =
            activeIndex.value === null ? count - 1 : Math.max(0, activeIndex.value - 1);
    } else if (event.key === "Home") {
        event.preventDefault();
        activeIndex.value = 0;
    } else if (event.key === "End") {
        event.preventDefault();
        activeIndex.value = count - 1;
    } else if (event.key === "Escape") {
        activeIndex.value = null;
    }
}

function onBarsBlur(): void {
    activeIndex.value = null;
}

function bindResizeObserver(): void {
    resizeObserver?.disconnect();
    resizeObserver = null;
    const el = barsContainerRef.value;
    if (!el || typeof ResizeObserver === "undefined") {
        return;
    }
    resizeObserver = new ResizeObserver(() => {
        cachedBarsRect = null;
    });
    resizeObserver.observe(el);
}

onMounted(() => {
    bindResizeObserver();
});

watch(barsContainerRef, () => {
    cachedBarsRect = null;
    bindResizeObserver();
});

onBeforeUnmount(() => {
    resizeObserver?.disconnect();
    resizeObserver = null;
});

watch(
    () => props.window,
    () => {
        activeIndex.value = null;
        cachedBarsRect = null;
    },
);

const buckets = computed(() => props.uptime?.buckets ?? []);

const activeBucket = computed<AdminUptimeBucket | null>(() => {
    if (activeIndex.value === null) {
        return null;
    }
    return buckets.value[activeIndex.value] ?? null;
});

const tooltipStyle = computed<CSSProperties>(() => {
    const count = buckets.value.length;
    if (activeIndex.value === null || count === 0) {
        return {};
    }
    const pct = ((activeIndex.value + 0.5) / count) * 100;
    if (pct > 62) {
        const rightPct = Math.min(82, Math.max(0, 100 - pct));
        return { right: `${rightPct.toFixed(1)}%` };
    }
    const leftPct = Math.min(72, Math.max(0, pct));
    return { left: `${leftPct.toFixed(1)}%` };
});

function formatLocalizedDuration(totalMinutes: number): string {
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

function formatUtcDay(isoDate: string): string {
    const parsed = new Date(`${isoDate}T00:00:00Z`);
    if (Number.isNaN(parsed.getTime())) {
        return isoDate;
    }
    return new Intl.DateTimeFormat(props.locale, {
        month: "short",
        day: "numeric",
        timeZone: "UTC",
    }).format(parsed);
}

function formatUtcHourRange(startUnix: number, endUnix: number): string {
    const start = new Date(startUnix * 1000);
    const end = new Date(endUnix * 1000);
    const dayStr = new Intl.DateTimeFormat(props.locale, {
        month: "short",
        day: "numeric",
        timeZone: "UTC",
    }).format(start);
    const timeFmt = new Intl.DateTimeFormat(props.locale, {
        hour: "2-digit",
        minute: "2-digit",
        hour12: false,
        timeZone: "UTC",
    });
    return `${dayStr} ${timeFmt.format(start)}-${timeFmt.format(end)} UTC`;
}

const startAxisLabel = computed(() => {
    if (props.window === "72h") {
        return t`72 hours ago`;
    }
    if (props.window === "30d") {
        return t`30 days ago`;
    }
    return t`90 days ago`;
});

const endAxisLabel = computed(() => (props.window === "72h" ? t`Now` : t`Today`));

const centerAxisSummary = computed(() => {
    if (!props.uptime || !props.uptime.has_data) {
        return t`Collecting monitoring data`;
    }
    const pct = props.uptime.overall_pct.toFixed(2);
    if (props.uptime.total_downtime_minutes <= 0) {
        return t`${pct}% uptime`;
    }
    const down = formatLocalizedDuration(props.uptime.total_downtime_minutes);
    return t`${pct}% uptime · ${down} down`;
});

const chartAriaLabel = computed(() => {
    if (!props.uptime || !props.uptime.has_data) {
        return t`Service uptime history. Collecting monitoring data.`;
    }
    const pct = props.uptime.overall_pct.toFixed(2);
    return t`Service uptime history: ${pct}% overall availability. Use left and right arrow keys to inspect individual time periods.`;
});

function barColorClass(status: UptimeStatus): string {
    switch (status) {
        case "operational":
            return "bg-emerald-500 dark:bg-emerald-400/90";
        case "degraded":
            return "bg-amber-500 dark:bg-amber-400";
        case "down":
            return "bg-rose-500 dark:bg-rose-400";
        default:
            return "bg-(--pub-bar-empty)";
    }
}

function statusDotClass(status: UptimeStatus): string {
    switch (status) {
        case "operational":
            return "bg-emerald-500 dark:bg-emerald-400";
        case "degraded":
            return "bg-amber-500 dark:bg-amber-400";
        case "down":
            return "bg-rose-500 dark:bg-rose-400";
        default:
            return "bg-(--pub-ink-muted)";
    }
}

function statusText(status: UptimeStatus): string {
    switch (status) {
        case "operational":
            return t`Operational`;
        case "degraded":
            return t`Degraded`;
        case "down":
            return t`Outage`;
        default:
            return t`No data`;
    }
}

function bucketHeading(bucket: AdminUptimeBucket): string {
    if (props.window === "72h") {
        return formatUtcHourRange(bucket.start_unix, bucket.end_unix);
    }
    return formatUtcDay(bucket.label);
}

function bucketIncidentDetail(
    bucket: AdminUptimeBucket,
): { text: string; toneClass: string } | null {
    if (bucket.downtime_minutes <= 0) {
        return null;
    }
    const downMins = bucket.down_minutes ?? 0;
    const degMins = bucket.degraded_minutes ?? 0;
    const restarts = bucket.restart_count ?? 0;

    if (downMins > 0 && degMins > 0) {
        const downText = formatLocalizedDuration(downMins);
        const degText = formatLocalizedDuration(degMins);
        return {
            text: t`${downText} outage · ${degText} degraded`,
            toneClass: "text-rose-700 dark:text-rose-300",
        };
    }
    if (degMins > 0 && downMins === 0) {
        const degText = formatLocalizedDuration(degMins);
        if (restarts > 0) {
            return {
                text: t`${degText} degraded (${restarts} restarts)`,
                toneClass: "text-amber-700 dark:text-amber-300",
            };
        }
        return {
            text: t`${degText} degraded`,
            toneClass: "text-amber-700 dark:text-amber-300",
        };
    }
    const downtimeText = formatLocalizedDuration(bucket.downtime_minutes);
    return {
        text: t`${downtimeText} downtime`,
        toneClass: "text-rose-700 dark:text-rose-300",
    };
}

const activeIncident = computed(() =>
    activeBucket.value ? bucketIncidentDetail(activeBucket.value) : null,
);

const activeLiveSummary = computed(() => {
    if (!activeBucket.value) {
        return "";
    }
    const heading = bucketHeading(activeBucket.value);
    const label = statusText(activeBucket.value.status);
    if (activeBucket.value.status === "no_data") {
        return `${heading}: ${label}`;
    }
    const pct = activeBucket.value.uptime_pct.toFixed(1);
    return activeIncident.value
        ? `${heading}: ${label}, ${pct}%, ${activeIncident.value.text}`
        : `${heading}: ${label}, ${pct}%`;
});
</script>

<template>
    <section
        class="rounded-2xl border border-(--pub-border) bg-(--pub-surface) p-5 sm:p-6 shadow-xs"
    >
        <div class="mb-5 flex flex-wrap items-center justify-between gap-3">
            <div class="flex items-baseline gap-3">
                <h2 class="text-[16px] font-semibold tracking-[-0.01em] text-(--pub-ink)">
                    {{ t`Uptime history` }}
                </h2>
                <span
                    v-if="uptime?.has_data"
                    class="text-[14px] font-medium tabular-nums text-(--pub-accent)"
                >
                    {{ uptime.overall_pct.toFixed(2) }}%
                </span>
            </div>

            <div class="flex flex-wrap items-center gap-4">
                <div class="hidden items-center gap-3.5 text-[13px] text-(--pub-ink-muted) sm:flex">
                    <span class="inline-flex items-center gap-1.5">
                        <span
                            class="h-2.5 w-1.5 rounded-[2px] bg-emerald-500 dark:bg-emerald-400"
                            aria-hidden="true"
                        />
                        <span>{{ t`Operational` }}</span>
                    </span>
                    <span class="inline-flex items-center gap-1.5">
                        <span
                            class="h-2.5 w-1.5 rounded-[2px] bg-amber-500 dark:bg-amber-400"
                            aria-hidden="true"
                        />
                        <span>{{ t`Degraded` }}</span>
                    </span>
                    <span class="inline-flex items-center gap-1.5">
                        <span
                            class="h-2.5 w-1.5 rounded-[2px] bg-rose-500 dark:bg-rose-400"
                            aria-hidden="true"
                        />
                        <span>{{ t`Outage` }}</span>
                    </span>
                </div>

                <div
                    role="group"
                    :aria-label="t`Timeframe`"
                    class="inline-flex items-center rounded-lg border border-(--pub-border) bg-(--pub-surface-subtle) p-0.5"
                >
                    <button
                        v-for="opt in windowOptions"
                        :key="opt.value"
                        type="button"
                        :aria-pressed="props.window === opt.value"
                        class="cursor-pointer rounded-md px-2.5 py-1 text-[13px] font-medium tabular-nums transition-colors duration-150 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                        :class="
                            props.window === opt.value
                                ? 'bg-(--pub-surface) text-(--pub-ink) shadow-xs'
                                : 'text-(--pub-ink-muted) hover:text-(--pub-ink)'
                        "
                        @click="emit('update:window', opt.value)"
                    >
                        {{ opt.label }}
                    </button>
                </div>
            </div>
        </div>

        <USkeleton
            v-if="loading && buckets.length === 0"
            class="h-10 w-full rounded-lg"
            aria-hidden="true"
        />

        <div v-else class="relative" @pointerleave="onBarsPointerLeave">
            <div
                ref="barsContainerRef"
                tabindex="0"
                class="flex h-10 items-stretch rounded-md focus-visible:outline-2 focus-visible:outline-offset-4 focus-visible:outline-(--pub-ring)"
                :class="
                    props.window === '90d' ? 'gap-px sm:gap-0.5' : 'gap-px sm:gap-0.5 md:gap-0.75'
                "
                role="img"
                :aria-label="chartAriaLabel"
                @pointerenter="onBarsPointerEnter"
                @pointermove="onBarsPointerMove"
                @keydown="onBarsKeydown"
                @blur="onBarsBlur"
            >
                <div
                    v-for="(bucket, idx) in buckets"
                    :key="bucket.start_unix"
                    class="flex-1 cursor-default rounded-[2px] transition-opacity duration-150"
                    :class="[
                        barColorClass(bucket.status),
                        activeIndex !== null && activeIndex !== idx ? 'opacity-30' : '',
                    ]"
                />
            </div>

            <p class="sr-only" aria-live="polite">{{ activeLiveSummary }}</p>

            <div
                v-if="activeBucket"
                :style="tooltipStyle"
                class="pointer-events-none absolute bottom-[calc(100%+10px)] z-20 min-w-48 rounded-xl border border-(--pub-border) bg-(--pub-surface)/95 px-3.5 py-2.5 text-[13px] shadow-md backdrop-blur-sm"
            >
                <p class="font-medium tabular-nums text-(--pub-ink)">
                    {{ bucketHeading(activeBucket) }}
                </p>
                <div class="mt-1 flex items-center justify-between gap-4 tabular-nums">
                    <span class="inline-flex items-center gap-1.5 text-(--pub-ink-muted)">
                        <span
                            class="h-2 w-2 shrink-0 rounded-full"
                            :class="statusDotClass(activeBucket.status)"
                            aria-hidden="true"
                        />
                        <span>{{ statusText(activeBucket.status) }}</span>
                    </span>
                    <span
                        v-if="activeBucket.status !== 'no_data'"
                        class="font-medium text-(--pub-ink)"
                    >
                        {{ activeBucket.uptime_pct.toFixed(1) }}%
                    </span>
                </div>
                <p
                    v-if="activeIncident"
                    class="mt-1 tabular-nums"
                    :class="activeIncident.toneClass"
                >
                    {{ activeIncident.text }}
                </p>
            </div>
        </div>

        <div class="mt-3 flex items-center gap-3 text-[13px] text-(--pub-ink-muted) tabular-nums">
            <span class="shrink-0">{{ startAxisLabel }}</span>
            <span class="h-px flex-1 bg-(--pub-divider)" aria-hidden="true" />
            <span class="shrink-0">{{ centerAxisSummary }}</span>
            <span class="hidden h-px flex-1 bg-(--pub-divider) sm:block" aria-hidden="true" />
            <span class="shrink-0">{{ endAxisLabel }}</span>
        </div>
    </section>
</template>
