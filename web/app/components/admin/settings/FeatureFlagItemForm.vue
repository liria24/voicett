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

interface UnifiedOverrideRow {
    scope: FeatureFlagRolloutScope;
    id: string;
    allowed: boolean;
}

interface FlagDraft {
    enabled: boolean;
    rolloutPercentInput: string;
    rolloutScope: FeatureFlagRolloutScope;
    guildOverrides: Record<string, boolean>;
    userOverrides: Record<string, boolean>;
}

const SCOPE_OPTIONS: readonly SegmentedOption<FeatureFlagRolloutScope>[] = [
    { value: "guild", label: "Guild" },
    { value: "user", label: "User" },
];

const OVERRIDE_SCOPE_OPTIONS: Array<{ label: string; value: FeatureFlagRolloutScope }> = [
    { label: "User", value: "user" },
    { label: "Guild", value: "guild" },
];

const EFFECT_OPTIONS: Array<{ label: string; value: OverrideEffect }> = [
    { label: "Allow", value: "allow" },
    { label: "Deny", value: "deny" },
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
        guildOverrides: { ...(cfg.guild_overrides ?? {}) },
        userOverrides: { ...(cfg.user_overrides ?? {}) },
    };
}

const draft = reactive<FlagDraft>(createDraftFromConfig(props.flag.config));

const showAddOverride = ref(false);
const addScope = ref<FeatureFlagRolloutScope>("user");
const addEffect = ref<OverrideEffect>("allow");
const addId = ref("");
const addError = ref<string | null>(null);

function hydrateFromConfig(cfg: FeatureFlagConfig): void {
    Object.assign(draft, createDraftFromConfig(cfg));
    addId.value = "";
    addError.value = null;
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
const sliderPercent = computed<number>({
    get: () => parsedPercent.value ?? 0,
    set: (val: number) => {
        draft.rolloutPercentInput = String(Math.max(0, Math.min(100, Math.round(val))));
    },
});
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
        !mapsEqual(draft.guildOverrides, props.flag.config.guild_overrides ?? {}) ||
        !mapsEqual(draft.userOverrides, props.flag.config.user_overrides ?? {})
    );
});

const guildOverrideCount = computed(() => Object.keys(draft.guildOverrides).length);
const userOverrideCount = computed(() => Object.keys(draft.userOverrides).length);
const totalOverrideCount = computed(() => guildOverrideCount.value + userOverrideCount.value);

const canSave = computed(
    () =>
        !isBusy.value &&
        isDirty.value &&
        !isPercentInvalid.value &&
        guildOverrideCount.value <= MAX_OVERRIDES_PER_SCOPE &&
        userOverrideCount.value <= MAX_OVERRIDES_PER_SCOPE,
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

/**
 * Sorted by runtime evaluation precedence: User overrides first, then Guild overrides.
 */
const unifiedOverrides = computed<UnifiedOverrideRow[]>(() => {
    const userRows: UnifiedOverrideRow[] = Object.entries(draft.userOverrides)
        .sort(([a], [b]) => a.localeCompare(b))
        .map(([id, allowed]) => ({ scope: "user", id, allowed }));
    const guildRows: UnifiedOverrideRow[] = Object.entries(draft.guildOverrides)
        .sort(([a], [b]) => a.localeCompare(b))
        .map(([id, allowed]) => ({ scope: "guild", id, allowed }));
    return [...userRows, ...guildRows];
});

function handleAddOverride(): void {
    const id = addId.value.trim();
    if (!SNOWFLAKE_RE.test(id)) {
        addError.value = "Enter a valid 17–20 digit Discord Snowflake ID.";
        return;
    }
    const targetMap = addScope.value === "user" ? draft.userOverrides : draft.guildOverrides;
    if (!(id in targetMap) && Object.keys(targetMap).length >= MAX_OVERRIDES_PER_SCOPE) {
        addError.value = `Maximum ${MAX_OVERRIDES_PER_SCOPE} ${addScope.value} overrides reached.`;
        return;
    }
    targetMap[id] = addEffect.value === "allow";
    addId.value = "";
    addError.value = null;
}

function removeOverride(scope: FeatureFlagRolloutScope, id: string): void {
    const targetMap = scope === "user" ? draft.userOverrides : draft.guildOverrides;
    delete targetMap[id];
    addError.value = null;
}

function handleSubmit(): void {
    if (!canSave.value || parsedPercent.value === null) {
        return;
    }
    emit("save", {
        enabled: draft.enabled,
        rollout_percent: parsedPercent.value,
        rollout_scope: draft.rolloutScope,
        guild_overrides: { ...draft.guildOverrides },
        user_overrides: { ...draft.userOverrides },
    });
}

watch([() => props.flag, () => props.syncVersion], ([nextFlag, nextSync], [, prevSync]) => {
    if (nextSync !== prevSync || !isDirty.value) {
        hydrateFromConfig(nextFlag.config);
    }
});
</script>

<template>
    <form class="flex flex-1 flex-col justify-between p-4 sm:p-6" @submit.prevent="handleSubmit">
        <div class="space-y-6">
            <!-- Compact header + integrated master switch -->
            <div class="flex flex-wrap items-start justify-between gap-4">
                <div class="min-w-0 flex-1 space-y-1">
                    <div class="flex flex-wrap items-center gap-2">
                        <h3 class="text-[15px]/6 font-semibold text-neutral-950 dark:text-white">
                            {{ flag.title }}
                        </h3>
                        <code
                            class="font-id rounded-md border border-neutral-200 bg-neutral-50 px-1.5 py-0.5 text-[11px]/4 text-neutral-600 dark:border-neutral-800 dark:bg-neutral-900 dark:text-neutral-300"
                        >
                            {{ flag.key }}
                        </code>
                        <span
                            class="inline-flex items-center gap-1.5 text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            <span
                                class="size-1.5 shrink-0 rounded-full"
                                :class="
                                    isLiveActive
                                        ? 'bg-emerald-500'
                                        : 'bg-neutral-300 dark:bg-neutral-700'
                                "
                                aria-hidden="true"
                            />
                            <span>{{ liveStatusLabel }}</span>
                        </span>
                        <span
                            v-if="isDirty"
                            class="text-[12px]/4 font-medium text-amber-700 dark:text-amber-400"
                        >
                            · Unsaved
                        </span>
                    </div>
                    <p class="text-[13px]/5 text-neutral-600 dark:text-neutral-400">
                        {{ flag.description }}
                    </p>
                </div>

                <div
                    class="flex shrink-0 items-center gap-2.5 rounded-lg border border-neutral-200 bg-neutral-50/70 px-3 py-1.5 dark:border-neutral-800 dark:bg-neutral-900/50"
                >
                    <label
                        :for="`${idPrefix}-enabled`"
                        class="cursor-pointer text-[13px]/5 font-medium text-neutral-800 select-none dark:text-neutral-200"
                    >
                        {{ draft.enabled ? "Enabled" : "Paused" }}
                    </label>
                    <USwitch
                        :id="`${idPrefix}-enabled`"
                        v-model="draft.enabled"
                        color="primary"
                        size="sm"
                        :disabled="isBusy"
                        aria-label="Enable feature flag master switch"
                    />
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

            <!-- Compact unified Rollout control -->
            <div class="space-y-3 border-t border-neutral-200 pt-5 dark:border-neutral-800">
                <div class="flex flex-wrap items-center justify-between gap-2">
                    <div>
                        <label
                            :for="`${idPrefix}-percent`"
                            class="text-[13px]/5 font-semibold text-neutral-950 dark:text-white"
                        >
                            Percentage rollout
                        </label>
                        <p class="text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                            Deterministic SHA-256 bucketing by
                            {{ draft.rolloutScope === "user" ? "user ID" : "guild ID" }}.
                        </p>
                    </div>
                    <SegmentedControl
                        v-model="draft.rolloutScope"
                        :options="SCOPE_OPTIONS"
                        label="Rollout bucket scope"
                        size="xs"
                        :disabled="isBusy"
                    />
                </div>

                <div class="flex flex-wrap items-center gap-3">
                    <input
                        v-model.number="sliderPercent"
                        type="range"
                        min="0"
                        max="100"
                        step="1"
                        :disabled="isBusy"
                        aria-label="Rollout percentage slider"
                        class="h-1.5 min-w-36 flex-1 cursor-pointer accent-neutral-950 disabled:cursor-not-allowed disabled:opacity-50 dark:accent-white"
                    />

                    <div class="flex items-center gap-1.5">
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
                            class="w-18 tabular-nums"
                        />
                        <span class="text-[13px]/5 text-neutral-500 dark:text-neutral-400">%</span>
                    </div>

                    <div class="flex flex-wrap items-center gap-1">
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
                    class="text-[12px]/4 text-rose-600 dark:text-rose-400"
                >
                    Enter a whole number from 0 to 100.
                </p>
            </div>

            <!-- Compact unified Overrides section (User > Guild precedence) -->
            <div class="space-y-3 border-t border-neutral-200 pt-5 dark:border-neutral-800">
                <div class="flex flex-wrap items-center justify-between gap-2">
                    <div class="flex items-baseline gap-2">
                        <h4 class="text-[13px]/5 font-semibold text-neutral-950 dark:text-white">
                            Overrides
                        </h4>
                        <span
                            class="text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            {{ totalOverrideCount }} configured
                            <template v-if="totalOverrideCount > 0">
                                ({{ userOverrideCount }} user · {{ guildOverrideCount }} guild)
                            </template>
                        </span>
                    </div>

                    <UButton
                        type="button"
                        color="neutral"
                        variant="outline"
                        size="xs"
                        :icon="showAddOverride ? 'i-ph-x' : 'i-ph-plus'"
                        :disabled="isBusy"
                        @click="showAddOverride = !showAddOverride"
                    >
                        {{ showAddOverride ? "Close" : "Add override" }}
                    </UButton>
                </div>

                <div
                    v-if="showAddOverride"
                    class="space-y-2 rounded-lg border border-neutral-200 bg-neutral-50/70 p-3 dark:border-neutral-800 dark:bg-neutral-900/50"
                >
                    <div class="flex flex-wrap items-center gap-2">
                        <USelect
                            v-model="addScope"
                            :items="OVERRIDE_SCOPE_OPTIONS"
                            value-key="value"
                            label-key="label"
                            color="neutral"
                            variant="outline"
                            size="sm"
                            aria-label="Override target scope"
                            :disabled="isBusy"
                            class="w-24"
                        />
                        <USelect
                            v-model="addEffect"
                            :items="EFFECT_OPTIONS"
                            value-key="value"
                            label-key="label"
                            color="neutral"
                            variant="outline"
                            size="sm"
                            aria-label="Override effect"
                            :disabled="isBusy"
                            class="w-24"
                        />
                        <UInput
                            :id="`${idPrefix}-override-id`"
                            v-model="addId"
                            :placeholder="
                                addScope === 'user'
                                    ? 'Discord user ID (17–20 digits)'
                                    : 'Discord guild ID (17–20 digits)'
                            "
                            size="sm"
                            :disabled="isBusy"
                            :aria-invalid="addError ? 'true' : undefined"
                            class="font-id min-w-44 flex-1"
                            @keydown.enter.prevent="handleAddOverride"
                        />
                        <UButton
                            type="button"
                            color="primary"
                            variant="solid"
                            size="sm"
                            :disabled="isBusy"
                            @click="handleAddOverride"
                        >
                            Add
                        </UButton>
                    </div>
                    <p
                        v-if="addError"
                        role="alert"
                        class="text-[12px]/4 text-rose-600 dark:text-rose-400"
                    >
                        {{ addError }}
                    </p>
                </div>

                <ul
                    v-if="unifiedOverrides.length > 0"
                    class="divide-y divide-neutral-200/80 rounded-lg border border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800"
                >
                    <li
                        v-for="row in unifiedOverrides"
                        :key="`${row.scope}-${row.id}`"
                        class="flex items-center justify-between gap-2 px-3 py-2 text-[13px]/5"
                    >
                        <div class="flex min-w-0 items-center gap-2">
                            <span
                                class="size-1.5 shrink-0 rounded-full"
                                :class="row.allowed ? 'bg-emerald-500' : 'bg-rose-500'"
                                aria-hidden="true"
                            />
                            <span
                                class="text-micro shrink-0 rounded border border-neutral-200 bg-neutral-50 px-1.5 py-0.5 text-[10px]/3 text-neutral-600 dark:border-neutral-800 dark:bg-neutral-900 dark:text-neutral-300"
                            >
                                {{ row.scope }}
                            </span>
                            <span class="font-id truncate text-neutral-900 dark:text-neutral-100">
                                {{ row.id }}
                            </span>
                            <span
                                class="shrink-0 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                            >
                                {{ row.allowed ? "Allow" : "Deny" }}
                            </span>
                        </div>
                        <UButton
                            type="button"
                            color="neutral"
                            variant="ghost"
                            size="xs"
                            icon="i-ph-x"
                            square
                            :aria-label="`Remove ${row.scope} override ${row.id}`"
                            :disabled="isBusy"
                            @click="removeOverride(row.scope, row.id)"
                        />
                    </li>
                </ul>

                <p v-else class="text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                    No user or guild overrides configured. Evaluation order: Master switch -&gt;
                    User override -&gt; Guild override -&gt; Percentage rollout.
                </p>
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
