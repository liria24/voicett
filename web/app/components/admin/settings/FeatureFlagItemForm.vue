<script setup lang="ts">
import type { SegmentedOption } from "~~/shared/types/dashboard";
import type {
    FeatureFlagConfig,
    FeatureFlagItem,
    FeatureFlagRolloutScope,
    FeatureFlagUpdatePayload,
} from "~~/shared/types/voicett";
import { formatRelativeTime } from "~~/shared/utils/format";

const SNOWFLAKE_RE = /^\d{17,20}$/;
const MAX_OVERRIDES_PER_SCOPE = 100;
const ROLLOUT_PRESETS = [0, 10, 25, 50, 100] as const;

type OverrideEffect = "allow" | "deny";

interface OverrideScopeDraft {
    entries: Record<string, boolean>;
    inputId: string;
    effect: OverrideEffect;
    error: string | null;
}

interface FlagDraft {
    enabled: boolean;
    rolloutPercentInput: string;
    rolloutScope: FeatureFlagRolloutScope;
    overrides: Record<FeatureFlagRolloutScope, OverrideScopeDraft>;
}

const SCOPE_OPTIONS: readonly SegmentedOption<FeatureFlagRolloutScope>[] = [
    { value: "guild", label: "Guild" },
    { value: "user", label: "User" },
];

const EFFECT_OPTIONS: Array<{ label: string; value: OverrideEffect }> = [
    { label: "Allow", value: "allow" },
    { label: "Deny", value: "deny" },
];

const OVERRIDE_PANELS: ReadonlyArray<{
    scope: FeatureFlagRolloutScope;
    heading: string;
    placeholder: string;
    selectAriaLabel: string;
    emptyText: string;
}> = [
    {
        scope: "guild",
        heading: "Guild overrides",
        placeholder: "Discord guild ID (17–20 digits)",
        selectAriaLabel: "Guild override effect",
        emptyText: "No guild overrides configured.",
    },
    {
        scope: "user",
        heading: "User overrides",
        placeholder: "Discord user ID (17–20 digits)",
        selectAriaLabel: "User override effect",
        emptyText: "User overrides take precedence over guild overrides and percentage rollout.",
    },
];

const props = defineProps<{
    flag: FeatureFlagItem;
    saving: boolean;
    resetting: boolean;
    syncVersion: number;
}>();

const emit = defineEmits<{
    save: [payload: FeatureFlagUpdatePayload];
    reset: [];
}>();

function createDraftFromConfig(cfg: FeatureFlagConfig): FlagDraft {
    return {
        enabled: cfg.enabled,
        rolloutPercentInput: String(cfg.rollout_percent),
        rolloutScope: cfg.rollout_scope === "user" ? "user" : "guild",
        overrides: {
            guild: {
                entries: { ...(cfg.guild_overrides ?? {}) },
                inputId: "",
                effect: "allow",
                error: null,
            },
            user: {
                entries: { ...(cfg.user_overrides ?? {}) },
                inputId: "",
                effect: "allow",
                error: null,
            },
        },
    };
}

const draft = reactive<FlagDraft>(createDraftFromConfig(props.flag.config));

function hydrateFromConfig(cfg: FeatureFlagConfig): void {
    Object.assign(draft, createDraftFromConfig(cfg));
}

function parseRolloutPercent(raw: string): number | null {
    const trimmed = raw.trim();
    if (!/^\d{1,3}$/.test(trimmed)) {
        return null;
    }
    const parsed = Number.parseInt(trimmed, 10);
    if (!Number.isInteger(parsed) || parsed < 0 || parsed > 100) {
        return null;
    }
    return parsed;
}

function mapsEqual(a: Record<string, boolean>, b: Record<string, boolean>): boolean {
    const aKeys = Object.keys(a);
    const bKeys = Object.keys(b);
    if (aKeys.length !== bKeys.length) {
        return false;
    }
    for (const k of aKeys) {
        if (a[k] !== b[k]) {
            return false;
        }
    }
    return true;
}

const idPrefix = computed(() => `flag-${props.flag.key.replaceAll(/[^a-z0-9_-]/gi, "-")}`);
const parsedPercent = computed(() => parseRolloutPercent(draft.rolloutPercentInput));
const isPercentInvalid = computed(() => parsedPercent.value === null);
const isBusy = computed(() => props.saving || props.resetting);

const isDirty = computed(() => {
    if (parsedPercent.value === null) {
        return true;
    }
    return (
        draft.enabled !== props.flag.config.enabled ||
        parsedPercent.value !== props.flag.config.rollout_percent ||
        draft.rolloutScope !== props.flag.config.rollout_scope ||
        !mapsEqual(draft.overrides.guild.entries, props.flag.config.guild_overrides ?? {}) ||
        !mapsEqual(draft.overrides.user.entries, props.flag.config.user_overrides ?? {})
    );
});

const canSave = computed(
    () =>
        !isBusy.value &&
        isDirty.value &&
        !isPercentInvalid.value &&
        Object.keys(draft.overrides.guild.entries).length <= MAX_OVERRIDES_PER_SCOPE &&
        Object.keys(draft.overrides.user.entries).length <= MAX_OVERRIDES_PER_SCOPE,
);

const canReset = computed(() => !props.flag.is_default && !isBusy.value);

const liveStatusLabel = computed(() => {
    const cfg = props.flag.config;
    if (!props.flag.runtime_gate_active) {
        return "Host gate off";
    }
    if (!cfg.enabled) {
        return "Paused";
    }
    const overrideCount =
        Object.keys(cfg.guild_overrides ?? {}).length +
        Object.keys(cfg.user_overrides ?? {}).length;
    if (cfg.rollout_percent === 0 && overrideCount === 0) {
        return "0% rollout";
    }
    const parts = [`${cfg.rollout_percent}% ${cfg.rollout_scope}`];
    if (overrideCount > 0) {
        parts.push(`${overrideCount} override${overrideCount === 1 ? "" : "s"}`);
    }
    return parts.join(" · ");
});

const isLiveActive = computed(() => {
    const cfg = props.flag.config;
    if (!props.flag.runtime_gate_active || !cfg.enabled) {
        return false;
    }
    if (cfg.rollout_percent > 0) {
        return true;
    }
    return (
        Object.values(cfg.guild_overrides ?? {}).some(Boolean) ||
        Object.values(cfg.user_overrides ?? {}).some(Boolean)
    );
});

function sortedEntries(map: Record<string, boolean>): Array<[string, boolean]> {
    return Object.entries(map).sort(([a], [b]) => a.localeCompare(b));
}

const sortedOverrides = computed<Record<FeatureFlagRolloutScope, Array<[string, boolean]>>>(() => ({
    guild: sortedEntries(draft.overrides.guild.entries),
    user: sortedEntries(draft.overrides.user.entries),
}));

function addOverride(scope: FeatureFlagRolloutScope): void {
    const panel = draft.overrides[scope];
    const id = panel.inputId.trim();
    if (!SNOWFLAKE_RE.test(id)) {
        panel.error = "Enter a valid 17–20 digit Discord Snowflake ID.";
        return;
    }
    if (!(id in panel.entries) && Object.keys(panel.entries).length >= MAX_OVERRIDES_PER_SCOPE) {
        panel.error = `Maximum ${MAX_OVERRIDES_PER_SCOPE} ${scope} overrides reached.`;
        return;
    }
    panel.entries[id] = panel.effect === "allow";
    panel.inputId = "";
    panel.error = null;
}

function removeOverride(scope: FeatureFlagRolloutScope, id: string): void {
    const panel = draft.overrides[scope];
    delete panel.entries[id];
    panel.error = null;
}

function handleSubmit(): void {
    if (!canSave.value || parsedPercent.value === null) {
        return;
    }
    emit("save", {
        enabled: draft.enabled,
        rollout_percent: parsedPercent.value,
        rollout_scope: draft.rolloutScope,
        guild_overrides: { ...draft.overrides.guild.entries },
        user_overrides: { ...draft.overrides.user.entries },
    });
}

watch([() => props.flag, () => props.syncVersion], ([nextFlag, nextSync], [, prevSync]) => {
    if (nextSync !== prevSync || !isDirty.value) {
        hydrateFromConfig(nextFlag.config);
    }
});
</script>

<template>
    <form class="space-y-5 py-5 first:pt-0 last:pb-0" @submit.prevent="handleSubmit">
        <div class="flex flex-wrap items-start justify-between gap-3">
            <div class="min-w-0 flex-1 space-y-1">
                <div class="flex flex-wrap items-center gap-2">
                    <h3 class="text-[14px]/5 font-semibold text-neutral-950 dark:text-white">
                        {{ flag.title }}
                    </h3>
                    <code
                        class="font-id rounded-md border border-neutral-200 bg-neutral-50 px-1.5 py-0.5 text-[11px]/4 text-neutral-600 dark:border-neutral-800 dark:bg-neutral-900 dark:text-neutral-300"
                    >
                        {{ flag.key }}
                    </code>
                    <span
                        v-if="isDirty"
                        class="text-[12px]/4 font-medium text-neutral-500 dark:text-neutral-400"
                    >
                        Unsaved draft
                    </span>
                </div>
                <p class="text-[13px]/5 text-neutral-600 dark:text-neutral-400">
                    {{ flag.description }}
                </p>
            </div>

            <div
                class="inline-flex shrink-0 items-center gap-1.5 rounded-full border border-neutral-200 px-2.5 py-1 text-[12px]/4 tabular-nums text-neutral-700 dark:border-neutral-800 dark:text-neutral-300"
            >
                <span
                    class="size-1.5 shrink-0 rounded-full"
                    :class="isLiveActive ? 'bg-emerald-500' : 'bg-neutral-300 dark:bg-neutral-700'"
                    aria-hidden="true"
                />
                <span>{{ liveStatusLabel }}</span>
            </div>
        </div>

        <UAlert
            v-if="!flag.runtime_gate_active"
            color="warning"
            variant="subtle"
            icon="i-ph-warning"
            title="Disabled by host configuration."
            :description="
                flag.runtime_gate_note ||
                'This flag is gated off by an environment variable on the bot process. Changes saved here will take effect once re-enabled on the host.'
            "
        />

        <div class="rounded-lg border border-neutral-200 px-3.5 py-3 dark:border-neutral-800">
            <UCheckbox
                :id="`${idPrefix}-enabled`"
                v-model="draft.enabled"
                label="Enable feature flag (master switch)"
                description="Uncheck to immediately pause this feature across all guilds and users, including explicit allow overrides."
                :disabled="isBusy"
            />
        </div>

        <div class="grid grid-cols-1 gap-5 lg:grid-cols-2">
            <div>
                <p class="mb-2 text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300">
                    Rollout bucket scope
                </p>
                <ResponsiveSegmentedControl
                    v-model="draft.rolloutScope"
                    :options="SCOPE_OPTIONS"
                    label="Rollout bucket scope"
                    breakpoint="sm"
                    select-class="w-full"
                    :disabled="isBusy"
                />
                <p class="mt-1.5 text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                    Deterministic SHA-256 bucketing by
                    {{ draft.rolloutScope === "user" ? "user ID" : "guild ID" }}
                    so assignment stays sticky across reconnects.
                </p>
            </div>

            <div>
                <div class="mb-1.5 flex items-baseline justify-between gap-2">
                    <label
                        :for="`${idPrefix}-percent`"
                        class="block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                    >
                        Rollout percentage
                    </label>
                    <span
                        class="text-[12px]/4 tabular-nums"
                        :class="
                            isPercentInvalid
                                ? 'font-medium text-rose-600 dark:text-rose-400'
                                : 'text-neutral-500 dark:text-neutral-400'
                        "
                    >
                        0–100%
                    </span>
                </div>

                <div class="flex flex-wrap items-center gap-2">
                    <UInput
                        :id="`${idPrefix}-percent`"
                        v-model="draft.rolloutPercentInput"
                        type="number"
                        min="0"
                        max="100"
                        step="1"
                        inputmode="numeric"
                        size="sm"
                        :disabled="isBusy"
                        :aria-invalid="isPercentInvalid ? 'true' : undefined"
                        class="w-24 tabular-nums"
                    />

                    <div class="flex flex-wrap items-center gap-1.5">
                        <UButton
                            v-for="preset in ROLLOUT_PRESETS"
                            :key="preset"
                            type="button"
                            size="xs"
                            :color="parsedPercent === preset ? 'primary' : 'neutral'"
                            :variant="parsedPercent === preset ? 'solid' : 'outline'"
                            :disabled="isBusy"
                            @click="draft.rolloutPercentInput = String(preset)"
                        >
                            {{ preset }}%
                        </UButton>
                    </div>
                </div>

                <p
                    v-if="isPercentInvalid"
                    role="alert"
                    class="mt-1.5 text-[12px]/4 text-rose-600 dark:text-rose-400"
                >
                    Enter a whole number from 0 to 100.
                </p>
                <p v-else class="mt-1.5 text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                    At 0%, only explicit allow overrides match (zero hot-path overhead when no
                    overrides are active).
                </p>
            </div>
        </div>

        <div class="grid grid-cols-1 gap-5 lg:grid-cols-2">
            <div
                v-for="panel in OVERRIDE_PANELS"
                :key="panel.scope"
                class="space-y-3 rounded-lg border border-neutral-200 p-3.5 dark:border-neutral-800"
            >
                <div class="flex items-baseline justify-between gap-2">
                    <label
                        :for="`${idPrefix}-${panel.scope}-id`"
                        class="text-[13px]/5 font-medium text-neutral-900 dark:text-neutral-100"
                    >
                        {{ panel.heading }}
                    </label>
                    <span class="text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400">
                        {{ Object.keys(draft.overrides[panel.scope].entries).length }} /
                        {{ MAX_OVERRIDES_PER_SCOPE }}
                    </span>
                </div>

                <div class="flex flex-wrap items-center gap-2">
                    <UInput
                        :id="`${idPrefix}-${panel.scope}-id`"
                        v-model="draft.overrides[panel.scope].inputId"
                        :placeholder="panel.placeholder"
                        size="sm"
                        :disabled="isBusy"
                        :aria-invalid="draft.overrides[panel.scope].error ? 'true' : undefined"
                        class="font-id min-w-0 flex-1"
                        @keydown.enter.prevent="addOverride(panel.scope)"
                    />
                    <USelect
                        v-model="draft.overrides[panel.scope].effect"
                        :items="EFFECT_OPTIONS"
                        value-key="value"
                        label-key="label"
                        color="neutral"
                        variant="outline"
                        size="sm"
                        :aria-label="panel.selectAriaLabel"
                        :disabled="isBusy"
                        class="w-24"
                    />
                    <UButton
                        type="button"
                        color="neutral"
                        variant="outline"
                        size="sm"
                        :disabled="isBusy"
                        @click="addOverride(panel.scope)"
                    >
                        Add
                    </UButton>
                </div>

                <p
                    v-if="draft.overrides[panel.scope].error"
                    role="alert"
                    class="text-[12px]/4 text-rose-600 dark:text-rose-400"
                >
                    {{ draft.overrides[panel.scope].error }}
                </p>

                <ul
                    v-if="sortedOverrides[panel.scope].length > 0"
                    class="divide-y divide-neutral-100 dark:divide-neutral-900"
                >
                    <li
                        v-for="[id, allowed] in sortedOverrides[panel.scope]"
                        :key="`${panel.scope}-${id}`"
                        class="flex items-center justify-between gap-2 py-1.5 text-[13px]/5 first:pt-0 last:pb-0"
                    >
                        <div class="flex min-w-0 items-center gap-2">
                            <span
                                class="size-1.5 shrink-0 rounded-full"
                                :class="allowed ? 'bg-emerald-500' : 'bg-rose-500'"
                                aria-hidden="true"
                            />
                            <span class="font-id truncate text-neutral-900 dark:text-neutral-100">
                                {{ id }}
                            </span>
                            <span
                                class="shrink-0 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                            >
                                {{ allowed ? "Allow" : "Deny" }}
                            </span>
                        </div>
                        <UButton
                            type="button"
                            color="neutral"
                            variant="ghost"
                            size="xs"
                            icon="i-ph-x"
                            square
                            :aria-label="`Remove ${panel.scope} override ${id}`"
                            :disabled="isBusy"
                            @click="removeOverride(panel.scope, id)"
                        />
                    </li>
                </ul>

                <p v-else class="text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                    {{ panel.emptyText }}
                </p>
            </div>
        </div>

        <div
            class="flex flex-wrap items-center justify-between gap-3 border-t border-neutral-100 pt-4 dark:border-neutral-900"
        >
            <div class="flex flex-wrap items-center gap-2">
                <UButton
                    type="button"
                    color="neutral"
                    variant="ghost"
                    size="sm"
                    icon="i-ph-arrow-counter-clockwise"
                    :loading="resetting"
                    :disabled="!canReset"
                    @click="emit('reset')"
                >
                    Reset to default
                </UButton>
                <span
                    v-if="flag.updated_at"
                    class="hidden text-[12px]/4 text-neutral-500 sm:inline dark:text-neutral-400"
                >
                    Updated {{ formatRelativeTime(flag.updated_at) }}
                </span>
                <span
                    v-else
                    class="hidden text-[12px]/4 text-neutral-500 sm:inline dark:text-neutral-400"
                >
                    Default: {{ flag.default_config.rollout_percent }}%
                    {{ flag.default_config.rollout_scope }}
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
                    @click="hydrateFromConfig(flag.config)"
                >
                    Discard
                </UButton>
                <UButton
                    type="submit"
                    color="primary"
                    variant="solid"
                    size="sm"
                    :loading="saving"
                    :disabled="!canSave"
                >
                    Save &amp; apply
                </UButton>
            </div>
        </div>
    </form>
</template>
