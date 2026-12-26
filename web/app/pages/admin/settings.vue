<script setup lang="ts">
import type { AdminPresenceResponse, BotPresenceUpdatePayload } from "~~/shared/types/voicett";

import { adminClientCache } from "~/utils/admin-cache";

definePageMeta({
    auth: "user",
});

useHead({
    title: "Settings - voicett",
});

const PRESENCE_CACHE_TTL_MS = 15_000;

interface PresenceInitialPayload {
    data: AdminPresenceResponse | null;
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

const { data: initialData, pending: initialPending } = await useAsyncData<PresenceInitialPayload>(
    "admin-settings-presence",
    async () => {
        if (adminClientCache.isPresenceFresh(PRESENCE_CACHE_TTL_MS)) {
            return { data: adminClientCache.getPresence(), failed: false };
        }
        try {
            const data = await adminClientCache.dedup("presence", () =>
                reqFetch<AdminPresenceResponse>("/api/admin/presence"),
            );
            return { data, failed: false };
        } catch (err: unknown) {
            const redirected = handleFetchError(err);
            return { data: null, failed: !redirected };
        }
    },
    { lazy: true },
);

const presenceData = shallowRef<AdminPresenceResponse | null>(
    initialData.value?.data ?? adminClientCache.getPresence(),
);

function applyInitialPresence(payload: PresenceInitialPayload | null | undefined): void {
    if (!payload) {
        return;
    }
    if (stateRevision === 0) {
        if (payload.data) {
            presenceData.value = payload.data;
            errorMessage.value = null;
        } else if (payload.failed && !presenceData.value && import.meta.client) {
            errorMessage.value = "Failed to load bot presence settings. Try again shortly.";
        }
    }
    if (payload.data) {
        seedClientCache(
            payload.data,
            () => adminClientCache.isPresenceFresh(PRESENCE_CACHE_TTL_MS),
            (v) => adminClientCache.setPresence(v),
        );
    }
}

applyInitialPresence(initialData.value);
watch(initialData, (payload) => {
    applyInitialPresence(payload);
});

const refreshTask = useAbortableTask();

async function refreshPresence(manual = false): Promise<void> {
    if (saving.value || resetting.value) {
        return;
    }
    if (
        !manual &&
        (initialPending.value || adminClientCache.isPresenceFresh(PRESENCE_CACHE_TTL_MS))
    ) {
        return;
    }
    await refreshTask.run(async ({ signal, isCurrent }) => {
        if (manual) {
            stateRevision++;
            errorMessage.value = null;
            warningMessage.value = null;
            successMessage.value = null;
        }
        try {
            const res = await fetch(`/api/admin/presence${manual ? "?refresh=1" : ""}`, { signal });
            if (handleAuthFailure(res)) {
                return;
            }
            if (!res.ok) {
                if ((manual || !presenceData.value) && isCurrent()) {
                    errorMessage.value = "Failed to load bot presence settings. Try again shortly.";
                }
                return;
            }
            const data = (await res.json()) as AdminPresenceResponse;
            if (!isCurrent()) {
                return;
            }
            presenceData.value = data;
            adminClientCache.setPresence(data);
            errorMessage.value = null;
            if (manual) {
                syncVersion.value++;
            }
        } catch {
            if ((manual || !presenceData.value) && isCurrent()) {
                errorMessage.value =
                    "Failed to refresh bot presence settings. Check your connection.";
            }
        }
    });
}

async function extractErrorMessage(res: Response, fallback: string): Promise<string> {
    try {
        const parsed = (await res.json()) as { message?: string; data?: { message?: string } };
        return parsed.data?.message || parsed.message || fallback;
    } catch {
        return fallback;
    }
}

async function handleSave(payload: BotPresenceUpdatePayload): Promise<void> {
    refreshTask.abort();
    stateRevision++;
    saving.value = true;
    errorMessage.value = null;
    warningMessage.value = null;
    successMessage.value = null;
    try {
        const res = await fetch("/api/admin/presence", {
            method: "PUT",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify(payload),
        });
        if (handleAuthFailure(res)) {
            return;
        }
        if (!res.ok) {
            errorMessage.value = await extractErrorMessage(
                res,
                "Failed to update bot presence settings.",
            );
            return;
        }
        const updated = (await res.json()) as AdminPresenceResponse;
        presenceData.value = updated;
        syncVersion.value++;
        adminClientCache.setPresence(updated);
        adminClientCache.clearOverview();
        if (updated.applied_live) {
            successMessage.value = "Bot presence updated live on Discord.";
        } else {
            warningMessage.value =
                updated.live_warning ??
                "Settings saved. Changes will apply automatically once Discord connects.";
        }
    } catch {
        errorMessage.value = "Failed to update bot presence settings. Check your connection.";
    } finally {
        saving.value = false;
    }
}

async function handleReset(): Promise<void> {
    refreshTask.abort();
    stateRevision++;
    resetting.value = true;
    errorMessage.value = null;
    warningMessage.value = null;
    successMessage.value = null;
    try {
        const res = await fetch("/api/admin/presence", {
            method: "DELETE",
        });
        if (handleAuthFailure(res)) {
            return;
        }
        if (!res.ok) {
            errorMessage.value = await extractErrorMessage(
                res,
                "Failed to reset bot presence settings.",
            );
            return;
        }
        const updated = (await res.json()) as AdminPresenceResponse;
        presenceData.value = updated;
        syncVersion.value++;
        adminClientCache.setPresence(updated);
        adminClientCache.clearOverview();
        if (updated.applied_live) {
            successMessage.value = "Bot presence restored to default on Discord.";
        } else {
            warningMessage.value =
                updated.live_warning ??
                "Default presence restored in storage and will apply once Discord connects.";
        }
    } catch {
        errorMessage.value = "Failed to reset bot presence settings. Check your connection.";
    } finally {
        resetting.value = false;
    }
}

onMounted(() => {
    void refreshPresence(false);
});
</script>

<template>
    <AdminPanel
        id="settings"
        title="Settings"
        :loading="initialPending || refreshTask.loading.value || saving || resetting"
        :last-updated="presenceData?.timestamp"
        @refresh="refreshPresence(true)"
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
        </div>
    </AdminPanel>
</template>
