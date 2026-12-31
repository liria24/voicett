<script setup lang="ts">
import type { SegmentedOption } from "~~/shared/types/dashboard";
import type {
    AdminPresenceResponse,
    BotActivityType,
    BotOnlineStatus,
    BotPresenceUpdatePayload,
} from "~~/shared/types/voicett";
import { MAX_BOT_PRESENCE_TEXT_LEN, sanitizePresenceText } from "~~/shared/utils/presence-text";
import { countCodePoints } from "~~/shared/utils/text";

const props = withDefaults(
    defineProps<{
        data: AdminPresenceResponse | null;
        loading: boolean;
        saving: boolean;
        resetting: boolean;
        syncVersion?: number;
        errorMessage?: string | null;
        warningMessage?: string | null;
        successMessage?: string | null;
    }>(),
    {
        syncVersion: 0,
        errorMessage: null,
        warningMessage: null,
        successMessage: null,
    },
);

const emit = defineEmits<{
    save: [payload: BotPresenceUpdatePayload];
    reset: [];
}>();

const statusOptions: readonly SegmentedOption<BotOnlineStatus>[] = [
    { value: "online", label: "Online", dotClass: "bg-emerald-500" },
    { value: "idle", label: "Idle", dotClass: "bg-amber-500" },
    { value: "dnd", label: "Do Not Disturb", dotClass: "bg-rose-500" },
    { value: "invisible", label: "Invisible", dotClass: "bg-neutral-400 dark:bg-neutral-600" },
];

const activityTypeOptions: { label: string; value: BotActivityType }[] = [
    { label: "Custom status", value: "custom" },
    { label: "Playing", value: "playing" },
    { label: "Listening to", value: "listening" },
    { label: "Watching", value: "watching" },
    { label: "Competing in", value: "competing" },
    { label: "None (hide activity)", value: "none" },
];

const status = ref<BotOnlineStatus>("online");
const activityType = ref<BotActivityType>("custom");
const activityText = ref<string>("");
const rememberedText = ref<string>("");
const hydrated = ref(false);

function hydrateFromServer(source: AdminPresenceResponse | null): void {
    if (!source) {
        return;
    }
    status.value = source.presence.status;
    activityType.value = source.presence.activity_type;
    activityText.value = source.presence.activity_text;
    rememberedText.value = source.presence.activity_text;
    hydrated.value = true;
}

const sanitizedText = computed(() =>
    activityType.value === "none" ? "" : sanitizePresenceText(activityText.value),
);

const normalizedDraft = computed<BotPresenceUpdatePayload>(() => {
    const text = sanitizedText.value;
    if (activityType.value === "none" || text === "") {
        return {
            status: status.value,
            activity_type: "none",
            activity_text: "",
        };
    }
    return {
        status: status.value,
        activity_type: activityType.value,
        activity_text: text,
    };
});

const textLength = computed(() => countCodePoints(sanitizedText.value));
const isOverLimit = computed(() => textLength.value > MAX_BOT_PRESENCE_TEXT_LEN);

const isDirty = computed(() => {
    const current = props.data?.presence;
    if (!current || !hydrated.value) {
        return false;
    }
    const next = normalizedDraft.value;
    return (
        next.status !== current.status ||
        next.activity_type !== current.activity_type ||
        next.activity_text !== current.activity_text
    );
});

// Preserve unsaved edits during passive background SWR refreshes; only auto-hydrate
// on initial mount or when the form is clean.
watch(
    () => props.data,
    (next) => {
        if (!next) {
            return;
        }
        if (!hydrated.value || !isDirty.value) {
            hydrateFromServer(next);
        }
    },
    { immediate: true },
);

// Explicit save, reset, or manual refresh bumps syncVersion to force re-hydration.
watch(
    () => props.syncVersion,
    () => {
        hydrateFromServer(props.data);
    },
);

watch(activityType, (next, prev) => {
    if (next === "none") {
        if (activityText.value.trim()) {
            rememberedText.value = activityText.value;
        }
        activityText.value = "";
    } else if (prev === "none" && !activityText.value.trim() && rememberedText.value.trim()) {
        activityText.value = rememberedText.value;
    }
});

const isBusy = computed(() => props.saving || props.resetting);
const isDisabled = computed(() => isBusy.value || !props.data);
const canSave = computed(
    () => props.data !== null && isDirty.value && !isOverLimit.value && !isBusy.value,
);
const canReset = computed(() => props.data !== null && !props.data.is_default && !isBusy.value);

const messagePlaceholder = computed(() => {
    if (activityType.value === "none") {
        return "Activity hidden (no status message shown)";
    }
    switch (activityType.value) {
        case "playing":
            return "VOICEVOX";
        case "listening":
            return "/join commands";
        case "watching":
            return "voice channels";
        case "competing":
            return "low-latency speech";
        default:
            return props.data?.default_presence.activity_text ?? "Let me in with /join";
    }
});

function handleClearMessage(): void {
    activityText.value = "";
    rememberedText.value = "";
    activityType.value = "none";
}

function handleDiscard(): void {
    hydrateFromServer(props.data);
}

function handleSubmit(): void {
    if (!canSave.value) {
        return;
    }
    emit("save", normalizedDraft.value);
}
</script>

<template>
    <div
        class="grid flex-1 grid-cols-1 xl:grid-cols-[minmax(0,1fr)_22rem] xl:divide-x xl:divide-neutral-200 dark:xl:divide-neutral-800"
    >
        <form class="flex flex-col justify-between p-5 sm:p-6" @submit.prevent="handleSubmit">
            <div class="space-y-5">
                <div class="flex flex-wrap items-baseline justify-between gap-2">
                    <div>
                        <h2 class="text-[15px]/6 font-semibold text-neutral-950 dark:text-white">
                            Bot presence
                        </h2>
                        <p class="mt-0.5 text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                            Configure the Discord online status and activity line shown across all
                            servers.
                        </p>
                    </div>
                    <span class="text-micro text-neutral-500 dark:text-neutral-400">Discord</span>
                </div>

                <UAlert
                    v-if="props.errorMessage"
                    color="error"
                    variant="subtle"
                    icon="i-ph-warning-circle"
                    :description="props.errorMessage"
                />
                <UAlert
                    v-else-if="props.warningMessage"
                    color="warning"
                    variant="subtle"
                    icon="i-ph-warning"
                    title="Saved with pending Discord sync."
                    :description="props.warningMessage"
                />
                <UAlert
                    v-else-if="props.successMessage"
                    color="success"
                    variant="subtle"
                    icon="i-ph-check-circle"
                    :description="props.successMessage"
                />

                <UAlert
                    v-if="props.data && !props.data.discord_connected && !props.warningMessage"
                    color="warning"
                    variant="subtle"
                    icon="i-ph-plugs"
                    title="Discord gateway is currently offline."
                    description="Changes are still saved to the database and will apply automatically once the bot reconnects."
                />

                <div v-if="props.loading && !props.data" class="space-y-4" aria-hidden="true">
                    <USkeleton class="h-8 w-72 rounded-lg" />
                    <USkeleton class="h-8 w-full rounded-lg" />
                    <USkeleton class="h-8 w-full rounded-lg" />
                </div>

                <div v-else class="space-y-5">
                    <div>
                        <p
                            class="mb-2 text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                        >
                            Online status
                        </p>
                        <ResponsiveSegmentedControl
                            v-model="status"
                            :options="statusOptions"
                            label="Discord online status"
                            breakpoint="sm"
                            select-class="w-full"
                            :disabled="isDisabled"
                        />
                    </div>

                    <div class="grid grid-cols-1 gap-4 sm:grid-cols-[12rem_minmax(0,1fr)]">
                        <div>
                            <label
                                for="bot-presence-activity-type"
                                class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                            >
                                Activity type
                            </label>
                            <USelect
                                id="bot-presence-activity-type"
                                v-model="activityType"
                                :items="activityTypeOptions"
                                value-key="value"
                                label-key="label"
                                color="neutral"
                                variant="outline"
                                size="sm"
                                :disabled="isDisabled"
                                class="w-full"
                            />
                        </div>

                        <div>
                            <div class="mb-1.5 flex items-baseline justify-between gap-2">
                                <label
                                    for="bot-presence-message"
                                    class="block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                                >
                                    Status message
                                </label>
                                <span
                                    id="bot-presence-message-count"
                                    class="font-mono text-[12px]/4 tabular-nums"
                                    :class="
                                        isOverLimit
                                            ? 'font-medium text-rose-600 dark:text-rose-400'
                                            : 'text-neutral-500 dark:text-neutral-400'
                                    "
                                >
                                    {{ textLength }} / {{ MAX_BOT_PRESENCE_TEXT_LEN }}
                                </span>
                            </div>

                            <div class="flex items-center gap-2">
                                <UInput
                                    id="bot-presence-message"
                                    v-model="activityText"
                                    :placeholder="messagePlaceholder"
                                    :disabled="isDisabled || activityType === 'none'"
                                    :aria-invalid="isOverLimit ? 'true' : undefined"
                                    aria-describedby="bot-presence-message-help bot-presence-message-count"
                                    size="sm"
                                    class="min-w-0 flex-1"
                                />
                                <UButton
                                    v-if="activityType !== 'none' || activityText.length > 0"
                                    type="button"
                                    color="neutral"
                                    variant="outline"
                                    size="sm"
                                    :disabled="isDisabled"
                                    @click="handleClearMessage"
                                >
                                    Clear
                                </UButton>
                            </div>

                            <p
                                id="bot-presence-message-help"
                                class="mt-1.5 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                            >
                                Persisted across restarts and pushed live to Discord. Leave empty or
                                select None to hide the activity line.
                            </p>
                        </div>
                    </div>
                </div>
            </div>

            <div
                class="mt-6 flex flex-wrap items-center justify-between gap-3 border-t border-neutral-200 pt-4 dark:border-neutral-800"
            >
                <div class="flex flex-wrap items-center gap-2">
                    <UButton
                        type="button"
                        color="neutral"
                        variant="ghost"
                        size="sm"
                        icon="i-ph-arrow-counter-clockwise"
                        :loading="props.resetting"
                        :disabled="!canReset"
                        @click="emit('reset')"
                    >
                        Reset to default
                    </UButton>
                    <span
                        v-if="props.data"
                        class="hidden text-[12px]/4 text-neutral-500 sm:inline dark:text-neutral-400"
                    >
                        Default: {{ props.data.default_presence.activity_text }}
                    </span>
                </div>

                <div class="flex items-center gap-2">
                    <UButton
                        v-if="isDirty"
                        type="button"
                        color="neutral"
                        variant="ghost"
                        size="sm"
                        :disabled="isBusy"
                        @click="handleDiscard"
                    >
                        Discard
                    </UButton>
                    <UButton
                        type="submit"
                        color="primary"
                        variant="solid"
                        size="sm"
                        :loading="props.saving"
                        :disabled="!canSave"
                    >
                        Save &amp; apply
                    </UButton>
                </div>
            </div>
        </form>

        <div
            class="border-t border-neutral-200 bg-neutral-50/50 p-4 sm:p-6 xl:border-t-0 dark:border-neutral-800 dark:bg-neutral-900/30"
        >
            <div class="xl:sticky xl:top-6">
                <AdminSettingsPresencePreview
                    :status="normalizedDraft.status"
                    :activity-type="normalizedDraft.activity_type"
                    :activity-text="normalizedDraft.activity_text"
                    :is-default="Boolean(props.data?.is_default)"
                    :discord-connected="Boolean(props.data?.discord_connected)"
                    :pending-sync="Boolean(props.data?.pending_sync)"
                    :dirty="isDirty"
                    :updated-at="props.data?.updated_at"
                    :loading="props.loading && !props.data"
                />
            </div>
        </div>
    </div>
</template>
