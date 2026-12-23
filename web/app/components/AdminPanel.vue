<script setup lang="ts">
const props = defineProps<{
    id: string;
    title: string;
    loading?: boolean;
    showAutoRefresh?: boolean;
    autoRefresh?: boolean;
    lastUpdated?: string;
}>();

const emit = defineEmits<{
    refresh: [];
    "update:autoRefresh": [value: boolean];
}>();

const isNavigating = ref(false);
const nuxtApp = useNuxtApp();

const stopStart = nuxtApp.hook("page:start", () => {
    isNavigating.value = true;
});
const stopFinish = nuxtApp.hook("page:finish", () => {
    isNavigating.value = false;
});

onBeforeUnmount(() => {
    stopStart();
    stopFinish();
});
</script>

<template>
    <UDashboardPanel
        :id="props.id"
        class="bg-neutral-50 dark:bg-black"
        :ui="{ body: 'p-0' }"
    >
        <template #header>
            <div class="relative">
                <UDashboardNavbar
                    :title="props.title"
                    :ui="{
                        root: 'bg-white/90 backdrop-blur-md border-b border-neutral-200 dark:bg-black/90 dark:border-neutral-800 px-3 sm:px-6',
                        left: 'gap-1.5 sm:gap-2 min-w-0',
                        title: 'text-[17px] font-semibold tracking-[-0.025em] text-neutral-950 sm:text-[18px] dark:text-white',
                        right: 'gap-1.5 sm:gap-2',
                    }"
                >
                    <template #leading>
                        <UDashboardSidebarCollapse
                            color="neutral"
                            variant="ghost"
                            size="sm"
                        />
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

                        <span
                            v-if="props.lastUpdated"
                            class="hidden px-1 text-[13px] text-neutral-500 tabular-nums md:inline dark:text-neutral-400"
                        >
                            {{ props.lastUpdated }}
                        </span>

                        <UTooltip
                            :text="props.lastUpdated ? `Refresh (${props.lastUpdated})` : 'Refresh'"
                        >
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
                    v-if="isNavigating"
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
