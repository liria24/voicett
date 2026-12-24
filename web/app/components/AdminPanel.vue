<script setup lang="ts">
import { formatClockTime } from "~~/shared/utils/format";

const props = defineProps<{
    id: string;
    title: string;
    loading?: boolean;
    lastUpdated?: string;
    showAutoRefresh?: boolean;
    autoRefresh?: boolean;
}>();

const emit = defineEmits<{
    refresh: [];
    "update:autoRefresh": [value: boolean];
}>();

const { timeZone, timeZoneLabel } = useAdminTimeZone();
const refreshTooltip = computed(() => {
    const clock = formatClockTime(props.lastUpdated, timeZone.value);
    return clock ? `Refresh · Updated ${clock} ${timeZoneLabel.value}` : "Refresh";
});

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
    <UDashboardPanel :id="props.id" class="bg-neutral-50 dark:bg-black" :ui="{ body: 'p-0' }">
        <template #header>
            <div class="relative">
                <UDashboardNavbar
                    :title="props.title"
                    :ui="{
                        root: 'bg-white/90 backdrop-blur-md border-b border-neutral-200 dark:bg-black/90 dark:border-neutral-800 px-3 sm:px-6',
                        left: 'gap-1.5 sm:gap-2 min-w-0',
                        title: 'truncate text-[17px] font-semibold tracking-tight text-neutral-950 sm:text-[18px] dark:text-white',
                        right: 'gap-1.5 sm:gap-2',
                    }"
                >
                    <template #leading>
                        <UDashboardSidebarCollapse color="neutral" variant="ghost" size="sm" />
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
                                :variant="props.autoRefresh ? 'outline' : 'ghost'"
                                size="sm"
                                :aria-pressed="props.autoRefresh"
                                :class="
                                    props.autoRefresh
                                        ? 'bg-white dark:bg-neutral-950'
                                        : 'text-neutral-500 dark:text-neutral-400'
                                "
                                @click="emit('update:autoRefresh', !props.autoRefresh)"
                            >
                                <span
                                    class="h-1.5 w-1.5 shrink-0 rounded-full"
                                    :class="
                                        props.autoRefresh
                                            ? 'bg-emerald-500'
                                            : 'bg-neutral-300 dark:bg-neutral-600'
                                    "
                                />
                                <span>Auto-refresh</span>
                            </UButton>
                        </UTooltip>

                        <UTooltip :text="refreshTooltip">
                            <UButton
                                icon="i-ph-arrows-clockwise"
                                color="neutral"
                                variant="outline"
                                size="sm"
                                square
                                aria-label="Refresh"
                                :disabled="props.loading"
                                class="bg-white dark:bg-neutral-950"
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
            <div class="mx-auto w-full max-w-6xl px-4 py-6 sm:px-6">
                <slot />
            </div>
        </template>
    </UDashboardPanel>
</template>
