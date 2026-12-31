<script setup lang="ts">
import type {
    AdminBanCreatePayload,
    ModerationBanScope,
    ModerationBanStreamPlatform,
    ModerationBanTargetType,
} from "~~/shared/types/voicett";
import { countCodePoints } from "~~/shared/utils/text";

const MAX_BAN_REASON_RUNES = 300;

const open = defineModel<boolean>("open", { required: true });

const props = defineProps<{
    presetTargetType?: ModerationBanTargetType;
    presetSubjectKey?: string;
    presetScope?: ModerationBanScope;
    submitting: boolean;
    error: string | null;
}>();

const emit = defineEmits<{
    submit: [payload: AdminBanCreatePayload];
    "update:error": [value: string | null];
}>();

type InputMode = "subject_key" | "raw_id";
type DurationPreset = "permanent" | "24h" | "7d" | "30d";

const TARGET_TYPE_OPTIONS: Array<{ label: string; value: ModerationBanTargetType }> = [
    { label: "Discord user (du_)", value: "discord_user" },
    { label: "Discord guild (dg_)", value: "discord_guild" },
    { label: "Live TTS account (sa_)", value: "stream_account" },
    { label: "Livestream channel (sc_)", value: "stream_source" },
    { label: "Livestream viewer (sv_)", value: "stream_viewer" },
];

const PLATFORM_OPTIONS: Array<{ label: string; value: ModerationBanStreamPlatform }> = [
    { label: "Twitch", value: "twitch" },
    { label: "YouTube", value: "youtube" },
];

const DURATION_OPTIONS: Array<{ label: string; value: DurationPreset; seconds: number | null }> = [
    { label: "Permanent", value: "permanent", seconds: null },
    { label: "24 hours", value: "24h", seconds: 86_400 },
    { label: "7 days", value: "7d", seconds: 7 * 86_400 },
    { label: "30 days", value: "30d", seconds: 30 * 86_400 },
];

const targetType = ref<ModerationBanTargetType>("discord_user");
const inputMode = ref<InputMode>("subject_key");
const subjectValue = ref("");
const streamPlatform = ref<ModerationBanStreamPlatform>("twitch");
const scope = ref<ModerationBanScope>("all");
const duration = ref<DurationPreset>("permanent");
const reason = ref("");

const reasonLength = computed(() => countCodePoints(reason.value.trim()));
const isLockedPreset = computed(() => Boolean(props.presetSubjectKey));
const needsStreamPlatform = computed(
    () =>
        !isLockedPreset.value &&
        inputMode.value === "raw_id" &&
        (targetType.value === "stream_source" || targetType.value === "stream_viewer"),
);

const availableScopes = computed<Array<{ label: string; value: ModerationBanScope }>>(() => {
    switch (targetType.value) {
        case "discord_guild":
        case "discord_user":
            return [
                { label: "All features (TTS + /feedback)", value: "all" },
                { label: "/feedback only", value: "feedback" },
                { label: "TTS & commands only", value: "tts" },
            ];
        case "stream_viewer":
            return [
                { label: "TTS chat reading", value: "tts" },
                { label: "All livestream features", value: "all" },
            ];
        default:
            return [{ label: "All Live TTS & livestream features", value: "all" }];
    }
});

watch(targetType, () => {
    const allowed = availableScopes.value.map((opt) => opt.value);
    if (!allowed.includes(scope.value)) {
        scope.value = allowed[0] ?? "all";
    }
});

watch(
    [open, () => props.presetTargetType, () => props.presetSubjectKey, () => props.presetScope],
    ([isOpen]) => {
        if (!isOpen) {
            return;
        }
        targetType.value = props.presetTargetType ?? "discord_user";
        inputMode.value = "subject_key";
        subjectValue.value = props.presetSubjectKey ?? "";
        streamPlatform.value = "twitch";
        const allowed = availableScopes.value.map((opt) => opt.value);
        const requestedScope = props.presetScope ?? "all";
        scope.value = allowed.includes(requestedScope) ? requestedScope : (allowed[0] ?? "all");
        duration.value = "permanent";
        reason.value = "";
    },
    { immediate: true },
);

const subjectPlaceholder = computed(() => {
    if (inputMode.value === "subject_key") {
        switch (targetType.value) {
            case "discord_guild":
                return "dg_0123456789abcdef";
            case "discord_user":
                return "du_0123456789abcdef";
            case "stream_account":
                return "sa_0123456789abcdef";
            case "stream_source":
                return "sc_0123456789abcdef";
            case "stream_viewer":
                return "sv_0123456789abcdef";
        }
    }
    switch (targetType.value) {
        case "discord_guild":
        case "discord_user":
            return "Discord Snowflake ID (e.g. 123456789012345678)";
        case "stream_account":
            return "Live TTS account ID";
        case "stream_source":
            return streamPlatform.value === "twitch"
                ? "Twitch broadcaster user ID"
                : "YouTube channel ID (UC...) or video ID";
        case "stream_viewer":
            return streamPlatform.value === "twitch"
                ? "Twitch chatter user ID"
                : "YouTube author channel ID (UC...)";
    }
});

function handleSubmit(): void {
    const trimmed = subjectValue.value.trim();
    if (!trimmed) {
        emit(
            "update:error",
            inputMode.value === "subject_key"
                ? "Pseudonymous key is required."
                : "Raw ID is required.",
        );
        return;
    }
    if (reasonLength.value > MAX_BAN_REASON_RUNES) {
        emit("update:error", `Reason must be at most ${MAX_BAN_REASON_RUNES} characters.`);
        return;
    }

    const durOpt = DURATION_OPTIONS.find((d) => d.value === duration.value);
    const payload: AdminBanCreatePayload = {
        target_type: targetType.value,
        ...(isLockedPreset.value || inputMode.value === "subject_key"
            ? { subject_key: trimmed }
            : { raw_id: trimmed }),
        ...(needsStreamPlatform.value ? { platform: streamPlatform.value } : {}),
        scope: scope.value,
        ...(reason.value.trim() ? { reason: reason.value.trim() } : {}),
        ...(durOpt && durOpt.seconds !== null ? { duration_seconds: durOpt.seconds } : {}),
    };
    emit("submit", payload);
}
</script>

<template>
    <UModal
        v-model:open="open"
        :dismissible="!submitting"
        :close="{ disabled: submitting }"
        title="Add moderation ban"
        description="Restrict abusive Discord users, guilds, Live TTS accounts, livestream channels, or chat viewers."
    >
        <template #body>
            <div class="space-y-4">
                <UAlert
                    v-if="error"
                    color="error"
                    variant="subtle"
                    icon="i-ph-warning-circle"
                    :description="error"
                />

                <div
                    v-if="isLockedPreset"
                    class="rounded-lg border border-neutral-200 bg-neutral-50 px-3.5 py-2.5 dark:border-neutral-800 dark:bg-neutral-900/70"
                >
                    <p class="text-micro text-neutral-500 dark:text-neutral-400">
                        Target ({{ targetType.replace("_", " ") }})
                    </p>
                    <p
                        class="font-id mt-0.5 text-[13px]/5 font-medium text-neutral-950 dark:text-white"
                    >
                        {{ subjectValue }}
                    </p>
                </div>

                <template v-else>
                    <div>
                        <label
                            for="ban-target-type"
                            class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                        >
                            Target type
                        </label>
                        <USelect
                            id="ban-target-type"
                            v-model="targetType"
                            :items="TARGET_TYPE_OPTIONS"
                            value-key="value"
                            label-key="label"
                            color="neutral"
                            variant="outline"
                            size="sm"
                            class="w-full"
                            :disabled="submitting"
                        />
                    </div>

                    <div>
                        <label
                            for="ban-input-mode"
                            class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                        >
                            Identifier format
                        </label>
                        <USelect
                            id="ban-input-mode"
                            v-model="inputMode"
                            :items="[
                                {
                                    label: 'Pseudonymous key (dg_ / du_ / sa_ / sc_ / sv_)',
                                    value: 'subject_key',
                                },
                                {
                                    label: 'Raw platform ID (hashed immediately server-side)',
                                    value: 'raw_id',
                                },
                            ]"
                            value-key="value"
                            label-key="label"
                            color="neutral"
                            variant="outline"
                            size="sm"
                            class="w-full"
                            :disabled="submitting"
                        />
                    </div>

                    <div v-if="needsStreamPlatform">
                        <label
                            for="ban-stream-platform"
                            class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                        >
                            Livestream platform
                        </label>
                        <USelect
                            id="ban-stream-platform"
                            v-model="streamPlatform"
                            :items="PLATFORM_OPTIONS"
                            value-key="value"
                            label-key="label"
                            color="neutral"
                            variant="outline"
                            size="sm"
                            class="w-full"
                            :disabled="submitting"
                        />
                    </div>

                    <div>
                        <label
                            for="ban-subject-value"
                            class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                        >
                            {{
                                inputMode === "subject_key" ? "Pseudonymous key" : "Raw platform ID"
                            }}
                        </label>
                        <p
                            v-if="inputMode === 'raw_id'"
                            id="ban-raw-id-hint"
                            class="mb-1.5 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                        >
                            Hashed immediately via HMAC-SHA256 on the server; raw IDs are never
                            stored or logged.
                        </p>
                        <UInput
                            id="ban-subject-value"
                            v-model="subjectValue"
                            size="sm"
                            :placeholder="subjectPlaceholder"
                            :aria-describedby="
                                inputMode === 'raw_id' ? 'ban-raw-id-hint' : undefined
                            "
                            class="font-id w-full"
                            :disabled="submitting"
                        />
                    </div>
                </template>

                <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
                    <div>
                        <label
                            for="ban-scope"
                            class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                        >
                            Scope
                        </label>
                        <USelect
                            id="ban-scope"
                            v-model="scope"
                            :items="availableScopes"
                            value-key="value"
                            label-key="label"
                            color="neutral"
                            variant="outline"
                            size="sm"
                            class="w-full"
                            :disabled="submitting"
                        />
                    </div>

                    <div>
                        <label
                            for="ban-duration"
                            class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                        >
                            Duration
                        </label>
                        <USelect
                            id="ban-duration"
                            v-model="duration"
                            :items="DURATION_OPTIONS"
                            value-key="value"
                            label-key="label"
                            color="neutral"
                            variant="outline"
                            size="sm"
                            class="w-full"
                            :disabled="submitting"
                        />
                    </div>
                </div>

                <div>
                    <div class="mb-1.5 flex items-baseline justify-between gap-2">
                        <label
                            for="ban-reason"
                            class="block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                        >
                            Reason (optional, internal only)
                        </label>
                        <span
                            class="font-id text-[11px]/4 tabular-nums"
                            :class="
                                reasonLength > MAX_BAN_REASON_RUNES
                                    ? 'text-red-600 dark:text-red-400'
                                    : 'text-neutral-500 dark:text-neutral-400'
                            "
                        >
                            {{ reasonLength }} / {{ MAX_BAN_REASON_RUNES }}
                        </span>
                    </div>
                    <UTextarea
                        id="ban-reason"
                        v-model="reason"
                        size="sm"
                        :rows="3"
                        :maxlength="MAX_BAN_REASON_RUNES"
                        placeholder="e.g. Repeated /feedback spam or TTS flood abuse"
                        class="w-full"
                        :disabled="submitting"
                    />
                </div>
            </div>
        </template>

        <template #footer>
            <div class="flex w-full justify-end gap-2">
                <UButton
                    color="neutral"
                    variant="ghost"
                    size="sm"
                    label="Cancel"
                    :disabled="submitting"
                    @click="open = false"
                />
                <UButton
                    color="neutral"
                    variant="solid"
                    size="sm"
                    icon="i-ph-prohibit"
                    label="Apply ban"
                    :loading="submitting"
                    @click="handleSubmit"
                />
            </div>
        </template>
    </UModal>
</template>
