<script setup lang="ts">
import type { CSSProperties } from "vue";
import type {
    AdminUptimeBucket,
    AdminUptimeResponse,
    UptimeStatus,
    UptimeWindow,
} from "~~/shared/types/voicett";
import {
    formatCalendarDayUtc,
    formatDurationMinutes,
    formatHourRange,
} from "~~/shared/utils/format";

import type { SegmentedOption } from "./SegmentedControl.vue";

const props = defineProps<{
    uptime: AdminUptimeResponse | null;
    window: UptimeWindow;
    loading?: boolean;
}>();

const emit = defineEmits<{
    "update:window": [value: UptimeWindow];
}>();

const windowOptions: readonly SegmentedOption<UptimeWindow>[] = [
    { value: "72h", label: "72h" },
    { value: "30d", label: "30d" },
    { value: "90d", label: "90d" },
];

const { timeZone } = useAdminTimeZone();
const hoverIndex = ref<number | null>(null);
const pinnedIndex = ref<number | null>(null);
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

function resolveIndexFromClientX(clientX: number): number | null {
    const count = buckets.value.length;
    if (count === 0) {
        return null;
    }
    const rect = cachedBarsRect ?? syncBarsRect();
    if (!rect || rect.width <= 0) {
        return null;
    }
    const ratio = (clientX - rect.left) / rect.width;
    return Math.min(count - 1, Math.max(0, Math.floor(ratio * count)));
}

function onBarsPointerEnter(): void {
    syncBarsRect();
}

function onBarsPointerLeave(): void {
    hoverIndex.value = pinnedIndex.value;
    cachedBarsRect = null;
}

function onBarsPointerMove(event: PointerEvent): void {
    if (event.pointerType === "touch") {
        return;
    }
    const idx = resolveIndexFromClientX(event.clientX);
    if (idx !== null && hoverIndex.value !== idx) {
        hoverIndex.value = idx;
    }
}

function onBarsClick(event: MouseEvent): void {
    const idx = resolveIndexFromClientX(event.clientX);
    if (idx === null) {
        pinnedIndex.value = null;
        hoverIndex.value = null;
        return;
    }
    if (pinnedIndex.value === idx) {
        pinnedIndex.value = null;
        hoverIndex.value = null;
    } else {
        pinnedIndex.value = idx;
        hoverIndex.value = idx;
    }
}

function onBarsKeyDown(event: KeyboardEvent): void {
    const count = buckets.value.length;
    if (count === 0) {
        return;
    }
    const cur = hoverIndex.value ?? count - 1;
    let next: number;
    if (event.key === "ArrowLeft") {
        next = Math.max(0, cur - 1);
    } else if (event.key === "ArrowRight") {
        next = Math.min(count - 1, cur + 1);
    } else if (event.key === "Home") {
        next = 0;
    } else if (event.key === "End") {
        next = count - 1;
    } else if (event.key === "Escape") {
        pinnedIndex.value = null;
        hoverIndex.value = null;
        return;
    } else {
        return;
    }
    event.preventDefault();
    pinnedIndex.value = next;
    hoverIndex.value = next;
}

function onBarsBlur(): void {
    pinnedIndex.value = null;
    hoverIndex.value = null;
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
        hoverIndex.value = null;
        pinnedIndex.value = null;
        cachedBarsRect = null;
    },
);

const buckets = computed(() => props.uptime?.buckets ?? []);

const hoveredBucket = computed<AdminUptimeBucket | null>(() => {
    if (hoverIndex.value === null) {
        return null;
    }
    return buckets.value[hoverIndex.value] ?? null;
});

const tooltipStyle = computed<CSSProperties>(() => {
    const count = buckets.value.length;
    if (hoverIndex.value === null || count === 0) {
        return {};
    }
    const pct = ((hoverIndex.value + 0.5) / count) * 100;
    if (pct > 62) {
        const rightPct = Math.min(82, Math.max(0, 100 - pct));
        return { right: `${rightPct.toFixed(1)}%` };
    }
    const leftPct = Math.min(72, Math.max(0, pct));
    return { left: `${leftPct.toFixed(1)}%` };
});

const startAxisLabel = computed(() => {
    if (props.window === "72h") {
        return "72 hours ago";
    }
    if (props.window === "30d") {
        return "30 days ago";
    }
    return "90 days ago";
});

const endAxisLabel = computed(() => (props.window === "72h" ? "Now" : "Today"));

const centerAxisSummary = computed(() => {
    if (!props.uptime || !props.uptime.has_data) {
        return "Collecting heartbeat data";
    }
    if (props.uptime.total_downtime_minutes <= 0) {
        return `${props.uptime.overall_pct.toFixed(2)}% uptime`;
    }
    return `${props.uptime.overall_pct.toFixed(2)}% uptime · ${formatDurationMinutes(props.uptime.total_downtime_minutes)} down`;
});

function barColorClass(status: UptimeStatus): string {
    switch (status) {
        case "operational":
            return "bg-emerald-500/85 dark:bg-emerald-500/80";
        case "degraded":
            return "bg-amber-500/90 dark:bg-amber-400/85";
        case "down":
            return "bg-rose-500 dark:bg-rose-500";
        default:
            return "bg-neutral-200/85 dark:bg-neutral-800/85";
    }
}

function statusDotClass(status: UptimeStatus): string {
    switch (status) {
        case "operational":
            return "bg-emerald-500";
        case "degraded":
            return "bg-amber-500";
        case "down":
            return "bg-rose-500";
        default:
            return "bg-neutral-400 dark:bg-neutral-600";
    }
}

function statusText(status: UptimeStatus): string {
    switch (status) {
        case "operational":
            return "Operational";
        case "degraded":
            return "Degraded";
        case "down":
            return "Downtime";
        default:
            return "No data";
    }
}

function bucketHeading(bucket: AdminUptimeBucket): string {
    if (props.window === "72h") {
        return formatHourRange(bucket.start_unix, bucket.end_unix, timeZone.value);
    }
    return `${formatCalendarDayUtc(bucket.label)} (UTC)`;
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
        return {
            text: `${formatDurationMinutes(downMins)} down · ${formatDurationMinutes(degMins)} degraded`,
            toneClass: "text-rose-600 dark:text-rose-400",
        };
    }
    if (degMins > 0 && downMins === 0) {
        const suffix =
            restarts > 0 ? (restarts === 1 ? " (restart)" : ` (${restarts} restarts)`) : "";
        return {
            text: `${formatDurationMinutes(degMins)} degraded${suffix}`,
            toneClass: "text-amber-700 dark:text-amber-400",
        };
    }
    return {
        text: `${formatDurationMinutes(bucket.downtime_minutes)} downtime`,
        toneClass: "text-rose-600 dark:text-rose-400",
    };
}

const hoveredIncident = computed(() =>
    hoveredBucket.value ? bucketIncidentDetail(hoveredBucket.value) : null,
);

const srAnnouncement = computed(() => {
    const bucket = hoveredBucket.value;
    if (!bucket) {
        return "";
    }
    const pct = bucket.status !== "no_data" ? ` ${bucket.uptime_pct.toFixed(1)}%` : "";
    const inc = hoveredIncident.value ? ` (${hoveredIncident.value.text})` : "";
    return `${bucketHeading(bucket)}: ${statusText(bucket.status)}${pct}${inc}`;
});
</script>

<template>
    <section
        class="rounded-xl border border-neutral-200 bg-white p-4 sm:p-5 dark:border-neutral-800 dark:bg-neutral-950"
    >
        <div class="mb-3.5 flex flex-wrap items-center justify-between gap-3">
            <div class="flex items-center gap-2.5">
                <h2
                    class="text-trim whitespace-nowrap text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
                >
                    Uptime
                </h2>
                <span
                    v-if="uptime?.has_data"
                    class="text-trim text-[13px]/5 font-medium tabular-nums text-neutral-600 dark:text-neutral-300"
                >
                    {{ uptime.overall_pct.toFixed(2) }}%
                </span>
            </div>

            <div class="flex items-center gap-4">
                <div
                    class="hidden items-center gap-3 text-[12px]/4 text-neutral-500 sm:flex dark:text-neutral-400"
                >
                    <span class="inline-flex items-center gap-1.5">
                        <span class="h-2.5 w-1 rounded-[1px] bg-emerald-500/85" />
                        <span class="text-trim">Up</span>
                    </span>
                    <span class="inline-flex items-center gap-1.5">
                        <span class="h-2.5 w-1 rounded-[1px] bg-amber-500/90" />
                        <span class="text-trim">Degraded</span>
                    </span>
                    <span class="inline-flex items-center gap-1.5">
                        <span class="h-2.5 w-1 rounded-[1px] bg-rose-500" />
                        <span class="text-trim">Down</span>
                    </span>
                </div>

                <SegmentedControl
                    :model-value="props.window"
                    :options="windowOptions"
                    label="Uptime window"
                    variant="text"
                    @update:model-value="emit('update:window', $event)"
                />
            </div>
        </div>

        <USkeleton
            v-if="loading && buckets.length === 0"
            class="h-8 w-full rounded-md"
            aria-hidden="true"
        />

        <div v-else class="relative" @pointerleave="onBarsPointerLeave">
            <div
                ref="barsContainerRef"
                tabindex="0"
                class="group/bars flex h-8 cursor-pointer items-stretch rounded-sm focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:focus-visible:outline-white"
                :class="
                    props.window === '90d' ? 'gap-px sm:gap-0.5' : 'gap-px sm:gap-0.5 md:gap-0.75'
                "
                role="img"
                aria-label="Service uptime history. Use left and right arrow keys or tap to inspect intervals."
                @pointerenter="onBarsPointerEnter"
                @pointermove="onBarsPointerMove"
                @click="onBarsClick"
                @keydown="onBarsKeyDown"
                @blur="onBarsBlur"
            >
                <div
                    v-for="(bucket, idx) in buckets"
                    :key="bucket.start_unix"
                    class="flex-1 cursor-default rounded-[1px] sm:rounded-[2px] transition-opacity duration-150"
                    :class="[
                        barColorClass(bucket.status),
                        hoverIndex !== null && hoverIndex !== idx ? 'opacity-35' : '',
                    ]"
                />
            </div>

            <div
                v-if="hoveredBucket"
                :style="tooltipStyle"
                class="pointer-events-none absolute bottom-[calc(100%+10px)] z-20 min-w-43 rounded-lg border border-neutral-200 bg-white/95 px-3 py-2 text-[13px]/5 shadow-md backdrop-blur-sm dark:border-neutral-800 dark:bg-neutral-950/95"
            >
                <p class="font-medium tabular-nums text-neutral-950 dark:text-white">
                    {{ bucketHeading(hoveredBucket) }}
                </p>
                <div class="mt-1 flex items-center justify-between gap-4 tabular-nums">
                    <span
                        class="inline-flex items-center gap-1.5 text-neutral-600 dark:text-neutral-300"
                    >
                        <span
                            class="h-1.5 w-1.5 shrink-0 rounded-full"
                            :class="statusDotClass(hoveredBucket.status)"
                        />
                        <span>{{ statusText(hoveredBucket.status) }}</span>
                    </span>
                    <span
                        v-if="hoveredBucket.status !== 'no_data'"
                        class="font-medium text-neutral-950 dark:text-white"
                    >
                        {{ hoveredBucket.uptime_pct.toFixed(1) }}%
                    </span>
                </div>
                <p
                    v-if="hoveredIncident"
                    class="mt-0.5 tabular-nums"
                    :class="hoveredIncident.toneClass"
                >
                    {{ hoveredIncident.text }}
                </p>
            </div>
            <span class="sr-only" aria-live="polite">{{ srAnnouncement }}</span>
        </div>

        <div
            class="mt-3 flex items-center gap-3 text-[12px]/4 text-neutral-500 tabular-nums dark:text-neutral-400"
        >
            <span class="text-trim shrink-0">{{ startAxisLabel }}</span>
            <USeparator class="flex-1" />
            <span class="text-trim shrink-0">{{ centerAxisSummary }}</span>
            <USeparator class="hidden flex-1 sm:block" />
            <span class="text-trim shrink-0">{{ endAxisLabel }}</span>
        </div>
    </section>
</template>
