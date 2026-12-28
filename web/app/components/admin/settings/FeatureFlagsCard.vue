<script setup lang="ts">
import type { SegmentedOption } from "~~/shared/types/dashboard";
import type {
    AdminFeatureFlagsResponse,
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

interface FlagDraft {
    enabled: boolean;
    rolloutPercentInput: string;
    rolloutScope: FeatureFlagRolloutScope;
    guildOverrides: Record<string, boolean>;
    userOverrides: Record<string, boolean>;
    newGuildId: string;
    newGuildEffect: OverrideEffect;
    guildInputError: string | null;
    newUserId: string;
    newUserEffect: OverrideEffect;
    userInputError: string | null;
}

const props = withDefaults(
    defineProps<{
        data: AdminFeatureFlagsResponse | null;
        loading: boolean;
        savingKey: string | null;
        resettingKey: string | null;
        syncVersion?: number;
        errorMessage?: string | null;
        successMessage?: string | null;
    }>(),
    {
        syncVersion: 0,
        errorMessage: null,
        successMessage: null,
    },
);

const emit = defineEmits<{
    save: [key: string, payload: FeatureFlagUpdatePayload];
    reset: [key: string];
}>();

const scopeOptions: readonly SegmentedOption<FeatureFlagRolloutScope>[] = [
    { value: "guild", label: "Guild" },
    { value: "user", label: "User" },
];

const effectOptions: Array<{ label: string; value: OverrideEffect }> = [
    { label: "Allow", value: "allow" },
    { label: "Deny", value: "deny" },
];

const drafts = reactive<Record<string, FlagDraft>>({});
const hydratedKeys = reactive<Record<string, boolean>>({});

function createDraftFromConfig(cfg: FeatureFlagConfig): FlagDraft {
    return {
        enabled: cfg.enabled,
        rolloutPercentInput: String(cfg.rollout_percent),
        rolloutScope: cfg.rollout_scope === "user" ? "user" : "guild",
        guildOverrides: { ...(cfg.guild_overrides ?? {}) },
        userOverrides: { ...(cfg.user_overrides ?? {}) },
        newGuildId: "",
        newGuildEffect: "allow",
        guildInputError: null,
        newUserId: "",
        newUserEffect: "allow",
        userInputError: null,
    };
}

function hydrateFlag(flag: FeatureFlagItem): void {
    drafts[flag.key] = createDraftFromConfig(flag.config);
    hydratedKeys[flag.key] = true;
}

function hydrateAllFromServer(source: AdminFeatureFlagsResponse | null, force: boolean): void {
    if (!source) {
        return;
    }
    for (const flag of source.flags) {
        if (force || !hydratedKeys[flag.key] || !isFlagDirty(flag)) {
            hydrateFlag(flag);
        }
    }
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

function getDraft(flag: FeatureFlagItem): FlagDraft {
    if (!drafts[flag.key]) {
        hydrateFlag(flag);
    }
    return drafts[flag.key]!;
}

function isFlagDirty(flag: FeatureFlagItem): boolean {
    const draft = drafts[flag.key];
    if (!draft || !hydratedKeys[flag.key]) {
        return false;
    }
    const pct = parseRolloutPercent(draft.rolloutPercentInput);
    if (pct === null) {
        return true;
    }
    return (
        draft.enabled !== flag.config.enabled ||
        pct !== flag.config.rollout_percent ||
        draft.rolloutScope !== flag.config.rollout_scope ||
        !mapsEqual(draft.guildOverrides, flag.config.guild_overrides ?? {}) ||
        !mapsEqual(draft.userOverrides, flag.config.user_overrides ?? {})
    );
}

function isFlagBusy(key: string): boolean {
    return props.savingKey === key || props.resettingKey === key;
}

function isPercentInvalid(flag: FeatureFlagItem): boolean {
    const draft = getDraft(flag);
    return parseRolloutPercent(draft.rolloutPercentInput) === null;
}

function canSaveFlag(flag: FeatureFlagItem): boolean {
    return (
        !isFlagBusy(flag.key) &&
        isFlagDirty(flag) &&
        !isPercentInvalid(flag) &&
        Object.keys(getDraft(flag).guildOverrides).length <= MAX_OVERRIDES_PER_SCOPE &&
        Object.keys(getDraft(flag).userOverrides).length <= MAX_OVERRIDES_PER_SCOPE
    );
}

function canResetFlag(flag: FeatureFlagItem): boolean {
    return !flag.is_default && !isFlagBusy(flag.key);
}

function sortedEntries(map: Record<string, boolean>): Array<[string, boolean]> {
    return Object.entries(map).sort(([a], [b]) => a.localeCompare(b));
}

function setRolloutPreset(flag: FeatureFlagItem, pct: number): void {
    const draft = getDraft(flag);
    draft.rolloutPercentInput = String(pct);
}

function addOverride(flag: FeatureFlagItem, scope: FeatureFlagRolloutScope): void {
    const draft = getDraft(flag);
    const isGuild = scope === "guild";
    const id = (isGuild ? draft.newGuildId : draft.newUserId).trim();
    const targetMap = isGuild ? draft.guildOverrides : draft.userOverrides;
    const allow = (isGuild ? draft.newGuildEffect : draft.newUserEffect) === "allow";

    if (!SNOWFLAKE_RE.test(id)) {
        const msg = "Enter a valid 17–20 digit Discord Snowflake ID.";
        if (isGuild) {
            draft.guildInputError = msg;
        } else {
            draft.userInputError = msg;
        }
        return;
    }

    if (!(id in targetMap) && Object.keys(targetMap).length >= MAX_OVERRIDES_PER_SCOPE) {
        const msg = `Maximum ${MAX_OVERRIDES_PER_SCOPE} ${scope} overrides reached.`;
        if (isGuild) {
            draft.guildInputError = msg;
        } else {
            draft.userInputError = msg;
        }
        return;
    }

    targetMap[id] = allow;
    if (isGuild) {
        draft.newGuildId = "";
        draft.guildInputError = null;
    } else {
        draft.newUserId = "";
        draft.userInputError = null;
    }
}

function removeOverride(flag: FeatureFlagItem, scope: FeatureFlagRolloutScope, id: string): void {
    const draft = getDraft(flag);
    if (scope === "guild") {
        delete draft.guildOverrides[id];
        draft.guildInputError = null;
    } else {
        delete draft.userOverrides[id];
        draft.userInputError = null;
    }
}

function handleDiscard(flag: FeatureFlagItem): void {
    hydrateFlag(flag);
}

function handleSubmit(flag: FeatureFlagItem): void {
    if (!canSaveFlag(flag)) {
        return;
    }
    const draft = getDraft(flag);
    const pct = parseRolloutPercent(draft.rolloutPercentInput);
    if (pct === null) {
        return;
    }
    emit("save", flag.key, {
        enabled: draft.enabled,
        rollout_percent: pct,
        rollout_scope: draft.rolloutScope,
        guild_overrides: { ...draft.guildOverrides },
        user_overrides: { ...draft.userOverrides },
    });
}

function liveStatusLabel(flag: FeatureFlagItem): string {
    if (!flag.runtime_gate_active) {
        return "Host gate off";
    }
    if (!flag.config.enabled) {
        return "Paused";
    }
    const guildCount = Object.keys(flag.config.guild_overrides ?? {}).length;
    const userCount = Object.keys(flag.config.user_overrides ?? {}).length;
    const overrideCount = guildCount + userCount;
    if (flag.config.rollout_percent === 0 && overrideCount === 0) {
        return "0% rollout";
    }
    const parts = [`${flag.config.rollout_percent}% ${flag.config.rollout_scope}`];
    if (overrideCount > 0) {
        parts.push(`${overrideCount} override${overrideCount === 1 ? "" : "s"}`);
    }
    return parts.join(" · ");
}

function isLiveActive(flag: FeatureFlagItem): boolean {
    if (!flag.runtime_gate_active || !flag.config.enabled) {
        return false;
    }
    if (flag.config.rollout_percent > 0) {
        return true;
    }
    return (
        Object.values(flag.config.guild_overrides ?? {}).some(Boolean) ||
        Object.values(flag.config.user_overrides ?? {}).some(Boolean)
    );
}

function safeIdPrefix(key: string): string {
    return `flag-${key.replaceAll(/[^a-z0-9_-]/gi, "-")}`;
}

watch(
    () => props.data,
    (next) => {
        hydrateAllFromServer(next, false);
    },
    { immediate: true },
);

watch(
    () => props.syncVersion,
    () => {
        hydrateAllFromServer(props.data, true);
    },
);
</script>

<template>
    <AdminCard
        title="Feature flags"
        micro-subtitle="Runtime rollout"
        :meta="
            props.data
                ? `${props.data.flags.length} flag${props.data.flags.length === 1 ? '' : 's'}`
                : '-'
        "
    >
        <div class="space-y-4">
            <UAlert
                v-if="props.errorMessage"
                color="error"
                variant="subtle"
                icon="i-ph-warning-circle"
                :description="props.errorMessage"
            />

            <UAlert
                v-else-if="props.successMessage"
                color="success"
                variant="subtle"
                icon="i-ph-check-circle"
                :description="props.successMessage"
            />

            <div v-if="props.loading && !props.data" class="space-y-4" aria-hidden="true">
                <USkeleton class="h-6 w-52 rounded-lg" />
                <USkeleton class="h-10 w-full rounded-lg" />
                <USkeleton class="h-24 w-full rounded-lg" />
            </div>

            <AdminEmptyState
                v-else-if="!props.data || props.data.flags.length === 0"
                description="No runtime feature flags available."
                padding-class="py-6"
            />

            <div v-else class="divide-y divide-neutral-200 dark:divide-neutral-800">
                <form
                    v-for="flag in props.data.flags"
                    :key="flag.key"
                    class="space-y-5 py-5 first:pt-0 last:pb-0"
                    @submit.prevent="handleSubmit(flag)"
                >
                    <div class="flex flex-wrap items-start justify-between gap-3">
                        <div class="min-w-0 flex-1 space-y-1">
                            <div class="flex flex-wrap items-center gap-2">
                                <h3
                                    class="text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
                                >
                                    {{ flag.title }}
                                </h3>
                                <code
                                    class="font-id rounded-md border border-neutral-200 bg-neutral-50 px-1.5 py-0.5 text-[11px]/4 text-neutral-600 dark:border-neutral-800 dark:bg-neutral-900 dark:text-neutral-300"
                                >
                                    {{ flag.key }}
                                </code>
                                <span
                                    v-if="isFlagDirty(flag)"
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
                                :class="
                                    isLiveActive(flag)
                                        ? 'bg-emerald-500'
                                        : 'bg-neutral-300 dark:bg-neutral-700'
                                "
                                aria-hidden="true"
                            />
                            <span>{{ liveStatusLabel(flag) }}</span>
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

                    <div
                        class="rounded-lg border border-neutral-200 px-3.5 py-3 dark:border-neutral-800"
                    >
                        <UCheckbox
                            :id="`${safeIdPrefix(flag.key)}-enabled`"
                            v-model="getDraft(flag).enabled"
                            label="Enable feature flag (master switch)"
                            description="Uncheck to immediately pause this feature across all guilds and users, including explicit allow overrides."
                            :disabled="isFlagBusy(flag.key)"
                        />
                    </div>

                    <div class="grid grid-cols-1 gap-5 lg:grid-cols-2">
                        <div>
                            <p
                                class="mb-2 text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                            >
                                Rollout bucket scope
                            </p>
                            <ResponsiveSegmentedControl
                                v-model="getDraft(flag).rolloutScope"
                                :options="scopeOptions"
                                label="Rollout bucket scope"
                                breakpoint="sm"
                                select-class="w-full"
                                :disabled="isFlagBusy(flag.key)"
                            />
                            <p class="mt-1.5 text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                                Deterministic SHA-256 bucketing by
                                {{
                                    getDraft(flag).rolloutScope === "user" ? "user ID" : "guild ID"
                                }}
                                so assignment stays sticky across reconnects.
                            </p>
                        </div>

                        <div>
                            <div class="mb-1.5 flex items-baseline justify-between gap-2">
                                <label
                                    :for="`${safeIdPrefix(flag.key)}-percent`"
                                    class="block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                                >
                                    Rollout percentage
                                </label>
                                <span
                                    class="text-[12px]/4 tabular-nums"
                                    :class="
                                        isPercentInvalid(flag)
                                            ? 'font-medium text-rose-600 dark:text-rose-400'
                                            : 'text-neutral-500 dark:text-neutral-400'
                                    "
                                >
                                    0–100%
                                </span>
                            </div>

                            <div class="flex flex-wrap items-center gap-2">
                                <UInput
                                    :id="`${safeIdPrefix(flag.key)}-percent`"
                                    v-model="getDraft(flag).rolloutPercentInput"
                                    type="number"
                                    min="0"
                                    max="100"
                                    step="1"
                                    inputmode="numeric"
                                    size="sm"
                                    :disabled="isFlagBusy(flag.key)"
                                    :aria-invalid="isPercentInvalid(flag) ? 'true' : undefined"
                                    class="w-24 tabular-nums"
                                />

                                <div class="flex flex-wrap items-center gap-1.5">
                                    <UButton
                                        v-for="preset in ROLLOUT_PRESETS"
                                        :key="preset"
                                        type="button"
                                        size="xs"
                                        :color="
                                            parseRolloutPercent(
                                                getDraft(flag).rolloutPercentInput,
                                            ) === preset
                                                ? 'primary'
                                                : 'neutral'
                                        "
                                        :variant="
                                            parseRolloutPercent(
                                                getDraft(flag).rolloutPercentInput,
                                            ) === preset
                                                ? 'solid'
                                                : 'outline'
                                        "
                                        :disabled="isFlagBusy(flag.key)"
                                        @click="setRolloutPreset(flag, preset)"
                                    >
                                        {{ preset }}%
                                    </UButton>
                                </div>
                            </div>

                            <p
                                v-if="isPercentInvalid(flag)"
                                role="alert"
                                class="mt-1.5 text-[12px]/4 text-rose-600 dark:text-rose-400"
                            >
                                Enter a whole number from 0 to 100.
                            </p>
                            <p
                                v-else
                                class="mt-1.5 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                            >
                                At 0%, only explicit allow overrides match (zero hot-path overhead
                                when no overrides are active).
                            </p>
                        </div>
                    </div>

                    <div class="grid grid-cols-1 gap-5 lg:grid-cols-2">
                        <!-- Guild overrides -->
                        <div
                            class="space-y-3 rounded-lg border border-neutral-200 p-3.5 dark:border-neutral-800"
                        >
                            <div class="flex items-baseline justify-between gap-2">
                                <label
                                    :for="`${safeIdPrefix(flag.key)}-guild-id`"
                                    class="text-[13px]/5 font-medium text-neutral-900 dark:text-neutral-100"
                                >
                                    Guild overrides
                                </label>
                                <span
                                    class="text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                                >
                                    {{ Object.keys(getDraft(flag).guildOverrides).length }} /
                                    {{ MAX_OVERRIDES_PER_SCOPE }}
                                </span>
                            </div>

                            <div class="flex flex-wrap items-center gap-2">
                                <UInput
                                    :id="`${safeIdPrefix(flag.key)}-guild-id`"
                                    v-model="getDraft(flag).newGuildId"
                                    placeholder="Discord guild ID (17–20 digits)"
                                    size="sm"
                                    :disabled="isFlagBusy(flag.key)"
                                    :aria-invalid="
                                        getDraft(flag).guildInputError ? 'true' : undefined
                                    "
                                    class="font-id min-w-0 flex-1"
                                    @keydown.enter.prevent="addOverride(flag, 'guild')"
                                />
                                <USelect
                                    v-model="getDraft(flag).newGuildEffect"
                                    :items="effectOptions"
                                    value-key="value"
                                    label-key="label"
                                    color="neutral"
                                    variant="outline"
                                    size="sm"
                                    aria-label="Guild override effect"
                                    :disabled="isFlagBusy(flag.key)"
                                    class="w-24"
                                />
                                <UButton
                                    type="button"
                                    color="neutral"
                                    variant="outline"
                                    size="sm"
                                    :disabled="isFlagBusy(flag.key)"
                                    @click="addOverride(flag, 'guild')"
                                >
                                    Add
                                </UButton>
                            </div>

                            <p
                                v-if="getDraft(flag).guildInputError"
                                role="alert"
                                class="text-[12px]/4 text-rose-600 dark:text-rose-400"
                            >
                                {{ getDraft(flag).guildInputError }}
                            </p>

                            <ul
                                v-if="sortedEntries(getDraft(flag).guildOverrides).length > 0"
                                class="divide-y divide-neutral-100 dark:divide-neutral-900"
                            >
                                <li
                                    v-for="[id, allowed] in sortedEntries(
                                        getDraft(flag).guildOverrides,
                                    )"
                                    :key="`guild-${id}`"
                                    class="flex items-center justify-between gap-2 py-1.5 text-[13px]/5 first:pt-0 last:pb-0"
                                >
                                    <div class="flex min-w-0 items-center gap-2">
                                        <span
                                            class="size-1.5 shrink-0 rounded-full"
                                            :class="allowed ? 'bg-emerald-500' : 'bg-rose-500'"
                                            aria-hidden="true"
                                        />
                                        <span
                                            class="font-id truncate text-neutral-900 dark:text-neutral-100"
                                        >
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
                                        :aria-label="`Remove guild override ${id}`"
                                        :disabled="isFlagBusy(flag.key)"
                                        @click="removeOverride(flag, 'guild', id)"
                                    />
                                </li>
                            </ul>

                            <p v-else class="text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                                No guild overrides configured.
                            </p>
                        </div>

                        <!-- User overrides -->
                        <div
                            class="space-y-3 rounded-lg border border-neutral-200 p-3.5 dark:border-neutral-800"
                        >
                            <div class="flex items-baseline justify-between gap-2">
                                <label
                                    :for="`${safeIdPrefix(flag.key)}-user-id`"
                                    class="text-[13px]/5 font-medium text-neutral-900 dark:text-neutral-100"
                                >
                                    User overrides
                                </label>
                                <span
                                    class="text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                                >
                                    {{ Object.keys(getDraft(flag).userOverrides).length }} /
                                    {{ MAX_OVERRIDES_PER_SCOPE }}
                                </span>
                            </div>

                            <div class="flex flex-wrap items-center gap-2">
                                <UInput
                                    :id="`${safeIdPrefix(flag.key)}-user-id`"
                                    v-model="getDraft(flag).newUserId"
                                    placeholder="Discord user ID (17–20 digits)"
                                    size="sm"
                                    :disabled="isFlagBusy(flag.key)"
                                    :aria-invalid="
                                        getDraft(flag).userInputError ? 'true' : undefined
                                    "
                                    class="font-id min-w-0 flex-1"
                                    @keydown.enter.prevent="addOverride(flag, 'user')"
                                />
                                <USelect
                                    v-model="getDraft(flag).newUserEffect"
                                    :items="effectOptions"
                                    value-key="value"
                                    label-key="label"
                                    color="neutral"
                                    variant="outline"
                                    size="sm"
                                    aria-label="User override effect"
                                    :disabled="isFlagBusy(flag.key)"
                                    class="w-24"
                                />
                                <UButton
                                    type="button"
                                    color="neutral"
                                    variant="outline"
                                    size="sm"
                                    :disabled="isFlagBusy(flag.key)"
                                    @click="addOverride(flag, 'user')"
                                >
                                    Add
                                </UButton>
                            </div>

                            <p
                                v-if="getDraft(flag).userInputError"
                                role="alert"
                                class="text-[12px]/4 text-rose-600 dark:text-rose-400"
                            >
                                {{ getDraft(flag).userInputError }}
                            </p>

                            <ul
                                v-if="sortedEntries(getDraft(flag).userOverrides).length > 0"
                                class="divide-y divide-neutral-100 dark:divide-neutral-900"
                            >
                                <li
                                    v-for="[id, allowed] in sortedEntries(
                                        getDraft(flag).userOverrides,
                                    )"
                                    :key="`user-${id}`"
                                    class="flex items-center justify-between gap-2 py-1.5 text-[13px]/5 first:pt-0 last:pb-0"
                                >
                                    <div class="flex min-w-0 items-center gap-2">
                                        <span
                                            class="size-1.5 shrink-0 rounded-full"
                                            :class="allowed ? 'bg-emerald-500' : 'bg-rose-500'"
                                            aria-hidden="true"
                                        />
                                        <span
                                            class="font-id truncate text-neutral-900 dark:text-neutral-100"
                                        >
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
                                        :aria-label="`Remove user override ${id}`"
                                        :disabled="isFlagBusy(flag.key)"
                                        @click="removeOverride(flag, 'user', id)"
                                    />
                                </li>
                            </ul>

                            <p v-else class="text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                                User overrides take precedence over guild overrides and percentage
                                rollout.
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
                                :loading="props.resettingKey === flag.key"
                                :disabled="!canResetFlag(flag)"
                                @click="emit('reset', flag.key)"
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
                                v-if="isFlagDirty(flag)"
                                type="button"
                                color="neutral"
                                variant="ghost"
                                size="sm"
                                :disabled="isFlagBusy(flag.key)"
                                @click="handleDiscard(flag)"
                            >
                                Discard
                            </UButton>
                            <UButton
                                type="submit"
                                color="primary"
                                variant="solid"
                                size="sm"
                                :loading="props.savingKey === flag.key"
                                :disabled="!canSaveFlag(flag)"
                            >
                                Save &amp; apply
                            </UButton>
                        </div>
                    </div>
                </form>
            </div>
        </div>
    </AdminCard>
</template>
