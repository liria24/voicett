<script setup lang="ts">
import type {
    AdminOfficialServerResponse,
    AdminOfficialServerUpdatePayload,
    OfficialServerChannelOption,
    OfficialServerChannelStatus,
    OfficialServerGuildOption,
} from "~~/shared/types/voicett";
import { formatDateTime, formatNumber } from "~~/shared/utils/format";

const NONE_CHANNEL = "__none__";
const ROLE_LABELS: Record<string, string> = {
    owner: "Owner",
    administrator: "Administrator",
    manage_guild: "Manage Server",
};

const props = withDefaults(
    defineProps<{
        data: AdminOfficialServerResponse | null;
        loading: boolean;
        inspecting: boolean;
        saving: boolean;
        resetting: boolean;
        testing: boolean;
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
    "inspect-guild": [guildId: string];
    save: [payload: AdminOfficialServerUpdatePayload];
    reset: [];
    "test-review": [];
}>();

const { timeZone } = useAdminTimeZone();

const selectedGuildId = ref<string>("");
const reviewChannelId = ref<string>(NONE_CHANNEL);
const announceChannelId = ref<string>(NONE_CHANNEL);
const autoCrosspost = ref<boolean>(true);
const hydrated = ref(false);

const pickerOpen = ref(false);
const confirmDisconnect = ref(false);

function toSelectValue(id: string | undefined): string {
    return id && id.trim().length > 0 ? id.trim() : NONE_CHANNEL;
}

function fromSelectValue(val: string): string {
    return val === NONE_CHANNEL ? "" : val.trim();
}

function hydrateFromServer(source: AdminOfficialServerResponse | null): void {
    if (!source) {
        return;
    }
    selectedGuildId.value = source.settings.guild_id || "";
    reviewChannelId.value = toSelectValue(source.settings.review_channel_id);
    announceChannelId.value = toSelectValue(source.settings.announce_channel_id);
    autoCrosspost.value = source.settings.auto_crosspost;
    confirmDisconnect.value = false;
    hydrated.value = true;
}

const isDirty = computed(() => {
    const current = props.data?.settings;
    if (!current || !hydrated.value) {
        return false;
    }
    return (
        selectedGuildId.value !== (current.guild_id || "") ||
        fromSelectValue(reviewChannelId.value) !== (current.review_channel_id || "") ||
        fromSelectValue(announceChannelId.value) !== (current.announce_channel_id || "") ||
        autoCrosspost.value !== current.auto_crosspost
    );
});

watch(
    [() => props.data, () => props.syncVersion],
    ([next, nextSync], [, prevSync]) => {
        if (!next) {
            return;
        }
        if (nextSync !== prevSync || !hydrated.value || !isDirty.value) {
            hydrateFromServer(next);
        }
    },
    { immediate: true },
);

const eligibleGuilds = computed(() => props.data?.eligible_guilds ?? []);

const activeGuild = computed<OfficialServerGuildOption | null>(() => {
    const gid = selectedGuildId.value;
    if (!gid) {
        return null;
    }
    const fromList = eligibleGuilds.value.find((g) => g.id === gid);
    if (fromList) {
        return fromList;
    }
    return props.data?.selected_guild?.id === gid ? props.data.selected_guild : null;
});

const channelsForSelectedGuild = computed<OfficialServerChannelOption[]>(() => {
    if (!props.data || !selectedGuildId.value) {
        return [];
    }
    if (props.data.inspected_guild_id && props.data.inspected_guild_id !== selectedGuildId.value) {
        return [];
    }
    return props.data.channels;
});

function formatChannelOptionLabel(ch: OfficialServerChannelOption, isAnnounce: boolean): string {
    const prefix = ch.type === "announcement" ? "[News] #" : "#";
    const base = ch.category_name
        ? `${ch.category_name} / ${prefix}${ch.name}`
        : `${prefix}${ch.name}`;
    const missing: string[] = [];
    if (!ch.can_view) {
        missing.push("View");
    }
    if (!ch.can_send) {
        missing.push("Send");
    }
    if (isAnnounce && ch.type === "announcement" && !ch.can_crosspost) {
        missing.push("Crosspost");
    }
    return missing.length > 0 ? `${base} (missing ${missing.join(", ")})` : base;
}

function buildChannelItems(
    selectedVal: string,
    isAnnounce: boolean,
    savedStatus: OfficialServerChannelStatus | undefined,
): Array<{ label: string; value: string }> {
    const items: Array<{ label: string; value: string }> = [
        { label: "None (disabled)", value: NONE_CHANNEL },
    ];
    const seen = new Set<string>();
    for (const ch of channelsForSelectedGuild.value) {
        seen.add(ch.id);
        items.push({ label: formatChannelOptionLabel(ch, isAnnounce), value: ch.id });
    }
    const currentVal = fromSelectValue(selectedVal);
    if (currentVal && !seen.has(currentVal)) {
        const knownName =
            savedStatus?.channel_id === currentVal && savedStatus.channel_name
                ? `#${savedStatus.channel_name}`
                : currentVal;
        items.push({ label: `${knownName} (saved)`, value: currentVal });
    }
    return items;
}

const reviewChannelItems = computed(() =>
    buildChannelItems(reviewChannelId.value, false, props.data?.readiness.review_channel),
);

const announceChannelItems = computed(() =>
    buildChannelItems(announceChannelId.value, true, props.data?.readiness.announce_channel),
);

function findSelectedChannel(selectVal: string): OfficialServerChannelOption | null {
    const id = fromSelectValue(selectVal);
    return id ? (channelsForSelectedGuild.value.find((ch) => ch.id === id) ?? null) : null;
}

const selectedReviewChannel = computed(() => findSelectedChannel(reviewChannelId.value));
const selectedAnnounceChannel = computed(() => findSelectedChannel(announceChannelId.value));

function formatRoleLabel(role: OfficialServerGuildOption["permission_role"]): string {
    return ROLE_LABELS[role] ?? "Configured";
}

function handlePickGuild(guild: OfficialServerGuildOption): void {
    const changed = selectedGuildId.value !== guild.id;
    selectedGuildId.value = guild.id;
    confirmDisconnect.value = false;
    if (changed) {
        if (props.data?.settings.guild_id === guild.id) {
            reviewChannelId.value = toSelectValue(props.data.settings.review_channel_id);
            announceChannelId.value = toSelectValue(props.data.settings.announce_channel_id);
        } else {
            reviewChannelId.value = NONE_CHANNEL;
            announceChannelId.value = NONE_CHANNEL;
        }
        emit("inspect-guild", guild.id);
    }
}

function handleDiscard(): void {
    hydrateFromServer(props.data);
    if (
        props.data?.settings.guild_id &&
        props.data.inspected_guild_id !== props.data.settings.guild_id
    ) {
        emit("inspect-guild", props.data.settings.guild_id);
    }
}

function handleSubmit(): void {
    if (!canSave.value) {
        return;
    }
    emit("save", {
        guild_id: selectedGuildId.value,
        review_channel_id: fromSelectValue(reviewChannelId.value),
        announce_channel_id: fromSelectValue(announceChannelId.value),
        auto_crosspost: autoCrosspost.value,
    });
}

const isBusy = computed(() => props.saving || props.resetting || props.testing);
const isDisabled = computed(() => isBusy.value || !props.data);
const canSave = computed(
    () => props.data !== null && selectedGuildId.value.length > 0 && isDirty.value && !isBusy.value,
);
const canDisconnect = computed(() => Boolean(props.data?.configured) && !isBusy.value);
const canTestReview = computed(
    () =>
        Boolean(props.data?.configured) &&
        Boolean(props.data?.settings.review_channel_id) &&
        Boolean(props.data?.discord_connected) &&
        !isDirty.value &&
        !isBusy.value,
);

interface ReadinessRow {
    label: string;
    detail: string;
    dotClass: string;
    note?: string;
}

function buildChannelReadinessRow(opts: {
    label: string;
    channelId: string;
    selected: OfficialServerChannelOption | null;
    saved: OfficialServerChannelStatus;
    unsetNote: string;
    savedReadyNote: string;
    formatSelected: (
        ch: OfficialServerChannelOption,
        missing: string[],
    ) => { detail: string; note: string };
}): ReadinessRow {
    if (!opts.channelId) {
        return {
            label: opts.label,
            detail: "Not set",
            dotClass: "bg-neutral-400 dark:bg-neutral-600",
            note: opts.unsetNote,
        };
    }
    if (opts.selected) {
        const missing: string[] = [];
        if (!opts.selected.can_view) {
            missing.push("View Channel");
        }
        if (!opts.selected.can_send) {
            missing.push("Send Messages");
        }
        const formatted = opts.formatSelected(opts.selected, missing);
        return {
            label: opts.label,
            detail: formatted.detail,
            dotClass: missing.length === 0 ? "bg-emerald-500" : "bg-amber-500",
            note: formatted.note,
        };
    }
    if (opts.saved.channel_id === opts.channelId) {
        return {
            label: opts.label,
            detail: opts.saved.channel_name ? `#${opts.saved.channel_name}` : opts.channelId,
            dotClass: opts.saved.ready ? "bg-emerald-500" : "bg-amber-500",
            note:
                opts.saved.warning ||
                (opts.saved.missing_permissions.length > 0
                    ? `Missing: ${opts.saved.missing_permissions.join(", ")}`
                    : opts.savedReadyNote),
        };
    }
    return {
        label: opts.label,
        detail: opts.channelId,
        dotClass: "bg-amber-500",
        note: "Channel not found in current server channel list.",
    };
}

const readinessRows = computed<ReadinessRow[]>(() => {
    const d = props.data;
    if (!d) {
        return [];
    }
    const rows: ReadinessRow[] = [
        {
            label: "Discord gateway",
            detail: d.discord_connected ? "Connected" : "Offline",
            dotClass: d.discord_connected ? "bg-emerald-500" : "bg-amber-500",
        },
        selectedGuildId.value
            ? (() => {
                  const joined = activeGuild.value?.bot_joined ?? d.readiness.guild_joined;
                  return {
                      label: "Official server",
                      detail: joined ? activeGuild.value?.name || "Joined" : "Bot not in server",
                      dotClass: joined ? "bg-emerald-500" : "bg-rose-500",
                  };
              })()
            : {
                  label: "Official server",
                  detail: "Not configured",
                  dotClass: "bg-neutral-400 dark:bg-neutral-600",
              },
        buildChannelReadinessRow({
            label: "Review channel",
            channelId: fromSelectValue(reviewChannelId.value),
            selected: selectedReviewChannel.value,
            saved: d.readiness.review_channel,
            unsetNote: "AI draft reviews and Gemini failure alerts will stay in Web Admin only.",
            savedReadyNote: "Ready for draft reviews and failure alerts.",
            formatSelected: (ch, missing) => ({
                detail: `#${ch.name}`,
                note:
                    missing.length > 0
                        ? `Missing bot permissions: ${missing.join(", ")}`
                        : "Ready for draft reviews and failure alerts.",
            }),
        }),
        buildChannelReadinessRow({
            label: "Announcement channel",
            channelId: fromSelectValue(announceChannelId.value),
            selected: selectedAnnounceChannel.value,
            saved: d.readiness.announce_channel,
            unsetNote: "Published updates will skip posting to Discord #announcements.",
            savedReadyNote: "Ready for release announcements.",
            formatSelected: (ch, missing) => {
                const isRegularTextWithCrosspost =
                    autoCrosspost.value && ch.type !== "announcement";
                return {
                    detail: ch.type === "announcement" ? `#${ch.name} (News)` : `#${ch.name}`,
                    note:
                        missing.length > 0
                            ? `Missing bot permissions: ${missing.join(", ")}`
                            : isRegularTextWithCrosspost
                              ? "Standard text channel. Crosspost runs only on Discord Announcement channels."
                              : autoCrosspost.value
                                ? "Ready with automatic crosspost enabled."
                                : "Ready (auto-crosspost disabled).",
                };
            },
        }),
    ];
    return rows;
});
</script>

<template>
    <div class="flex flex-1 flex-col">
        <form
            class="flex max-w-3xl flex-1 flex-col justify-between p-5 sm:p-6"
            @submit.prevent="handleSubmit"
        >
            <div class="space-y-6">
                <div class="flex flex-wrap items-baseline justify-between gap-2">
                    <div>
                        <h2 class="text-[15px]/6 font-semibold text-neutral-950 dark:text-white">
                            Official Discord server
                        </h2>
                        <p class="mt-0.5 text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                            Connect the support server used for owner draft reviews and public
                            release announcements.
                        </p>
                    </div>
                    <span class="text-micro text-neutral-500 dark:text-neutral-400">
                        Changelog delivery
                    </span>
                </div>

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
                    <USkeleton class="h-14 w-full rounded-lg" />
                    <USkeleton class="h-8 w-full rounded-lg" />
                    <USkeleton class="h-8 w-56 rounded-lg" />
                </div>

                <div v-else class="space-y-6">
                    <div
                        class="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-neutral-200 bg-neutral-50/70 px-3.5 py-3 dark:border-neutral-800 dark:bg-neutral-900/50"
                    >
                        <div v-if="activeGuild" class="flex min-w-0 items-center gap-3">
                            <UAvatar
                                :src="activeGuild.icon_url"
                                :alt="activeGuild.name"
                                size="md"
                            />
                            <div class="min-w-0">
                                <p
                                    class="truncate text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
                                >
                                    {{ activeGuild.name }}
                                </p>
                                <p
                                    class="mt-0.5 flex flex-wrap items-center gap-x-2 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                                >
                                    <code class="font-id">{{ activeGuild.id }}</code>
                                    <span aria-hidden="true">·</span>
                                    <span class="font-mono tabular-nums">
                                        {{ formatNumber(activeGuild.member_count) }} members
                                    </span>
                                    <span aria-hidden="true">·</span>
                                    <span>{{ formatRoleLabel(activeGuild.permission_role) }}</span>
                                </p>
                            </div>
                        </div>

                        <div v-else-if="selectedGuildId" class="min-w-0">
                            <p class="text-[14px]/5 font-semibold text-neutral-950 dark:text-white">
                                Server unavailable
                            </p>
                            <p class="mt-0.5 text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                                <code class="font-id">{{ selectedGuildId }}</code>
                            </p>
                        </div>

                        <div v-else class="min-w-0">
                            <p class="text-[14px]/5 font-medium text-neutral-950 dark:text-white">
                                No official server selected
                            </p>
                            <p class="mt-0.5 text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                                Select a Discord server where voicett is installed and you have
                                management permissions.
                            </p>
                        </div>

                        <div class="flex shrink-0 items-center gap-2">
                            <UButton
                                v-if="eligibleGuilds.length > 0"
                                type="button"
                                color="neutral"
                                variant="outline"
                                size="sm"
                                icon="i-ph-arrows-left-right"
                                :disabled="isDisabled"
                                @click="pickerOpen = true"
                            >
                                {{ selectedGuildId ? "Change server" : "Select server" }}
                            </UButton>
                            <UButton
                                v-else
                                to="/invite"
                                target="_blank"
                                external
                                color="neutral"
                                variant="outline"
                                size="sm"
                                trailing-icon="i-ph-arrow-up-right"
                            >
                                Invite bot
                            </UButton>
                        </div>
                    </div>

                    <div
                        v-if="selectedGuildId"
                        class="space-y-4 border-t border-neutral-200 pt-5 dark:border-neutral-800"
                    >
                        <div
                            v-if="props.inspecting"
                            class="grid grid-cols-1 gap-4 sm:grid-cols-2"
                            aria-hidden="true"
                        >
                            <USkeleton class="h-14 w-full rounded-lg" />
                            <USkeleton class="h-14 w-full rounded-lg" />
                        </div>

                        <div v-else class="grid grid-cols-1 gap-4 sm:grid-cols-2">
                            <div>
                                <label
                                    for="official-review-channel"
                                    class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                                >
                                    Review channel
                                </label>
                                <USelect
                                    id="official-review-channel"
                                    v-model="reviewChannelId"
                                    :items="reviewChannelItems"
                                    value-key="value"
                                    label-key="label"
                                    color="neutral"
                                    variant="outline"
                                    size="sm"
                                    :disabled="isDisabled"
                                    class="w-full"
                                />
                                <p
                                    class="mt-1.5 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                                >
                                    Receives AI draft cards with the owner-only Publish button and
                                    draft generation failure alerts.
                                </p>
                            </div>

                            <div>
                                <label
                                    for="official-announce-channel"
                                    class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                                >
                                    Announcement channel
                                </label>
                                <USelect
                                    id="official-announce-channel"
                                    v-model="announceChannelId"
                                    :items="announceChannelItems"
                                    value-key="value"
                                    label-key="label"
                                    color="neutral"
                                    variant="outline"
                                    size="sm"
                                    :disabled="isDisabled"
                                    class="w-full"
                                />
                                <p
                                    class="mt-1.5 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                                >
                                    Publishes Japanese release cards with an ephemeral English
                                    Translate button when a version ships.
                                </p>
                            </div>
                        </div>

                        <div class="pt-1">
                            <UCheckbox
                                v-model="autoCrosspost"
                                :disabled="isDisabled"
                                label="Automatically crosspost announcements"
                                description="Publishes messages to follower servers when the announcement channel is a Discord Announcement (News) channel."
                            />
                        </div>
                    </div>

                    <!-- Integrated Delivery Readiness -->
                    <section
                        v-if="readinessRows.length > 0"
                        class="space-y-3 border-t border-neutral-200 pt-5 dark:border-neutral-800"
                    >
                        <div class="flex flex-wrap items-baseline justify-between gap-2">
                            <h3 class="text-micro text-neutral-500 dark:text-neutral-400">
                                Delivery readiness
                            </h3>
                            <span
                                v-if="props.data?.settings.updated_at"
                                class="font-mono text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                            >
                                Saved {{ formatDateTime(props.data.settings.updated_at, timeZone) }}
                            </span>
                        </div>

                        <div
                            class="divide-y divide-neutral-100 rounded-lg border border-neutral-200 px-3.5 dark:divide-neutral-900 dark:border-neutral-800"
                        >
                            <div v-for="row in readinessRows" :key="row.label" class="py-2.5">
                                <div class="flex items-center justify-between gap-3">
                                    <span
                                        class="text-[13px]/5 text-neutral-600 dark:text-neutral-400"
                                    >
                                        {{ row.label }}
                                    </span>
                                    <span
                                        class="inline-flex min-w-0 items-center gap-1.5 text-[13px]/5 font-medium text-neutral-950 dark:text-white"
                                    >
                                        <span
                                            class="size-1.5 shrink-0 rounded-full"
                                            :class="row.dotClass"
                                            aria-hidden="true"
                                        />
                                        <span class="truncate">{{ row.detail }}</span>
                                    </span>
                                </div>
                                <p
                                    v-if="row.note"
                                    class="mt-1 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                                >
                                    {{ row.note }}
                                </p>
                            </div>
                        </div>
                    </section>
                </div>
            </div>

            <div
                class="mt-6 flex flex-wrap items-center justify-between gap-3 border-t border-neutral-200 pt-4 dark:border-neutral-800"
            >
                <div class="flex flex-wrap items-center gap-2">
                    <template v-if="canDisconnect">
                        <template v-if="confirmDisconnect">
                            <UButton
                                type="button"
                                color="error"
                                variant="solid"
                                size="sm"
                                :loading="props.resetting"
                                :disabled="props.saving || props.testing"
                                @click="emit('reset')"
                            >
                                Confirm disconnect
                            </UButton>
                            <UButton
                                type="button"
                                color="neutral"
                                variant="ghost"
                                size="sm"
                                :disabled="isBusy"
                                @click="confirmDisconnect = false"
                            >
                                Keep
                            </UButton>
                        </template>
                        <UButton
                            v-else
                            type="button"
                            color="neutral"
                            variant="ghost"
                            size="sm"
                            icon="i-ph-plugs"
                            :disabled="isBusy"
                            @click="confirmDisconnect = true"
                        >
                            Disconnect
                        </UButton>
                    </template>

                    <UButton
                        v-if="props.data?.configured"
                        type="button"
                        color="neutral"
                        variant="outline"
                        size="sm"
                        icon="i-ph-paper-plane-tilt"
                        :loading="props.testing"
                        :disabled="!canTestReview"
                        @click="emit('test-review')"
                    >
                        Test review channel
                    </UButton>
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
                        Save settings
                    </UButton>
                </div>
            </div>
        </form>

        <AdminSettingsOfficialServerPickerModal
            v-model:open="pickerOpen"
            :guilds="eligibleGuilds"
            :selected-guild-id="selectedGuildId"
            @select="handlePickGuild"
        />
    </div>
</template>
