import type { AdminTabItem } from "~~/shared/types/dashboard";
import type {
    AdminSecurityAlertConfigResponse,
    SecurityIncidentSeverity,
} from "~~/shared/types/security";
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

export type SettingsTab = "presence" | "official" | "flags" | "security";

const SETTINGS_TABS: readonly SettingsTab[] = ["presence", "official", "flags", "security"];

export function parseSettingsTab(raw: unknown): SettingsTab {
    const val: unknown = Array.isArray(raw) ? raw[0] : raw;
    if (typeof val === "string" && (SETTINGS_TABS as readonly string[]).includes(val)) {
        return val as SettingsTab;
    }
    return "presence";
}

interface InitialSlicePayload<T> {
    data: T | null;
    failed: boolean;
}

interface InitialSettingsTabPayload {
    tab: SettingsTab;
    presence?: InitialSlicePayload<AdminPresenceResponse>;
    flags?: InitialSlicePayload<AdminFeatureFlagsResponse>;
    official?: InitialSlicePayload<AdminOfficialServerResponse>;
    security?: InitialSlicePayload<AdminSecurityAlertConfigResponse>;
}

/**
 * Manages Admin Settings state across all 4 tabs while avoiding SSR waterfalls:
 * only the initially active tab is fetched during SSR, and other tabs are loaded
 * lazily on demand when switched on the client.
 */
export async function useAdminSettings() {
    const route = useRoute();
    const router = useRouter();
    const reqFetch = useRequestFetch();
    const { handleAuthFailure, handleFetchError } = useAdminAuth();

    const activeTab = ref<SettingsTab>(parseSettingsTab(route.query.tab));
    const initialTab = activeTab.value;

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

    const securityAlertErrorMessage = ref<string | null>(null);
    const securityAlertSuccessMessage = ref<string | null>(null);
    const securityAlertSaving = ref(false);
    const securityAlertRemoving = ref(false);
    const securityAlertTesting = ref(false);
    const securityAlertSyncVersion = ref(0);
    let securityAlertStateRevision = 0;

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
            const data = await adminClientCache.dedup(options.dedupKey, () =>
                reqFetch<T>(options.url),
            );
            return { data, failed: false };
        } catch (err: unknown) {
            const redirected = handleFetchError(err);
            return { data: null, failed: !redirected };
        }
    }

    const { data: initialPayload, pending: initialPending } =
        await useAsyncData<InitialSettingsTabPayload>(
            `admin-settings-initial-${initialTab}`,
            async () => {
                switch (initialTab) {
                    case "flags":
                        return {
                            tab: "flags",
                            flags: await fetchInitialSlice<AdminFeatureFlagsResponse>({
                                isFresh: () =>
                                    adminClientCache.isFlagsFresh(ADMIN_CACHE_TTLS.flags),
                                getCached: adminClientCache.getFlags,
                                dedupKey: ADMIN_DEDUP_KEYS.flags,
                                url: ADMIN_ENDPOINTS.flags(),
                            }),
                        };
                    case "official":
                        return {
                            tab: "official",
                            official: await fetchInitialSlice<AdminOfficialServerResponse>({
                                isFresh: () =>
                                    adminClientCache.isOfficialServerFresh(
                                        ADMIN_CACHE_TTLS.officialServer,
                                    ),
                                getCached: adminClientCache.getOfficialServer,
                                dedupKey: ADMIN_DEDUP_KEYS.officialServer,
                                url: ADMIN_ENDPOINTS.officialServer(),
                            }),
                        };
                    case "security":
                        return {
                            tab: "security",
                            security: await fetchInitialSlice<AdminSecurityAlertConfigResponse>({
                                isFresh: () =>
                                    adminClientCache.isSecurityAlertConfigFresh(
                                        ADMIN_CACHE_TTLS.securityAlertConfig,
                                    ),
                                getCached: adminClientCache.getSecurityAlertConfig,
                                dedupKey: ADMIN_DEDUP_KEYS.securityAlertConfig,
                                url: ADMIN_ENDPOINTS.securityAlertConfig(),
                            }),
                        };
                    default:
                        return {
                            tab: "presence",
                            presence: await fetchInitialSlice<AdminPresenceResponse>({
                                isFresh: () =>
                                    adminClientCache.isPresenceFresh(ADMIN_CACHE_TTLS.presence),
                                getCached: adminClientCache.getPresence,
                                dedupKey: ADMIN_DEDUP_KEYS.presence,
                                url: ADMIN_ENDPOINTS.presence(),
                            }),
                        };
                }
            },
            { lazy: true },
        );

    const presenceData = shallowRef<AdminPresenceResponse | null>(
        initialPayload.value?.presence?.data ?? adminClientCache.getPresence(),
    );
    const flagsData = shallowRef<AdminFeatureFlagsResponse | null>(
        initialPayload.value?.flags?.data ?? adminClientCache.getFlags(),
    );
    const officialServerData = shallowRef<AdminOfficialServerResponse | null>(
        initialPayload.value?.official?.data ?? adminClientCache.getOfficialServer(),
    );
    const securityAlertData = shallowRef<AdminSecurityAlertConfigResponse | null>(
        initialPayload.value?.security?.data ?? adminClientCache.getSecurityAlertConfig(),
    );

    function applyInitialSlice<T>(
        payload: InitialSlicePayload<T> | undefined,
        options: {
            target: Ref<T | null>;
            errorRef: Ref<string | null>;
            getRevision: () => number;
            loadError: string;
            isFresh: () => boolean;
            setCached: (val: T) => void;
        },
    ): void {
        if (!payload || options.getRevision() !== 0) {
            return;
        }
        if (payload.data) {
            options.target.value = payload.data;
            options.errorRef.value = null;
            seedClientCache(payload.data, options.isFresh, options.setCached);
        } else if (payload.failed && !options.target.value && import.meta.client) {
            options.errorRef.value = options.loadError;
        }
    }

    function applyInitialPayload(payload: InitialSettingsTabPayload | null | undefined): void {
        if (!payload) {
            return;
        }
        applyInitialSlice(payload.presence, {
            target: presenceData,
            errorRef: errorMessage,
            getRevision: () => stateRevision,
            loadError: "Failed to load bot presence settings. Try again shortly.",
            isFresh: () => adminClientCache.isPresenceFresh(ADMIN_CACHE_TTLS.presence),
            setCached: adminClientCache.setPresence,
        });
        applyInitialSlice(payload.flags, {
            target: flagsData,
            errorRef: flagsErrorMessage,
            getRevision: () => flagsStateRevision,
            loadError: "Failed to load feature flags. Try again shortly.",
            isFresh: () => adminClientCache.isFlagsFresh(ADMIN_CACHE_TTLS.flags),
            setCached: adminClientCache.setFlags,
        });
        applyInitialSlice(payload.official, {
            target: officialServerData,
            errorRef: officialErrorMessage,
            getRevision: () => officialStateRevision,
            loadError: "Failed to load official Discord server settings.",
            isFresh: () => adminClientCache.isOfficialServerFresh(ADMIN_CACHE_TTLS.officialServer),
            setCached: adminClientCache.setOfficialServer,
        });
        applyInitialSlice(payload.security, {
            target: securityAlertData,
            errorRef: securityAlertErrorMessage,
            getRevision: () => securityAlertStateRevision,
            loadError: "Failed to load security alert configuration.",
            isFresh: () =>
                adminClientCache.isSecurityAlertConfigFresh(ADMIN_CACHE_TTLS.securityAlertConfig),
            setCached: adminClientCache.setSecurityAlertConfig,
        });
    }

    applyInitialPayload(initialPayload.value);
    watch(initialPayload, applyInitialPayload);

    const refreshTask = useAbortableTask();
    const flagsRefreshTask = useAbortableTask();
    const officialRefreshTask = useAbortableTask();
    const securityAlertRefreshTask = useAbortableTask();

    const isInitialPendingFor = (tab: SettingsTab): boolean =>
        initialPending.value && initialTab === tab;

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
            initialPending: isInitialPendingFor("presence"),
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
            initialPending: isInitialPendingFor("flags"),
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
            initialPending: isInitialPendingFor("official"),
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
            networkError:
                "Failed to refresh official Discord server settings. Check your connection.",
        });
    }

    function refreshSecurityAlertConfig(manual = false): Promise<void> {
        return refreshSlice<AdminSecurityAlertConfigResponse>({
            manual,
            busy:
                securityAlertSaving.value ||
                securityAlertRemoving.value ||
                securityAlertTesting.value,
            initialPending: isInitialPendingFor("security"),
            isFresh: () =>
                adminClientCache.isSecurityAlertConfigFresh(ADMIN_CACHE_TTLS.securityAlertConfig),
            task: securityAlertRefreshTask,
            onManualStart: () => {
                securityAlertStateRevision++;
                securityAlertErrorMessage.value = null;
                securityAlertSuccessMessage.value = null;
            },
            url: ADMIN_ENDPOINTS.securityAlertConfig,
            target: securityAlertData,
            errorRef: securityAlertErrorMessage,
            syncVersionRef: securityAlertSyncVersion,
            setCached: adminClientCache.setSecurityAlertConfig,
            loadError: "Failed to load security alert configuration. Try again shortly.",
            networkError: "Failed to refresh security alert configuration. Check your connection.",
        });
    }

    function refreshTab(tab: SettingsTab, manual = false): Promise<void> {
        switch (tab) {
            case "presence":
                return refreshPresence(manual);
            case "official":
                return refreshOfficialServer(manual);
            case "flags":
                return refreshFlags(manual);
            case "security":
                return refreshSecurityAlertConfig(manual);
        }
    }

    function refreshActiveTab(manual = false): Promise<void> {
        return refreshTab(activeTab.value, manual);
    }

    watch(
        () => route.query.tab,
        (next) => {
            const parsed = parseSettingsTab(next);
            if (parsed !== activeTab.value) {
                activeTab.value = parsed;
            }
        },
    );

    watch(activeTab, (tab) => {
        const currentQueryTab = parseSettingsTab(route.query.tab);
        if (tab !== currentQueryTab) {
            const nextQuery = { ...route.query };
            if (tab === "presence") {
                delete nextQuery.tab;
            } else {
                nextQuery.tab = tab;
            }
            void router.replace({ query: nextQuery });
        }
        if (import.meta.client) {
            void refreshTab(tab, false);
        }
    });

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
            offlineFallback:
                "Settings saved. Changes will apply automatically once Discord connects.",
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
                officialErrorMessage.value = await readAdminResponseError(
                    res,
                    options.fallbackError,
                );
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

    async function handleSecurityAlertSave(payload: {
        webhook_url?: string;
        alert_min_severity?: SecurityIncidentSeverity;
    }): Promise<void> {
        securityAlertRefreshTask.abort();
        securityAlertStateRevision++;
        securityAlertSaving.value = true;
        securityAlertErrorMessage.value = null;
        securityAlertSuccessMessage.value = null;
        try {
            const res = await fetch("/api/admin/security/alert-config", {
                method: "PUT",
                headers: { "Content-Type": "application/json" },
                body: JSON.stringify(payload),
            });
            if (handleAuthFailure(res)) {
                return;
            }
            if (!res.ok) {
                securityAlertErrorMessage.value = await readAdminResponseError(
                    res,
                    "Failed to save security alert settings.",
                );
                return;
            }
            const updated = (await res.json()) as AdminSecurityAlertConfigResponse;
            securityAlertData.value = updated;
            securityAlertSyncVersion.value++;
            adminClientCache.setSecurityAlertConfig(updated);
            adminClientCache.clearSecurityExcept();
            securityAlertSuccessMessage.value = payload.webhook_url
                ? "Security Discord webhook encrypted and saved."
                : `Minimum alert severity updated to ${updated.alert_min_severity}.`;
        } catch {
            securityAlertErrorMessage.value =
                "Failed to save security alert settings. Check your connection.";
        } finally {
            securityAlertSaving.value = false;
        }
    }

    async function handleSecurityWebhookRemove(): Promise<void> {
        securityAlertRefreshTask.abort();
        securityAlertStateRevision++;
        securityAlertRemoving.value = true;
        securityAlertErrorMessage.value = null;
        securityAlertSuccessMessage.value = null;
        try {
            const res = await fetch("/api/admin/security/alert-config", {
                method: "DELETE",
            });
            if (handleAuthFailure(res)) {
                return;
            }
            if (!res.ok) {
                securityAlertErrorMessage.value = await readAdminResponseError(
                    res,
                    "Failed to remove security Discord webhook.",
                );
                return;
            }
            const updated = (await res.json()) as AdminSecurityAlertConfigResponse;
            securityAlertData.value = updated;
            securityAlertSyncVersion.value++;
            adminClientCache.setSecurityAlertConfig(updated);
            adminClientCache.clearSecurityExcept();
            securityAlertSuccessMessage.value = "Security Discord webhook removed.";
        } catch {
            securityAlertErrorMessage.value =
                "Failed to remove security Discord webhook. Check your connection.";
        } finally {
            securityAlertRemoving.value = false;
        }
    }

    async function handleSecurityWebhookTest(): Promise<void> {
        securityAlertTesting.value = true;
        securityAlertErrorMessage.value = null;
        securityAlertSuccessMessage.value = null;
        try {
            const res = await fetch("/api/admin/security/test-webhook", {
                method: "POST",
            });
            if (handleAuthFailure(res)) {
                return;
            }
            if (!res.ok) {
                securityAlertErrorMessage.value = await readAdminResponseError(
                    res,
                    "Failed to send test alert to Discord.",
                );
                return;
            }
            securityAlertSuccessMessage.value = "Test security alert delivered to Discord.";
            // Refresh config in background so last_test_at updates without resetting messages.
            try {
                const refreshed = await fetch(ADMIN_ENDPOINTS.securityAlertConfig(true));
                if (refreshed.ok) {
                    const next = (await refreshed.json()) as AdminSecurityAlertConfigResponse;
                    securityAlertData.value = next;
                    adminClientCache.setSecurityAlertConfig(next);
                }
            } catch {
                // Non-fatal; test already succeeded.
            }
        } catch {
            securityAlertErrorMessage.value =
                "Failed to send test alert to Discord. Check your connection.";
        } finally {
            securityAlertTesting.value = false;
        }
    }

    const settingsTabs = computed<readonly AdminTabItem<SettingsTab>[]>(() => {
        const presenceDot = !presenceData.value
            ? undefined
            : presenceData.value.discord_connected
              ? "bg-emerald-500"
              : "bg-amber-500";
        const officialDot = !officialServerData.value
            ? undefined
            : officialServerData.value.configured
              ? "bg-emerald-500"
              : "bg-neutral-400 dark:bg-neutral-600";
        const securityDot = !securityAlertData.value
            ? undefined
            : securityAlertData.value.webhook_configured
              ? "bg-emerald-500"
              : "bg-neutral-400 dark:bg-neutral-600";

        return [
            { id: "presence", label: "Bot presence", dotClass: presenceDot },
            { id: "official", label: "Official server", dotClass: officialDot },
            {
                id: "flags",
                label: "Feature flags",
                count: flagsData.value ? flagsData.value.flags.length : null,
            },
            { id: "security", label: "Security alerts", dotClass: securityDot },
        ];
    });

    const presenceLoading = computed(
        () => isInitialPendingFor("presence") || refreshTask.loading.value,
    );
    const officialLoading = computed(
        () => isInitialPendingFor("official") || officialRefreshTask.loading.value,
    );
    const flagsLoading = computed(
        () => isInitialPendingFor("flags") || flagsRefreshTask.loading.value,
    );
    const securityLoading = computed(
        () => isInitialPendingFor("security") || securityAlertRefreshTask.loading.value,
    );

    const isAnyLoading = computed(
        () =>
            initialPending.value ||
            refreshTask.loading.value ||
            flagsRefreshTask.loading.value ||
            officialRefreshTask.loading.value ||
            securityAlertRefreshTask.loading.value ||
            saving.value ||
            resetting.value ||
            savingFlagKey.value !== null ||
            resettingFlagKey.value !== null ||
            officialSaving.value ||
            officialResetting.value ||
            officialTesting.value ||
            securityAlertSaving.value ||
            securityAlertRemoving.value ||
            securityAlertTesting.value,
    );

    const lastUpdated = computed(() => {
        switch (activeTab.value) {
            case "presence":
                return presenceData.value?.timestamp;
            case "official":
                return officialServerData.value?.timestamp;
            case "flags":
                return flagsData.value?.timestamp;
            case "security":
                return securityAlertData.value?.timestamp;
        }
    });

    onMounted(() => {
        void refreshActiveTab(false);
    });

    return {
        activeTab,
        settingsTabs,
        isAnyLoading,
        lastUpdated,
        refreshActiveTab,
        presence: {
            data: presenceData,
            loading: presenceLoading,
            saving,
            resetting,
            syncVersion,
            errorMessage,
            warningMessage,
            successMessage,
            handleSave,
            handleReset,
        },
        official: {
            data: officialServerData,
            loading: officialLoading,
            inspecting: officialInspecting,
            saving: officialSaving,
            resetting: officialResetting,
            testing: officialTesting,
            syncVersion: officialSyncVersion,
            errorMessage: officialErrorMessage,
            successMessage: officialSuccessMessage,
            handleInspectGuild: handleOfficialInspectGuild,
            handleSave: handleOfficialSave,
            handleReset: handleOfficialReset,
            handleTestReview: handleOfficialTestReview,
        },
        flags: {
            data: flagsData,
            loading: flagsLoading,
            savingKey: savingFlagKey,
            resettingKey: resettingFlagKey,
            syncVersion: flagsSyncVersion,
            errorMessage: flagsErrorMessage,
            successMessage: flagsSuccessMessage,
            handleSave: handleFlagSave,
            handleReset: handleFlagReset,
        },
        security: {
            data: securityAlertData,
            loading: securityLoading,
            saving: securityAlertSaving,
            removing: securityAlertRemoving,
            testing: securityAlertTesting,
            syncVersion: securityAlertSyncVersion,
            errorMessage: securityAlertErrorMessage,
            successMessage: securityAlertSuccessMessage,
            handleSave: handleSecurityAlertSave,
            handleRemoveWebhook: handleSecurityWebhookRemove,
            handleTestWebhook: handleSecurityWebhookTest,
        },
    };
}
