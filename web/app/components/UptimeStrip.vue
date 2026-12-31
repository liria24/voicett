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

import type { InlineSwitchOption } from "./InlineSwitch.vue";

const props = withDefaults(
    defineProps<{
        uptime: AdminUptimeResponse | null;
        window: UptimeWindow;
        loading?: boolean;
        flat?: boolean;
    }>(),
    {
        loading: false,
        flat: false,
    },
);

const emit = defineEmits<{
    "update:window": [value: UptimeWindow];
}>();

const windowOptions: readonly InlineSwitchOption<UptimeWindow>[] = [
    { value: "72h", label: "72h" },
    { value: "30d", label: "30d" },
    { value: "90d", label: "90d" },
];

const { timeZone } = useAdminTimeZone();
const barsContainerRef = ref<HTMLElement | null>(null);
const buckets = computed(() => props.uptime?.buckets ?? []);

const {
    activeIndex: hoverIndex,
    onPointerEnter: onBarsPointerEnter,
    onPointerMove: onBarsPointerMove,
    onPointerLeave: onBarsPointerLeave,
    onClick: onBarsClick,
    onKeyDown: onBarsKeyDown,
    onBlur: onBarsBlur,
} = useLinearSlotInteraction({
    containerRef: barsContainerRef,
    slotCount: () => buckets.value.length,
    resetKey: () => props.window,
    keepHoverOnNullMove: true,
    resolveIndex: (clientX, rect, count) => {
        const ratio = (clientX - rect.left) / rect.width;
        return Math.min(count - 1, Math.max(0, Math.floor(ratio * count)));
    },
});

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
    return computeHorizontalTooltipStyle(pct, {
        flipThreshold: 62,
        maxRight: 82,
        maxLeft: 72,
        minEdge: 0,
        offset: 0,
    });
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

const uptimePctToneClass = computed(() => {
    const pct = props.uptime?.overall_pct ?? 100;
    if (pct < 99) {
        return "text-rose-600 dark:text-rose-400";
    }
    if (pct < 99.9) {
        return "text-amber-600 dark:text-amber-400";
    }
    return "text-emerald-600 dark:text-emerald-400";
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

function fadeDelayStyle(idx: number): CSSProperties {
    const count = Math.max(1, buckets.value.length - 1);
    const delayMs = Math.round((idx / count) * 220);
    return { "--d": `${delayMs}ms` } as CSSProperties;
}
</script>

<template>
    <AdminCard :flat="props.flat" class="h-full">
        <template #title>
            <div class="flex items-baseline gap-2.5">
                <h2
                    class="whitespace-nowrap text-[14px]/5 font-semibold tracking-[-0.01em] text-neutral-950 dark:text-white"
                >
                    Uptime
                </h2>
                <span
                    v-if="uptime?.has_data"
                    class="font-mono text-[13px]/5 font-medium tabular-nums"
                    :class="uptimePctToneClass"
                >
                    {{ uptime.overall_pct.toFixed(2) }}%
                </span>
            </div>
        </template>

        <template #actions>
            <InlineSwitch
                :model-value="props.window"
                :options="windowOptions"
                label="Uptime window"
                mono
                @update:model-value="emit('update:window', $event)"
            />
        </template>

        <div class="my-auto py-1">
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
                    :class="props.window === '90d' ? 'gap-px sm:gap-0.5' : 'gap-0.5 md:gap-[2.5px]'"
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
                        :key="`${props.window}-${bucket.start_unix}`"
                        class="voicett-anim-uptime flex-1 cursor-default transition-opacity duration-150"
                        :class="[
                            props.window === '90d' ? 'rounded-[2px]' : 'rounded-[3px]',
                            barColorClass(bucket.status),
                            hoverIndex !== null && hoverIndex !== idx ? 'opacity-35' : '',
                        ]"
                        :style="fadeDelayStyle(idx)"
                    />
                </div>

                <div
                    v-if="hoveredBucket"
                    :style="tooltipStyle"
                    class="pointer-events-none absolute bottom-[calc(100%+10px)] z-20 min-w-44 rounded-lg border border-neutral-200 bg-white/95 px-3 py-2 text-[12.5px]/5 shadow-md backdrop-blur-sm dark:border-neutral-800 dark:bg-neutral-950/95"
                >
                    <p class="font-mono font-medium tabular-nums text-neutral-950 dark:text-white">
                        {{ bucketHeading(hoveredBucket) }}
                    </p>
                    <div class="mt-1 flex items-center justify-between gap-4 tabular-nums">
                        <span
                            class="inline-flex items-center gap-1.5 text-neutral-600 dark:text-neutral-300"
                        >
                            <span
                                class="size-1.5 shrink-0 rounded-full"
                                :class="statusDotClass(hoveredBucket.status)"
                            />
                            <span>{{ statusText(hoveredBucket.status) }}</span>
                        </span>
                        <span
                            v-if="hoveredBucket.status !== 'no_data'"
                            class="font-mono font-medium text-neutral-950 dark:text-white"
                        >
                            {{ hoveredBucket.uptime_pct.toFixed(1) }}%
                        </span>
                    </div>
                    <p
                        v-if="hoveredIncident"
                        class="mt-0.5 font-mono tabular-nums"
                        :class="hoveredIncident.toneClass"
                    >
                        {{ hoveredIncident.text }}
                    </p>
                </div>
                <span class="sr-only" aria-live="polite">{{ srAnnouncement }}</span>
            </div>

            <div
                class="mt-2.5 flex items-center justify-between gap-3 font-mono text-[11.5px]/4 text-neutral-500 tabular-nums dark:text-neutral-400"
            >
                <span class="shrink-0">{{ startAxisLabel }}</span>
                <span class="shrink-0">{{ endAxisLabel }}</span>
            </div>
        </div>

        <div
            class="mt-auto flex items-center justify-between gap-3 border-t border-neutral-100 pt-3 text-[12px]/4 text-neutral-500 dark:border-neutral-900 dark:text-neutral-400"
        >
            <span class="truncate font-mono tabular-nums">{{ centerAxisSummary }}</span>
            <div class="hidden shrink-0 items-center gap-3 sm:flex">
                <span class="inline-flex items-center gap-1">
                    <span class="h-2.5 w-1 rounded-[1px] bg-emerald-500/85" />
                    <span>Up</span>
                </span>
                <span class="inline-flex items-center gap-1">
                    <span class="h-2.5 w-1 rounded-[1px] bg-amber-500/90" />
                    <span>Degraded</span>
                </span>
                <span class="inline-flex items-center gap-1">
                    <span class="h-2.5 w-1 rounded-[1px] bg-rose-500" />
                    <span>Down</span>
                </span>
            </div>
        </div>
    </AdminCard>
</template>
