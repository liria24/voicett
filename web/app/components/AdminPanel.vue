<script setup lang="ts">
import { formatClockTime } from "~~/shared/utils/format";

const props = defineProps<{
    id: string;
    title: string;
    loading?: boolean;
    lastUpdated?: string;
    showAutoRefresh?: boolean;
    autoRefresh?: boolean;
    hideRefresh?: boolean;
    flush?: boolean;
}>();

const emit = defineEmits<{
    refresh: [];
    "update:autoRefresh": [value: boolean];
}>();

const { timeZone, timeZoneLabel } = useAdminTimeZone();
const updatedClock = computed(() => formatClockTime(props.lastUpdated, timeZone.value));
const headerMeta = computed(() =>
    updatedClock.value ? `${timeZoneLabel.value} · ${updatedClock.value}` : "",
);
const refreshTooltip = computed(() =>
    updatedClock.value
        ? `Refresh · Updated ${updatedClock.value} ${timeZoneLabel.value}`
        : "Refresh",
);

const isNavigating = ref(false);
const showDelayedLoading = ref(false);
let loadingDelayTimer: ReturnType<typeof setTimeout> | null = null;
const nuxtApp = useNuxtApp();

function clearLoadingTimer(): void {
    if (loadingDelayTimer !== null) {
        clearTimeout(loadingDelayTimer);
        loadingDelayTimer = null;
    }
}

watch(
    () => Boolean(props.loading),
    (active) => {
        clearLoadingTimer();
        if (!active) {
            showDelayedLoading.value = false;
            return;
        }
        if (!import.meta.client) {
            return;
        }
        loadingDelayTimer = setTimeout(() => {
            loadingDelayTimer = null;
            if (props.loading) {
                showDelayedLoading.value = true;
            }
        }, 180);
    },
    { immediate: true },
);

const showProgressBar = computed(() => isNavigating.value || showDelayedLoading.value);

const sidebarCollapsed = inject<Ref<boolean>>("voicett-sidebar-collapsed", ref(false));

const stopStart = nuxtApp.hook("page:start", () => {
    isNavigating.value = true;
});
const stopFinish = nuxtApp.hook("page:finish", () => {
    isNavigating.value = false;
});

onBeforeUnmount(() => {
    clearLoadingTimer();
    stopStart();
    stopFinish();
});
</script>

<template>
    <UDashboardPanel
        :id="props.id"
        :ui="{
            root: 'bg-white dark:bg-neutral-950 lg:my-2 lg:me-2 lg:min-h-[calc(100svh-1rem)] lg:max-h-[calc(100svh-1rem)] lg:rounded-[14px] lg:ring-1 lg:ring-neutral-200 dark:lg:ring-neutral-800 lg:shadow-[0_1px_2px_rgba(0,0,0,0.03)] overflow-hidden',
            body: props.flush ? 'p-0 sm:p-0 gap-0 sm:gap-0' : 'p-0',
        }"
    >
        <template #header>
            <div class="relative">
                <UDashboardNavbar
                    :title="props.title"
                    :toggle="{ color: 'neutral', variant: 'ghost', size: 'sm' }"
                    :ui="{
                        root: 'h-14 bg-white/95 backdrop-blur-md border-b border-neutral-200 dark:bg-neutral-950/95 dark:border-neutral-800 ps-4 pe-3 sm:ps-6 sm:pe-3',
                        left: 'gap-2 min-w-0',
                        toggle: '-ms-1.5 touch-target',
                        title: 'truncate text-[17px]/6 font-semibold tracking-tight text-neutral-950 sm:text-[18px]/6 dark:text-white',
                        right: 'gap-2',
                    }"
                >
                    <template #leading>
                        <UDashboardSidebarCollapse
                            v-if="sidebarCollapsed"
                            color="neutral"
                            variant="outline"
                            size="xs"
                            square
                            aria-label="Expand sidebar"
                            class="touch-target hidden text-neutral-500 hover:text-neutral-950 lg:inline-flex dark:text-neutral-400 dark:hover:text-white"
                        />
                    </template>

                    <template #title>
                        <div class="flex min-w-0 items-center gap-3">
                            <slot name="title-prefix" />
                            <h1
                                class="truncate text-[17px]/6 font-semibold tracking-tight text-neutral-950 sm:text-[18px]/6 dark:text-white"
                            >
                                {{ props.title }}
                            </h1>
                            <span
                                v-if="headerMeta"
                                class="text-micro text-trim hidden shrink-0 whitespace-nowrap tabular-nums text-neutral-500 sm:inline dark:text-neutral-400"
                            >
                                {{ headerMeta }}
                            </span>
                        </div>
                    </template>

                    <template #right>
                        <slot name="controls" />

                        <UTooltip
                            v-if="props.showAutoRefresh"
                            :text="
                                props.autoRefresh
                                    ? 'Auto-refresh every 30s (on)'
                                    : 'Auto-refresh every 30s (off)'
                            "
                        >
                            <UButton
                                color="neutral"
                                variant="outline"
                                size="sm"
                                :aria-pressed="props.autoRefresh"
                                :class="
                                    props.autoRefresh
                                        ? undefined
                                        : 'text-neutral-500 dark:text-neutral-400'
                                "
                                @click="emit('update:autoRefresh', !props.autoRefresh)"
                            >
                                <span
                                    class="size-1.5 shrink-0 rounded-full"
                                    :class="
                                        props.autoRefresh
                                            ? 'bg-emerald-500'
                                            : 'bg-neutral-300 dark:bg-neutral-600'
                                    "
                                />
                                <span class="text-trim">Auto-refresh</span>
                            </UButton>
                        </UTooltip>

                        <UTooltip v-if="!props.hideRefresh" :text="refreshTooltip">
                            <UButton
                                icon="i-ph-arrows-clockwise"
                                color="neutral"
                                variant="outline"
                                size="sm"
                                square
                                aria-label="Refresh"
                                :disabled="props.loading"
                                class="touch-target"
                                :ui="{ leadingIcon: props.loading ? 'animate-spin' : '' }"
                                @click="emit('refresh')"
                            />
                        </UTooltip>
                    </template>
                </UDashboardNavbar>

                <UProgress
                    v-if="showProgressBar"
                    size="2xs"
                    color="neutral"
                    animation="carousel"
                    aria-hidden="true"
                    class="pointer-events-none absolute inset-x-0 bottom-0 z-10"
                    :ui="{ base: 'rounded-none bg-transparent' }"
                />
            </div>
        </template>

        <template #body>
            <div
                :class="
                    props.flush
                        ? 'flex min-h-full w-full shrink-0 flex-col *:shrink-0'
                        : 'flex min-h-full w-full shrink-0 flex-col px-5 py-5 sm:px-6 sm:py-6 *:shrink-0'
                "
            >
                <slot />
            </div>
        </template>
    </UDashboardPanel>
</template>
