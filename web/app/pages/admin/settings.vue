<script setup lang="ts">
import type {
    AdminFeatureFlagsResponse,
    AdminOfficialServerResponse,
    AdminOfficialServerTestResponse,
    AdminOfficialServerUpdatePayload,
    AdminPresenceResponse,
    BotPresenceUpdatePayload,
    FeatureFlagUpdatePayload,
} from "~~/shared/types/voicett";

import { adminClientCache } from "~/utils/admin-cache";
import {
    ADMIN_CACHE_TTLS,
    ADMIN_DEDUP_KEYS,
    ADMIN_ENDPOINTS,
    readAdminResponseError,
} from "~/utils/admin-resources";

definePageMeta({
    auth: "user",
});

useHead({
    title: "Settings - voicett",
});

interface InitialSlicePayload<T> {
    data: T | null;
    failed: boolean;
}

const reqFetch = useRequestFetch();
const { handleAuthFailure, handleFetchError } = useAdminAuth();

const errorMessage = ref<string | null>(null);
const warningMessage = ref<string | null>(null);
const successMessage = ref<string | null>(null);
const saving = ref(false);
const resetting = ref(false);
const syncVersion = ref(0);
let stateRevision = 0;

const flagsErrorMessage = ref<string | null>(null);
const flagsSuccessMessage = ref<string | null>(null);
const savingFlagKey = ref<string | null>(null);
const resettingFlagKey = ref<string | null>(null);
const flagsSyncVersion = ref(0);
let flagsStateRevision = 0;

const officialErrorMessage = ref<string | null>(null);
const officialSuccessMessage = ref<string | null>(null);
const officialInspecting = ref(false);
const officialSaving = ref(false);
const officialResetting = ref(false);
const officialTesting = ref(false);
const officialSyncVersion = ref(0);
let officialStateRevision = 0;

async function fetchInitialSlice<T>(options: {
    isFresh: () => boolean;
    getCached: () => T | null;
    dedupKey: string;
    url: string;
}): Promise<InitialSlicePayload<T>> {
    if (options.isFresh()) {
        return { data: options.getCached(), failed: false };
    }
    try {
        const data = await adminClientCache.dedup(options.dedupKey, () => reqFetch<T>(options.url));
        return { data, failed: false };
    } catch (err: unknown) {
        const redirected = handleFetchError(err);
        return { data: null, failed: !redirected };
    }
}

const { data: initialData, pending: initialPending } = await useAsyncData(
    "admin-settings-presence",
    () =>
        fetchInitialSlice<AdminPresenceResponse>({
            isFresh: () => adminClientCache.isPresenceFresh(ADMIN_CACHE_TTLS.presence),
            getCached: adminClientCache.getPresence,
            dedupKey: ADMIN_DEDUP_KEYS.presence,
            url: ADMIN_ENDPOINTS.presence(),
        }),
    { lazy: true },
);

const { data: initialFlagsData, pending: initialFlagsPending } = await useAsyncData(
    "admin-settings-flags",
    () =>
        fetchInitialSlice<AdminFeatureFlagsResponse>({
            isFresh: () => adminClientCache.isFlagsFresh(ADMIN_CACHE_TTLS.flags),
            getCached: adminClientCache.getFlags,
            dedupKey: ADMIN_DEDUP_KEYS.flags,
            url: ADMIN_ENDPOINTS.flags(),
        }),
    { lazy: true },
);

const { data: initialOfficialData, pending: initialOfficialPending } = await useAsyncData(
    "admin-settings-official-server",
    () =>
        fetchInitialSlice<AdminOfficialServerResponse>({
            isFresh: () => adminClientCache.isOfficialServerFresh(ADMIN_CACHE_TTLS.officialServer),
            getCached: adminClientCache.getOfficialServer,
            dedupKey: ADMIN_DEDUP_KEYS.officialServer,
            url: ADMIN_ENDPOINTS.officialServer(),
        }),
    { lazy: true },
);

const presenceData = shallowRef<AdminPresenceResponse | null>(
    initialData.value?.data ?? adminClientCache.getPresence(),
);
const flagsData = shallowRef<AdminFeatureFlagsResponse | null>(
    initialFlagsData.value?.data ?? adminClientCache.getFlags(),
);
const officialServerData = shallowRef<AdminOfficialServerResponse | null>(
    initialOfficialData.value?.data ?? adminClientCache.getOfficialServer(),
);

function bindInitialSlice<T>(options: {
    source: Ref<InitialSlicePayload<T> | null | undefined>;
    target: Ref<T | null>;
    errorRef: Ref<string | null>;
    getRevision: () => number;
    loadError: string;
    isFresh: () => boolean;
    setCached: (val: T) => void;
}): void {
    const apply = (payload: InitialSlicePayload<T> | null | undefined): void => {
        if (!payload) {
            return;
        }
        if (options.getRevision() === 0) {
            if (payload.data) {
                options.target.value = payload.data;
                options.errorRef.value = null;
                seedClientCache(payload.data, options.isFresh, options.setCached);
            } else if (payload.failed && !options.target.value && import.meta.client) {
                options.errorRef.value = options.loadError;
            }
        }
    };
    apply(options.source.value);
    watch(options.source, apply);
}

bindInitialSlice({
    source: initialData,
    target: presenceData,
    errorRef: errorMessage,
    getRevision: () => stateRevision,
    loadError: "Failed to load bot presence settings. Try again shortly.",
    isFresh: () => adminClientCache.isPresenceFresh(ADMIN_CACHE_TTLS.presence),
    setCached: adminClientCache.setPresence,
});

bindInitialSlice({
    source: initialFlagsData,
    target: flagsData,
    errorRef: flagsErrorMessage,
    getRevision: () => flagsStateRevision,
    loadError: "Failed to load feature flags. Try again shortly.",
    isFresh: () => adminClientCache.isFlagsFresh(ADMIN_CACHE_TTLS.flags),
    setCached: adminClientCache.setFlags,
});

bindInitialSlice({
    source: initialOfficialData,
    target: officialServerData,
    errorRef: officialErrorMessage,
    getRevision: () => officialStateRevision,
    loadError: "Failed to load official Discord server settings.",
    isFresh: () => adminClientCache.isOfficialServerFresh(ADMIN_CACHE_TTLS.officialServer),
    setCached: adminClientCache.setOfficialServer,
});

const refreshTask = useAbortableTask();
const flagsRefreshTask = useAbortableTask();
const officialRefreshTask = useAbortableTask();

async function refreshSlice<T>(options: {
    manual: boolean;
    busy: boolean;
    initialPending: boolean;
    isFresh: () => boolean;
    task: ReturnType<typeof useAbortableTask>;
    onManualStart: () => void;
    url: (manual: boolean) => string;
    target: Ref<T | null>;
    errorRef: Ref<string | null>;
    syncVersionRef: Ref<number>;
    setCached: (val: T) => void;
    loadError: string;
    networkError: string;
}): Promise<void> {
    if (options.busy) {
        return;
    }
    if (!options.manual && (options.initialPending || options.isFresh())) {
        return;
    }
    await options.task.run(async ({ signal, isCurrent }) => {
        if (options.manual) {
            options.onManualStart();
        }
        try {
            const res = await fetch(options.url(options.manual), { signal });
            if (handleAuthFailure(res)) {
                return;
            }
            if (!res.ok) {
                if ((options.manual || !options.target.value) && isCurrent()) {
                    options.errorRef.value = options.loadError;
                }
                return;
            }
            const data = (await res.json()) as T;
            if (!isCurrent()) {
                return;
            }
            options.target.value = data;
            options.setCached(data);
            options.errorRef.value = null;
            if (options.manual) {
                options.syncVersionRef.value++;
            }
        } catch {
            if ((options.manual || !options.target.value) && isCurrent()) {
                options.errorRef.value = options.networkError;
            }
        }
    });
}

function refreshPresence(manual = false): Promise<void> {
    return refreshSlice<AdminPresenceResponse>({
        manual,
        busy: saving.value || resetting.value,
        initialPending: initialPending.value,
        isFresh: () => adminClientCache.isPresenceFresh(ADMIN_CACHE_TTLS.presence),
        task: refreshTask,
        onManualStart: () => {
            stateRevision++;
            errorMessage.value = null;
            warningMessage.value = null;
            successMessage.value = null;
        },
        url: ADMIN_ENDPOINTS.presence,
        target: presenceData,
        errorRef: errorMessage,
        syncVersionRef: syncVersion,
        setCached: adminClientCache.setPresence,
        loadError: "Failed to load bot presence settings. Try again shortly.",
        networkError: "Failed to refresh bot presence settings. Check your connection.",
    });
}

function refreshFlags(manual = false): Promise<void> {
    return refreshSlice<AdminFeatureFlagsResponse>({
        manual,
        busy: savingFlagKey.value !== null || resettingFlagKey.value !== null,
        initialPending: initialFlagsPending.value,
        isFresh: () => adminClientCache.isFlagsFresh(ADMIN_CACHE_TTLS.flags),
        task: flagsRefreshTask,
        onManualStart: () => {
            flagsStateRevision++;
            flagsErrorMessage.value = null;
            flagsSuccessMessage.value = null;
        },
        url: ADMIN_ENDPOINTS.flags,
        target: flagsData,
        errorRef: flagsErrorMessage,
        syncVersionRef: flagsSyncVersion,
        setCached: adminClientCache.setFlags,
        loadError: "Failed to load feature flags. Try again shortly.",
        networkError: "Failed to refresh feature flags. Check your connection.",
    });
}

function refreshOfficialServer(manual = false): Promise<void> {
    return refreshSlice<AdminOfficialServerResponse>({
        manual,
        busy: officialSaving.value || officialResetting.value || officialTesting.value,
        initialPending: initialOfficialPending.value,
        isFresh: () => adminClientCache.isOfficialServerFresh(ADMIN_CACHE_TTLS.officialServer),
        task: officialRefreshTask,
        onManualStart: () => {
            officialStateRevision++;
            officialInspecting.value = false;
            officialErrorMessage.value = null;
            officialSuccessMessage.value = null;
        },
        url: ADMIN_ENDPOINTS.officialServer,
        target: officialServerData,
        errorRef: officialErrorMessage,
        syncVersionRef: officialSyncVersion,
        setCached: adminClientCache.setOfficialServer,
        loadError: "Failed to load official Discord server settings. Try again shortly.",
        networkError: "Failed to refresh official Discord server settings. Check your connection.",
    });
}

async function refreshAll(manual = false): Promise<void> {
    await Promise.all([
        refreshPresence(manual),
        refreshFlags(manual),
        refreshOfficialServer(manual),
    ]);
}

async function mutatePresence(options: {
    method: "PUT" | "DELETE";
    body?: BotPresenceUpdatePayload;
    busyRef: Ref<boolean>;
    fallbackError: string;
    networkError: string;
    liveSuccess: string;
    offlineFallback: string;
}): Promise<void> {
    refreshTask.abort();
    stateRevision++;
    options.busyRef.value = true;
    errorMessage.value = null;
    warningMessage.value = null;
    successMessage.value = null;
    try {
        const res = await fetch("/api/admin/presence", {
            method: options.method,
            ...(options.body
                ? {
                      headers: { "Content-Type": "application/json" },
                      body: JSON.stringify(options.body),
                  }
                : {}),
        });
        if (handleAuthFailure(res)) {
            return;
        }
        if (!res.ok) {
            errorMessage.value = await readAdminResponseError(res, options.fallbackError);
            return;
        }
        const updated = (await res.json()) as AdminPresenceResponse;
        presenceData.value = updated;
        syncVersion.value++;
        adminClientCache.setPresence(updated);
        adminClientCache.clearOverview();
        if (updated.applied_live) {
            successMessage.value = options.liveSuccess;
        } else {
            warningMessage.value = updated.live_warning ?? options.offlineFallback;
        }
    } catch {
        errorMessage.value = options.networkError;
    } finally {
        options.busyRef.value = false;
    }
}

function handleSave(payload: BotPresenceUpdatePayload): Promise<void> {
    return mutatePresence({
        method: "PUT",
        body: payload,
        busyRef: saving,
        fallbackError: "Failed to update bot presence settings.",
        networkError: "Failed to update bot presence settings. Check your connection.",
        liveSuccess: "Bot presence updated live on Discord.",
        offlineFallback: "Settings saved. Changes will apply automatically once Discord connects.",
    });
}

function handleReset(): Promise<void> {
    return mutatePresence({
        method: "DELETE",
        busyRef: resetting,
        fallbackError: "Failed to reset bot presence settings.",
        networkError: "Failed to reset bot presence settings. Check your connection.",
        liveSuccess: "Bot presence restored to default on Discord.",
        offlineFallback:
            "Default presence restored in storage and will apply once Discord connects.",
    });
}

async function mutateFlag(options: {
    key: string;
    method: "PUT" | "DELETE";
    body?: FeatureFlagUpdatePayload;
    busyKeyRef: Ref<string | null>;
    fallbackError: string;
    networkError: string;
    successMsg: string;
}): Promise<void> {
    flagsRefreshTask.abort();
    flagsStateRevision++;
    options.busyKeyRef.value = options.key;
    flagsErrorMessage.value = null;
    flagsSuccessMessage.value = null;
    try {
        const res = await fetch(`/api/admin/flags/${encodeURIComponent(options.key)}`, {
            method: options.method,
            ...(options.body
                ? {
                      headers: { "Content-Type": "application/json" },
                      body: JSON.stringify(options.body),
                  }
                : {}),
        });
        if (handleAuthFailure(res)) {
            return;
        }
        if (!res.ok) {
            flagsErrorMessage.value = await readAdminResponseError(res, options.fallbackError);
            return;
        }
        const updated = (await res.json()) as AdminFeatureFlagsResponse;
        flagsData.value = updated;
        flagsSyncVersion.value++;
        adminClientCache.setFlags(updated);
        flagsSuccessMessage.value = options.successMsg;
    } catch {
        flagsErrorMessage.value = options.networkError;
    } finally {
        options.busyKeyRef.value = null;
    }
}

function handleFlagSave(key: string, payload: FeatureFlagUpdatePayload): Promise<void> {
    return mutateFlag({
        key,
        method: "PUT",
        body: payload,
        busyKeyRef: savingFlagKey,
        fallbackError: "Failed to update feature flag.",
        networkError: "Failed to update feature flag. Check your connection.",
        successMsg: `Updated "${key}" and applied live.`,
    });
}

function handleFlagReset(key: string): Promise<void> {
    return mutateFlag({
        key,
        method: "DELETE",
        busyKeyRef: resettingFlagKey,
        fallbackError: "Failed to reset feature flag.",
        networkError: "Failed to reset feature flag. Check your connection.",
        successMsg: `Restored "${key}" to default settings.`,
    });
}

async function handleOfficialInspectGuild(guildId: string): Promise<void> {
    officialInspecting.value = true;
    officialErrorMessage.value = null;
    await officialRefreshTask.run(async ({ signal, isCurrent }) => {
        try {
            const res = await fetch(
                `/api/admin/official-server?inspect_guild_id=${encodeURIComponent(guildId)}`,
                { signal },
            );
            if (handleAuthFailure(res)) {
                return;
            }
            if (!res.ok) {
                if (isCurrent()) {
                    officialErrorMessage.value = await readAdminResponseError(
                        res,
                        "Failed to inspect channels for the selected server.",
                    );
                }
                return;
            }
            const data = (await res.json()) as AdminOfficialServerResponse;
            if (!isCurrent()) {
                return;
            }
            officialServerData.value = data;
        } catch {
            if (!signal.aborted && isCurrent()) {
                officialErrorMessage.value =
                    "Failed to inspect server channels. Check your connection.";
            }
        } finally {
            if (isCurrent()) {
                officialInspecting.value = false;
            }
        }
    });
}

async function mutateOfficialServer(options: {
    method: "PUT" | "DELETE";
    body?: AdminOfficialServerUpdatePayload;
    busyRef: Ref<boolean>;
    fallbackError: string;
    networkError: string;
    successMsg: string;
}): Promise<void> {
    officialRefreshTask.abort();
    officialInspecting.value = false;
    officialStateRevision++;
    options.busyRef.value = true;
    officialErrorMessage.value = null;
    officialSuccessMessage.value = null;
    try {
        const res = await fetch("/api/admin/official-server", {
            method: options.method,
            ...(options.body
                ? {
                      headers: { "Content-Type": "application/json" },
                      body: JSON.stringify(options.body),
                  }
                : {}),
        });
        if (handleAuthFailure(res)) {
            return;
        }
        if (!res.ok) {
            officialErrorMessage.value = await readAdminResponseError(res, options.fallbackError);
            return;
        }
        const updated = (await res.json()) as AdminOfficialServerResponse;
        officialServerData.value = updated;
        officialSyncVersion.value++;
        adminClientCache.setOfficialServer(updated);
        officialSuccessMessage.value = options.successMsg;
    } catch {
        officialErrorMessage.value = options.networkError;
    } finally {
        options.busyRef.value = false;
    }
}

function handleOfficialSave(payload: AdminOfficialServerUpdatePayload): Promise<void> {
    return mutateOfficialServer({
        method: "PUT",
        body: payload,
        busyRef: officialSaving,
        fallbackError: "Failed to save official Discord server settings.",
        networkError: "Failed to save official Discord server settings. Check your connection.",
        successMsg: "Official Discord server settings saved.",
    });
}

function handleOfficialReset(): Promise<void> {
    return mutateOfficialServer({
        method: "DELETE",
        busyRef: officialResetting,
        fallbackError: "Failed to disconnect official Discord server.",
        networkError: "Failed to disconnect official Discord server. Check your connection.",
        successMsg: "Official Discord server disconnected.",
    });
}

async function handleOfficialTestReview(): Promise<void> {
    officialTesting.value = true;
    officialErrorMessage.value = null;
    officialSuccessMessage.value = null;
    try {
        const res = await fetch("/api/admin/official-server/test-review", {
            method: "POST",
        });
        if (handleAuthFailure(res)) {
            return;
        }
        if (!res.ok) {
            officialErrorMessage.value = await readAdminResponseError(
                res,
                "Failed to send test ping to the review channel.",
            );
            return;
        }
        const result = (await res.json()) as AdminOfficialServerTestResponse;
        officialSuccessMessage.value = result.ok
            ? `Test review card posted to channel ${result.channel_id}.`
            : "Test review ping completed.";
    } catch {
        officialErrorMessage.value =
            "Failed to send test ping to the review channel. Check your connection.";
    } finally {
        officialTesting.value = false;
    }
}

const isAnyLoading = computed(
    () =>
        initialPending.value ||
        initialFlagsPending.value ||
        initialOfficialPending.value ||
        refreshTask.loading.value ||
        flagsRefreshTask.loading.value ||
        officialRefreshTask.loading.value ||
        saving.value ||
        resetting.value ||
        savingFlagKey.value !== null ||
        resettingFlagKey.value !== null ||
        officialSaving.value ||
        officialResetting.value ||
        officialTesting.value,
);

const lastUpdated = computed(
    () =>
        presenceData.value?.timestamp ??
        officialServerData.value?.timestamp ??
        flagsData.value?.timestamp,
);

onMounted(() => {
    void refreshAll(false);
});
</script>

<template>
    <AdminPanel
        id="settings"
        title="Settings"
        :loading="isAnyLoading"
        :last-updated="lastUpdated"
        @refresh="refreshAll(true)"
    >
        <div class="space-y-6">
            <UAlert
                v-if="errorMessage"
                color="error"
                variant="subtle"
                icon="i-ph-warning-circle"
                :description="errorMessage"
            />

            <UAlert
                v-else-if="warningMessage"
                color="warning"
                variant="subtle"
                icon="i-ph-warning"
                title="Saved with pending Discord sync."
                :description="warningMessage"
            />

            <UAlert
                v-else-if="successMessage"
                color="success"
                variant="subtle"
                icon="i-ph-check-circle"
                :description="successMessage"
            />

            <UAlert
                v-if="presenceData && !presenceData.discord_connected && !warningMessage"
                color="warning"
                variant="subtle"
                icon="i-ph-plugs"
                title="Discord gateway is currently offline."
                description="Changes are still saved to the database and will apply automatically once the bot reconnects."
            />

            <AdminSettingsBotPresenceCard
                :data="presenceData"
                :loading="initialPending || refreshTask.loading.value"
                :saving="saving"
                :resetting="resetting"
                :sync-version="syncVersion"
                @save="handleSave"
                @reset="handleReset"
            />

            <AdminSettingsOfficialServerCard
                :data="officialServerData"
                :loading="initialOfficialPending || officialRefreshTask.loading.value"
                :inspecting="officialInspecting"
                :saving="officialSaving"
                :resetting="officialResetting"
                :testing="officialTesting"
                :sync-version="officialSyncVersion"
                :error-message="officialErrorMessage"
                :success-message="officialSuccessMessage"
                @inspect-guild="handleOfficialInspectGuild"
                @save="handleOfficialSave"
                @reset="handleOfficialReset"
                @test-review="handleOfficialTestReview"
            />

            <AdminSettingsFeatureFlagsCard
                :data="flagsData"
                :loading="initialFlagsPending || flagsRefreshTask.loading.value"
                :saving-key="savingFlagKey"
                :resetting-key="resettingFlagKey"
                :sync-version="flagsSyncVersion"
                :error-message="flagsErrorMessage"
                :success-message="flagsSuccessMessage"
                @save="handleFlagSave"
                @reset="handleFlagReset"
            />
        </div>
    </AdminPanel>
</template>
