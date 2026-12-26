<script setup lang="ts">
import type { BotActivityType, BotOnlineStatus } from "~~/shared/types/voicett";
import { formatDateTime } from "~~/shared/utils/format";

const props = withDefaults(
    defineProps<{
        status: BotOnlineStatus;
        activityType: BotActivityType;
        activityText: string;
        isDefault: boolean;
        discordConnected: boolean;
        pendingSync: boolean;
        dirty?: boolean;
        updatedAt?: string;
        loading?: boolean;
    }>(),
    {
        dirty: false,
        updatedAt: undefined,
        loading: false,
    },
);

const { timeZone, timeZoneLabel } = useAdminTimeZone();

const statusMeta = computed<{ label: string; dotClass: string }>(() => {
    switch (props.status) {
        case "idle":
            return { label: "Idle", dotClass: "bg-amber-500" };
        case "dnd":
            return { label: "Do Not Disturb", dotClass: "bg-rose-500" };
        case "invisible":
            return { label: "Invisible", dotClass: "bg-neutral-400 dark:bg-neutral-600" };
        default:
            return { label: "Online", dotClass: "bg-emerald-500" };
    }
});

const trimmedText = computed(() => props.activityText.trim());
const isInvisible = computed(() => props.status === "invisible");

const activityPrefix = computed<string | null>(() => {
    if (props.activityType === "none" || !trimmedText.value) {
        return null;
    }
    switch (props.activityType) {
        case "playing":
            return "Playing";
        case "listening":
            return "Listening to";
        case "watching":
            return "Watching";
        case "competing":
            return "Competing in";
        default:
            return null;
    }
});

const hasVisibleActivity = computed(
    () => !isInvisible.value && props.activityType !== "none" && trimmedText.value.length > 0,
);

const syncState = computed<{ label: string; dotClass: string }>(() => {
    if (props.dirty) {
        return { label: "Unsaved draft", dotClass: "bg-amber-500" };
    }
    if (!props.discordConnected) {
        return { label: "Discord offline", dotClass: "bg-neutral-400 dark:bg-neutral-600" };
    }
    if (props.pendingSync) {
        return { label: "Pending sync", dotClass: "bg-amber-500" };
    }
    return { label: "Live on Discord", dotClass: "bg-emerald-500" };
});

const configLabel = computed(() => {
    if (props.dirty) {
        return props.isDefault ? "Default (edited)" : "Customized (unsaved)";
    }
    return props.isDefault ? "Default" : "Customized";
});

const updatedLabel = computed(() => {
    if (!props.updatedAt) {
        return "Factory default";
    }
    const formatted = formatDateTime(props.updatedAt, timeZone.value);
    return formatted ? `${formatted} ${timeZoneLabel.value}` : "Saved";
});
</script>

<template>
    <div
        class="rounded-xl border border-neutral-200 bg-neutral-50 p-4 dark:border-neutral-800 dark:bg-neutral-900/60"
    >
        <div class="mb-3 flex items-center justify-between gap-2">
            <span class="text-micro text-trim text-neutral-500 dark:text-neutral-400">
                Discord preview
            </span>
            <span
                class="inline-flex items-center gap-1.5 text-[12px]/4 text-neutral-600 dark:text-neutral-300"
            >
                <span
                    class="size-1.5 shrink-0 rounded-full"
                    :class="statusMeta.dotClass"
                    aria-hidden="true"
                />
                <span class="text-trim">{{ statusMeta.label }}</span>
            </span>
        </div>

        <div
            class="rounded-lg border border-neutral-200/90 bg-white px-3.5 py-3 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div v-if="props.loading" class="flex items-center gap-3" aria-hidden="true">
                <USkeleton class="size-9 shrink-0 rounded-full" />
                <div class="min-w-0 flex-1 space-y-2">
                    <USkeleton class="h-3.5 w-24 rounded" />
                    <USkeleton class="h-3 w-40 rounded" />
                </div>
            </div>

            <div
                v-else
                class="flex items-center gap-3"
                :class="isInvisible ? 'opacity-65' : undefined"
            >
                <div class="relative shrink-0">
                    <div
                        class="size-9 overflow-hidden rounded-full ring-1 ring-black/10 dark:ring-white/15"
                    >
                        <BrandIcon size="lg" />
                    </div>
                    <span
                        class="absolute -right-0.5 -bottom-0.5 size-3 rounded-full ring-2 ring-white dark:ring-neutral-950"
                        :class="statusMeta.dotClass"
                        aria-hidden="true"
                    />
                </div>

                <div class="min-w-0 flex-1">
                    <div class="flex items-center gap-1.5">
                        <span
                            class="truncate text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
                        >
                            voicett
                        </span>
                        <span
                            class="text-micro inline-flex items-center rounded bg-neutral-900 px-1.5 py-0.5 text-[10px]/3 font-semibold text-white dark:bg-neutral-100 dark:text-neutral-950"
                        >
                            APP
                        </span>
                    </div>

                    <p
                        v-if="isInvisible"
                        class="mt-0.5 text-[12px]/4 italic text-neutral-400 dark:text-neutral-500"
                    >
                        Appears offline · activity hidden
                    </p>
                    <p
                        v-else-if="hasVisibleActivity"
                        class="mt-0.5 truncate text-[12px]/4 text-neutral-600 dark:text-neutral-400"
                    >
                        <template v-if="activityPrefix">
                            <span class="font-medium text-neutral-700 dark:text-neutral-300">
                                {{ activityPrefix }}
                            </span>
                            {{ " " }}
                        </template>
                        <span>{{ trimmedText }}</span>
                    </p>
                    <p
                        v-else
                        class="mt-0.5 text-[12px]/4 italic text-neutral-400 dark:text-neutral-500"
                    >
                        No activity shown
                    </p>
                </div>
            </div>
        </div>

        <dl
            class="mt-3 space-y-1.5 border-t border-neutral-200/80 pt-3 text-[12px]/4 dark:border-neutral-800"
        >
            <div class="flex items-center justify-between gap-2">
                <dt class="text-neutral-500 dark:text-neutral-400">Sync</dt>
                <dd
                    class="inline-flex items-center gap-1.5 font-medium text-neutral-900 dark:text-neutral-100"
                >
                    <span
                        class="size-1.5 shrink-0 rounded-full"
                        :class="syncState.dotClass"
                        aria-hidden="true"
                    />
                    <span>{{ syncState.label }}</span>
                </dd>
            </div>
            <div class="flex items-center justify-between gap-2">
                <dt class="text-neutral-500 dark:text-neutral-400">Config</dt>
                <dd class="font-medium text-neutral-900 dark:text-neutral-100">
                    {{ configLabel }}
                </dd>
            </div>
            <div class="flex items-center justify-between gap-2">
                <dt class="text-neutral-500 dark:text-neutral-400">Updated</dt>
                <dd class="tabular-nums text-neutral-600 dark:text-neutral-300">
                    {{ updatedLabel }}
                </dd>
            </div>
        </dl>
    </div>
</template>
