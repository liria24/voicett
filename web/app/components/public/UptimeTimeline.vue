<script setup lang="ts">
import { t } from "vite-hub/i18n";
import type {
    AdminUptimeBucket,
    AdminUptimeResponse,
    PublicServiceStatus,
    UptimeStatus,
} from "~~/shared/types/voicett";

const PLACEHOLDER_BAR_COUNT = 72;

const props = defineProps<{
    uptime: AdminUptimeResponse | null;
    status: PublicServiceStatus | null;
    locale: string;
    loading?: boolean;
}>();

const barsContainerRef = ref<HTMLElement | null>(null);
const buckets = computed(() => props.uptime?.buckets ?? []);

const {
    activeIndex,
    clear: clearActiveSlot,
    onPointerEnter: onBarsPointerEnter,
    onPointerMove: onBarsPointerMove,
    onPointerLeave: onBarsPointerLeave,
    onClick: onBarsClick,
    onKeyDown: onBarsKeydown,
    onBlur: onBarsBlur,
} = useLinearSlotInteraction({
    containerRef: barsContainerRef,
    slotCount: () => buckets.value.length,
    resetKey: () => buckets.value.length,
    keepHoverOnNullMove: true,
    activateOnPointerEnter: true,
    dismissOnOutsidePointerDown: true,
    resolveIndex: (clientX, rect, count) => {
        const ratio = (clientX - rect.left) / rect.width;
        return Math.min(count - 1, Math.max(0, Math.floor(ratio * count)));
    },
});

const activeBucket = computed<AdminUptimeBucket | null>(() => {
    if (activeIndex.value === null) {
        return null;
    }
    return buckets.value[activeIndex.value] ?? null;
});

function formatLocalizedDuration(totalMinutes: number): string {
    const rounded = Math.max(0, Math.round(totalMinutes));
    const hours = Math.floor(rounded / 60);
    const mins = rounded % 60;
    if (hours === 0) {
        return t`${mins}分`;
    }
    if (mins === 0) {
        return t`${hours}時間`;
    }
    return t`${hours}時間${mins}分`;
}

const utcDayFormatter = computed(
    () =>
        new Intl.DateTimeFormat(props.locale, {
            month: "short",
            day: "numeric",
            timeZone: "UTC",
        }),
);

const utcTimeFormatter = computed(
    () =>
        new Intl.DateTimeFormat(props.locale, {
            hour: "2-digit",
            minute: "2-digit",
            hourCycle: "h23",
            timeZone: "UTC",
        }),
);

function formatUtcHourRange(startUnix: number, endUnix: number): string {
    const start = new Date(startUnix * 1000);
    const end = new Date(endUnix * 1000);
    const dayStr = utcDayFormatter.value.format(start);
    return `${dayStr} ${utcTimeFormatter.value.format(start)}-${utcTimeFormatter.value.format(end)} UTC`;
}

function barColorClass(status: UptimeStatus): string {
    switch (status) {
        case "operational":
            return "bg-(--pub-ok)";
        case "degraded":
            return "bg-(--pub-warn)";
        case "down":
            return "bg-(--pub-err)";
        default:
            return "bg-(--pub-bar-empty)";
    }
}

const overallSwatchClass = computed(() => {
    switch (props.status) {
        case "operational":
            return "bg-(--pub-ok)";
        case "degraded":
            return "bg-(--pub-warn)";
        case "outage":
            return "bg-(--pub-err)";
        default:
            return "bg-(--pub-ink-muted)";
    }
});

function bucketSwatchClass(status: UptimeStatus): string {
    switch (status) {
        case "operational":
            return "bg-(--pub-ok)";
        case "degraded":
            return "bg-(--pub-warn)";
        case "down":
            return "bg-(--pub-err)";
        default:
            return "bg-(--pub-ink-muted)";
    }
}

function statusText(status: UptimeStatus): string {
    switch (status) {
        case "operational":
            return t`正常`;
        case "degraded":
            return t`不安定`;
        case "down":
            return t`停止`;
        default:
            return t`データなし`;
    }
}

function formatIncidentSummary(
    downMinutes: number,
    degradedMinutes: number,
    totalDowntimeMinutes: number,
): { text: string; toneClass: string } | null {
    if (totalDowntimeMinutes <= 0 && downMinutes <= 0 && degradedMinutes <= 0) {
        return null;
    }

    if (downMinutes > 0 && degradedMinutes > 0) {
        const downText = formatLocalizedDuration(downMinutes);
        const degText = formatLocalizedDuration(degradedMinutes);
        return {
            text: t`停止 ${downText}・不安定 ${degText}`,
            toneClass: "text-(--pub-err-text)",
        };
    }
    if (degradedMinutes > 0 && downMinutes === 0) {
        const degText = formatLocalizedDuration(degradedMinutes);
        return {
            text: t`不安定 ${degText}`,
            toneClass: "text-(--pub-warn-text)",
        };
    }
    const downtimeText = formatLocalizedDuration(
        downMinutes > 0 ? downMinutes : totalDowntimeMinutes,
    );
    return {
        text: t`停止 ${downtimeText}`,
        toneClass: "text-(--pub-err-text)",
    };
}

const activeIncident = computed(() =>
    activeBucket.value
        ? formatIncidentSummary(
              activeBucket.value.down_minutes ?? 0,
              activeBucket.value.degraded_minutes ?? 0,
              activeBucket.value.downtime_minutes,
          )
        : null,
);

const overallPctText = computed(() => {
    if (!props.uptime?.has_data) {
        return "-";
    }
    return `${props.uptime.overall_pct.toFixed(2)}%`;
});

const overallDowntimeSummary = computed<{ text: string; toneClass: string } | null>(() => {
    if (!props.uptime?.has_data || props.uptime.total_downtime_minutes <= 0) {
        return null;
    }
    let totalDown = 0;
    let totalDegraded = 0;
    for (const bucket of buckets.value) {
        totalDown += bucket.down_minutes ?? 0;
        totalDegraded += bucket.degraded_minutes ?? 0;
    }
    return formatIncidentSummary(totalDown, totalDegraded, props.uptime.total_downtime_minutes);
});

const chartAriaLabel = computed(() => {
    if (!props.uptime?.has_data) {
        return t`サービスの稼働履歴。監視データを収集中です。`;
    }
    const pct = props.uptime.overall_pct.toFixed(2);
    return t`サービスの稼働履歴：全体の稼働率 ${pct}%。左右の矢印キーで各時間帯の詳細を確認できます。`;
});

const activeLiveSummary = computed(() => {
    if (!activeBucket.value) {
        return "";
    }
    const heading = formatUtcHourRange(activeBucket.value.start_unix, activeBucket.value.end_unix);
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
    <section :aria-label="t`稼働履歴`" class="border-t border-(--pub-rule) pt-4.5">
        <div
            class="mb-3 flex min-h-5.5 flex-wrap items-baseline justify-between gap-x-4 gap-y-1 text-[13px] tabular-nums"
        >
            <div
                v-if="activeBucket"
                class="inline-flex flex-wrap items-center gap-x-3 gap-y-1 text-(--pub-ink)"
            >
                <span
                    class="inline-block h-2 w-2 shrink-0"
                    :class="bucketSwatchClass(activeBucket.status)"
                    aria-hidden="true"
                />
                <span>
                    {{ formatUtcHourRange(activeBucket.start_unix, activeBucket.end_unix) }}
                </span>
                <span>{{ statusText(activeBucket.status) }}</span>
                <span v-if="activeBucket.status !== 'no_data'">
                    {{ activeBucket.uptime_pct.toFixed(1) }}%
                </span>
                <span v-if="activeIncident" :class="activeIncident.toneClass">
                    {{ activeIncident.text }}
                </span>
            </div>

            <div v-else class="inline-flex items-center gap-2 text-(--pub-ink-muted)">
                <span
                    class="inline-block h-2 w-2 shrink-0"
                    :class="overallSwatchClass"
                    aria-hidden="true"
                />
                <span>
                    {{ uptime?.has_data ? t`直近72時間` : t`監視データを収集中` }}
                </span>
            </div>

            <div
                class="items-baseline gap-2.5 text-[14px] text-(--pub-ink)"
                :class="activeBucket ? 'hidden sm:inline-flex' : 'inline-flex'"
            >
                <span
                    v-if="overallDowntimeSummary"
                    class="text-[13px]"
                    :class="overallDowntimeSummary.toneClass"
                >
                    {{ overallDowntimeSummary.text }}
                </span>
                <span class="font-medium tracking-[-0.02em]">{{ overallPctText }}</span>
            </div>
        </div>

        <div
            v-if="loading && buckets.length === 0"
            class="h-11 w-full animate-pulse bg-(--pub-bar-empty) sm:h-13"
            aria-hidden="true"
        />

        <div
            v-else-if="buckets.length === 0"
            class="flex h-11 items-stretch gap-0.5 sm:h-13"
            aria-hidden="true"
        >
            <div
                v-for="idx in PLACEHOLDER_BAR_COUNT"
                :key="idx"
                class="flex-1 bg-(--pub-bar-empty)"
            />
        </div>

        <div
            v-else
            ref="barsContainerRef"
            tabindex="0"
            class="flex h-11 touch-pan-y items-stretch gap-0.5 focus-visible:outline-2 focus-visible:outline-offset-4 focus-visible:outline-(--pub-ring) sm:h-13"
            role="img"
            :aria-label="chartAriaLabel"
            @pointerenter="onBarsPointerEnter"
            @click="onBarsClick"
            @pointermove="onBarsPointerMove"
            @pointerleave="onBarsPointerLeave"
            @pointercancel="clearActiveSlot"
            @keydown="onBarsKeydown"
            @blur="onBarsBlur"
        >
            <div
                v-for="(bucket, idx) in buckets"
                :key="bucket.start_unix"
                class="flex-1 cursor-default transition-opacity duration-120"
                :class="[
                    barColorClass(bucket.status),
                    activeBucket !== null && activeIndex !== idx ? 'opacity-20' : '',
                ]"
            />
        </div>

        <p class="sr-only" aria-live="polite">{{ activeLiveSummary }}</p>

        <div
            class="mt-2.5 flex items-center justify-between text-[13px] tabular-nums text-(--pub-ink-muted)"
        >
            <span>{{ t`72時間前` }}</span>
            <span>{{ t`現在` }}</span>
        </div>
    </section>
</template>
