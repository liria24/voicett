<script setup lang="ts">
import type {
    AdminOfficialServerResponse,
    AdminOfficialServerUpdatePayload,
    OfficialServerChannelOption,
    OfficialServerGuildOption,
} from "~~/shared/types/voicett";
import { formatDateTime, formatNumber } from "~~/shared/utils/format";

const NONE_CHANNEL = "__none__";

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
const guildSearch = ref("");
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

watch(
    () => props.syncVersion,
    () => {
        hydrateFromServer(props.data);
    },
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
    if (props.data?.selected_guild?.id === gid) {
        return props.data.selected_guild;
    }
    return null;
});

const filteredGuilds = computed(() => {
    const q = guildSearch.value.trim().toLowerCase();
    if (!q) {
        return eligibleGuilds.value;
    }
    return eligibleGuilds.value.filter((g) => g.name.toLowerCase().includes(q) || g.id.includes(q));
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

const reviewChannelItems = computed<Array<{ label: string; value: string }>>(() => {
    const items: Array<{ label: string; value: string }> = [
        { label: "None (disabled)", value: NONE_CHANNEL },
    ];
    const seen = new Set<string>();
    for (const ch of channelsForSelectedGuild.value) {
        seen.add(ch.id);
        items.push({ label: formatChannelOptionLabel(ch, false), value: ch.id });
    }
    const currentVal = fromSelectValue(reviewChannelId.value);
    if (currentVal && !seen.has(currentVal)) {
        const knownName =
            props.data?.readiness.review_channel.channel_id === currentVal &&
            props.data.readiness.review_channel.channel_name
                ? `#${props.data.readiness.review_channel.channel_name}`
                : currentVal;
        items.push({ label: `${knownName} (saved)`, value: currentVal });
    }
    return items;
});

const announceChannelItems = computed<Array<{ label: string; value: string }>>(() => {
    const items: Array<{ label: string; value: string }> = [
        { label: "None (disabled)", value: NONE_CHANNEL },
    ];
    const seen = new Set<string>();
    for (const ch of channelsForSelectedGuild.value) {
        seen.add(ch.id);
        items.push({ label: formatChannelOptionLabel(ch, true), value: ch.id });
    }
    const currentVal = fromSelectValue(announceChannelId.value);
    if (currentVal && !seen.has(currentVal)) {
        const knownName =
            props.data?.readiness.announce_channel.channel_id === currentVal &&
            props.data.readiness.announce_channel.channel_name
                ? `#${props.data.readiness.announce_channel.channel_name}`
                : currentVal;
        items.push({ label: `${knownName} (saved)`, value: currentVal });
    }
    return items;
});

const selectedReviewChannel = computed<OfficialServerChannelOption | null>(() => {
    const id = fromSelectValue(reviewChannelId.value);
    return id ? (channelsForSelectedGuild.value.find((ch) => ch.id === id) ?? null) : null;
});

const selectedAnnounceChannel = computed<OfficialServerChannelOption | null>(() => {
    const id = fromSelectValue(announceChannelId.value);
    return id ? (channelsForSelectedGuild.value.find((ch) => ch.id === id) ?? null) : null;
});

function formatRoleLabel(role: OfficialServerGuildOption["permission_role"]): string {
    switch (role) {
        case "owner":
            return "Owner";
        case "administrator":
            return "Administrator";
        case "manage_guild":
            return "Manage Server";
        default:
            return "Configured";
    }
}

function handlePickGuild(guild: OfficialServerGuildOption): void {
    const changed = selectedGuildId.value !== guild.id;
    selectedGuildId.value = guild.id;
    pickerOpen.value = false;
    guildSearch.value = "";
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

const readinessRows = computed<ReadinessRow[]>(() => {
    const d = props.data;
    if (!d) {
        return [];
    }
    const rows: ReadinessRow[] = [];

    rows.push({
        label: "Discord gateway",
        detail: d.discord_connected ? "Connected" : "Offline",
        dotClass: d.discord_connected ? "bg-emerald-500" : "bg-amber-500",
    });

    if (!selectedGuildId.value) {
        rows.push({
            label: "Official server",
            detail: "Not configured",
            dotClass: "bg-neutral-400 dark:bg-neutral-600",
        });
    } else {
        const joined = activeGuild.value?.bot_joined ?? d.readiness.guild_joined;
        rows.push({
            label: "Official server",
            detail: joined ? activeGuild.value?.name || "Joined" : "Bot not in server",
            dotClass: joined ? "bg-emerald-500" : "bg-rose-500",
        });
    }

    const revId = fromSelectValue(reviewChannelId.value);
    if (!revId) {
        rows.push({
            label: "Review channel",
            detail: "Not set",
            dotClass: "bg-neutral-400 dark:bg-neutral-600",
            note: "AI draft reviews and Gemini failure alerts will stay in Web Admin only.",
        });
    } else if (selectedReviewChannel.value) {
        const ch = selectedReviewChannel.value;
        const missing: string[] = [];
        if (!ch.can_view) {
            missing.push("View Channel");
        }
        if (!ch.can_send) {
            missing.push("Send Messages");
        }
        rows.push({
            label: "Review channel",
            detail: `#${ch.name}`,
            dotClass: missing.length === 0 ? "bg-emerald-500" : "bg-amber-500",
            note:
                missing.length > 0
                    ? `Missing bot permissions: ${missing.join(", ")}`
                    : "Ready for draft reviews and failure alerts.",
        });
    } else if (d.readiness.review_channel.channel_id === revId) {
        const st = d.readiness.review_channel;
        rows.push({
            label: "Review channel",
            detail: st.channel_name ? `#${st.channel_name}` : revId,
            dotClass: st.ready ? "bg-emerald-500" : "bg-amber-500",
            note:
                st.warning ||
                (st.missing_permissions.length > 0
                    ? `Missing: ${st.missing_permissions.join(", ")}`
                    : "Ready for draft reviews and failure alerts."),
        });
    } else {
        rows.push({
            label: "Review channel",
            detail: revId,
            dotClass: "bg-amber-500",
            note: "Channel not found in current server channel list.",
        });
    }

    const annId = fromSelectValue(announceChannelId.value);
    if (!annId) {
        rows.push({
            label: "Announcement channel",
            detail: "Not set",
            dotClass: "bg-neutral-400 dark:bg-neutral-600",
            note: "Published updates will skip posting to Discord #announcements.",
        });
    } else if (selectedAnnounceChannel.value) {
        const ch = selectedAnnounceChannel.value;
        const missing: string[] = [];
        if (!ch.can_view) {
            missing.push("View Channel");
        }
        if (!ch.can_send) {
            missing.push("Send Messages");
        }
        const isRegularTextWithCrosspost = autoCrosspost.value && ch.type !== "announcement";
        rows.push({
            label: "Announcement channel",
            detail: ch.type === "announcement" ? `#${ch.name} (News)` : `#${ch.name}`,
            dotClass: missing.length === 0 ? "bg-emerald-500" : "bg-amber-500",
            note:
                missing.length > 0
                    ? `Missing bot permissions: ${missing.join(", ")}`
                    : isRegularTextWithCrosspost
                      ? "Standard text channel. Crosspost runs only on Discord Announcement channels."
                      : autoCrosspost.value
                        ? "Ready with automatic crosspost enabled."
                        : "Ready (auto-crosspost disabled).",
        });
    } else if (d.readiness.announce_channel.channel_id === annId) {
        const st = d.readiness.announce_channel;
        rows.push({
            label: "Announcement channel",
            detail: st.channel_name ? `#${st.channel_name}` : annId,
            dotClass: st.ready ? "bg-emerald-500" : "bg-amber-500",
            note:
                st.warning ||
                (st.missing_permissions.length > 0
                    ? `Missing: ${st.missing_permissions.join(", ")}`
                    : "Ready for release announcements."),
        });
    } else {
        rows.push({
            label: "Announcement channel",
            detail: annId,
            dotClass: "bg-amber-500",
            note: "Channel not found in current server channel list.",
        });
    }

    return rows;
});
</script>

<template>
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

        <div class="grid grid-cols-1 gap-6 xl:grid-cols-[minmax(0,1fr)_22rem] xl:items-start">
            <form class="space-y-4" @submit.prevent="handleSubmit">
                <AdminCard title="Official Discord server" micro-subtitle="Changelog delivery">
                    <div v-if="props.loading && !props.data" class="space-y-4" aria-hidden="true">
                        <USkeleton class="h-14 w-full rounded-lg" />
                        <USkeleton class="h-8 w-full rounded-lg" />
                        <USkeleton class="h-8 w-56 rounded-lg" />
                    </div>

                    <div v-else class="space-y-5">
                        <div class="flex flex-wrap items-center justify-between gap-3">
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
                                        <span class="tabular-nums">
                                            {{ formatNumber(activeGuild.member_count) }} members
                                        </span>
                                        <span aria-hidden="true">·</span>
                                        <span>{{
                                            formatRoleLabel(activeGuild.permission_role)
                                        }}</span>
                                    </p>
                                </div>
                            </div>

                            <div v-else-if="selectedGuildId" class="min-w-0">
                                <p
                                    class="text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
                                >
                                    Server unavailable
                                </p>
                                <p
                                    class="mt-0.5 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                                >
                                    <code class="font-id">{{ selectedGuildId }}</code>
                                </p>
                            </div>

                            <div v-else class="min-w-0">
                                <p
                                    class="text-[14px]/5 font-medium text-neutral-950 dark:text-white"
                                >
                                    No official server selected
                                </p>
                                <p
                                    class="mt-0.5 text-[13px]/5 text-neutral-500 dark:text-neutral-400"
                                >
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
                            class="space-y-4 border-t border-neutral-100 pt-4 dark:border-neutral-900"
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
                                        Receives AI draft cards with the owner-only Publish button
                                        and draft generation failure alerts.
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
                    </div>
                </AdminCard>

                <div
                    class="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-neutral-200 bg-white px-4 py-3.5 sm:px-5 dark:border-neutral-800 dark:bg-neutral-950"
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

            <div class="xl:sticky xl:top-6">
                <AdminCard title="Delivery readiness">
                    <div v-if="props.loading && !props.data" class="space-y-3" aria-hidden="true">
                        <USkeleton class="h-10 w-full rounded-lg" />
                        <USkeleton class="h-10 w-full rounded-lg" />
                        <USkeleton class="h-10 w-full rounded-lg" />
                    </div>

                    <div v-else class="divide-y divide-neutral-100 dark:divide-neutral-900">
                        <div
                            v-for="row in readinessRows"
                            :key="row.label"
                            class="py-3 first:pt-0 last:pb-0"
                        >
                            <div class="flex items-center justify-between gap-3">
                                <span class="text-[13px]/5 text-neutral-600 dark:text-neutral-400">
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

                        <p
                            v-if="props.data?.settings.updated_at"
                            class="pt-3 text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            Saved {{ formatDateTime(props.data.settings.updated_at, timeZone) }}
                        </p>
                    </div>
                </AdminCard>
            </div>
        </div>

        <UModal
            v-model:open="pickerOpen"
            title="Select official Discord server"
            description="Only servers where voicett is currently installed and you hold Owner, Administrator, or Manage Server permissions are listed."
            :ui="{ content: 'max-w-lg' }"
        >
            <template #body>
                <div class="space-y-3">
                    <UInput
                        v-model="guildSearch"
                        icon="i-ph-magnifying-glass"
                        placeholder="Filter servers by name or ID..."
                        size="sm"
                        class="w-full"
                    />

                    <div
                        v-if="filteredGuilds.length === 0"
                        class="py-6 text-center text-[13px]/5 text-neutral-500 dark:text-neutral-400"
                    >
                        No matching servers found.
                    </div>

                    <ul
                        v-else
                        class="max-h-72 divide-y divide-neutral-100 overflow-y-auto dark:divide-neutral-900"
                    >
                        <li v-for="guild in filteredGuilds" :key="guild.id">
                            <button
                                type="button"
                                class="flex w-full cursor-pointer items-center justify-between gap-3 py-2.5 text-left transition-colors duration-150 hover:bg-neutral-50 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 dark:hover:bg-neutral-900/60 dark:focus-visible:outline-white"
                                @click="handlePickGuild(guild)"
                            >
                                <div class="flex min-w-0 items-center gap-3">
                                    <UAvatar :src="guild.icon_url" :alt="guild.name" size="sm" />
                                    <div class="min-w-0">
                                        <p
                                            class="truncate text-[13px]/5 font-medium text-neutral-950 dark:text-white"
                                        >
                                            {{ guild.name }}
                                        </p>
                                        <p
                                            class="flex items-center gap-x-2 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                                        >
                                            <code class="font-id">{{ guild.id }}</code>
                                            <span aria-hidden="true">·</span>
                                            <span>{{
                                                formatRoleLabel(guild.permission_role)
                                            }}</span>
                                        </p>
                                    </div>
                                </div>

                                <UIcon
                                    v-if="selectedGuildId === guild.id"
                                    name="i-ph-check"
                                    class="size-4 shrink-0 text-neutral-950 dark:text-white"
                                />
                            </button>
                        </li>
                    </ul>
                </div>
            </template>
        </UModal>
    </div>
</template>
