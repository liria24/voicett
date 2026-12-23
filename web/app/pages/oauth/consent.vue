<script setup lang="ts">
useHead({
    title: "Authorize MCP Client - voicett",
});

interface PublicClientInfo {
    client_id?: string;
    client_name?: string;
    client_uri?: string;
    icon?: string;
}

interface ConsentResponse {
    redirect?: boolean;
    url?: string;
}

const route = useRoute();
const { user, loggedIn, ready } = useUserSession();
const authClient = useAuthClient();

const clientInfo = ref<PublicClientInfo | null>(null);
const loadingClient = ref(true);
const submitting = ref<"approve" | "deny" | null>(null);
const errorMessage = ref<string | null>(null);

const clientId = computed(() => {
    const raw = route.query.client_id;
    return typeof raw === "string" ? raw.trim() : "";
});

const requestedScopes = computed(() => {
    const raw = route.query.scope;
    if (typeof raw !== "string" || raw.trim().length === 0) {
        return [];
    }
    return raw
        .trim()
        .split(/\s+/)
        .filter((s) => s.length > 0);
});

const hasSignedQuery = computed(() => typeof route.query.sig === "string" && route.query.sig.length > 0);

const clientDisplayName = computed(() => {
    const name = clientInfo.value?.client_name?.trim();
    if (name) {
        return name;
    }
    if (clientId.value) {
        return clientId.value;
    }
    return "MCP Client";
});

const userDisplayName = computed(() => user.value?.name?.trim() || "Owner");
const userImage = computed(() => user.value?.image ?? undefined);

async function loadPublicClient(): Promise<void> {
    if (!clientId.value) {
        loadingClient.value = false;
        return;
    }
    loadingClient.value = true;
    try {
        const data = await $fetch<PublicClientInfo>("/api/auth/oauth2/public-client", {
            query: { client_id: clientId.value },
        });
        clientInfo.value = data;
    } catch {
        // Fall back to displaying client_id if public client lookup fails.
        clientInfo.value = null;
    } finally {
        loadingClient.value = false;
    }
}

watch(
    [ready, loggedIn],
    async ([isReady, isLoggedIn]) => {
        if (!import.meta.client || !isReady) {
            return;
        }
        if (!isLoggedIn) {
            const search = window.location.search;
            await navigateTo(`/login${search}`, { replace: true });
            return;
        }
        await loadPublicClient();
    },
    { immediate: true },
);

async function submitConsent(accept: boolean): Promise<void> {
    if (submitting.value !== null) {
        return;
    }
    errorMessage.value = null;
    submitting.value = accept ? "approve" : "deny";

    try {
        const res = await authClient.$fetch<ConsentResponse>("/oauth2/consent", {
            method: "POST",
            body: {
                accept,
                ...(requestedScopes.value.length > 0
                    ? { scope: requestedScopes.value.join(" ") }
                    : {}),
            },
        });
        if (res.error) {
            errorMessage.value =
                res.error.message || "Authorization could not be completed. Try again.";
            submitting.value = null;
            return;
        }
        const targetUrl = res.data?.url;
        if (typeof targetUrl === "string" && targetUrl.length > 0) {
            window.location.assign(targetUrl);
            return;
        }
        errorMessage.value = "Authorization completed without a redirect URL.";
    } catch {
        errorMessage.value = "Authorization could not be completed. Try again.";
    } finally {
        submitting.value = null;
    }
}
</script>

<template>
    <main class="min-h-dvh flex items-center justify-center px-5 py-10">
        <div class="w-full max-w-[400px]">
            <div class="mb-7 flex items-center gap-2.5">
                <UIcon name="i-ph-waveform" class="w-5 h-5 text-[var(--ui-text-highlighted)]" />
                <span class="text-sm font-semibold tracking-tight text-[var(--ui-text-highlighted)]">
                    voicett
                </span>
                <span class="text-xs text-[var(--ui-text-dimmed)]">MCP</span>
            </div>

            <div class="border border-[var(--ui-border)] rounded-lg bg-[var(--ui-bg-elevated)] p-6">
                <template v-if="!hasSignedQuery">
                    <h1 class="text-base font-semibold tracking-tight text-[var(--ui-text-highlighted)]">
                        Invalid authorization request
                    </h1>
                    <p class="mt-2 text-sm text-[var(--ui-text-muted)]">
                        Start the connection again from your MCP client.
                    </p>
                    <UButton
                        to="/admin"
                        color="neutral"
                        variant="outline"
                        size="md"
                        block
                        class="mt-5"
                    >
                        Back to console
                    </UButton>
                </template>

                <template v-else>
                    <div class="flex items-center justify-between gap-3">
                        <div class="min-w-0">
                            <h1 class="text-base font-semibold tracking-tight text-[var(--ui-text-highlighted)] truncate">
                                Authorize {{ loadingClient ? "client" : clientDisplayName }}
                            </h1>
                            <p class="mt-1 text-sm text-[var(--ui-text-muted)]">
                                Requesting owner access to voicett MCP tools.
                            </p>
                        </div>
                        <UAvatar
                            v-if="clientInfo?.icon"
                            :src="clientInfo.icon"
                            :alt="clientDisplayName"
                            size="md"
                        />
                    </div>

                    <div
                        v-if="clientInfo?.client_uri"
                        class="mt-3 text-xs text-[var(--ui-text-dimmed)] truncate"
                    >
                        {{ clientInfo.client_uri }}
                    </div>

                    <USeparator class="my-4" />

                    <div class="space-y-3 text-sm">
                        <div class="flex items-center justify-between gap-3">
                            <span class="text-[var(--ui-text-muted)]">Account</span>
                            <div class="flex items-center gap-2 min-w-0">
                                <UAvatar
                                    :src="userImage"
                                    :alt="userDisplayName"
                                    size="2xs"
                                />
                                <span class="font-medium text-[var(--ui-text-highlighted)] truncate">
                                    {{ userDisplayName }}
                                </span>
                            </div>
                        </div>

                        <div class="flex items-start justify-between gap-3">
                            <span class="text-[var(--ui-text-muted)] shrink-0">Access</span>
                            <div class="text-right text-xs text-[var(--ui-text-toned)]">
                                Monitor overview, uptime, usage, Railway cost, and manage feedback.
                            </div>
                        </div>

                        <div
                            v-if="requestedScopes.length > 0"
                            class="flex items-start justify-between gap-3"
                        >
                            <span class="text-[var(--ui-text-muted)] shrink-0">Scopes</span>
                            <div class="flex flex-wrap justify-end gap-1">
                                <span
                                    v-for="scope in requestedScopes"
                                    :key="scope"
                                    class="px-1.5 py-0.5 text-xs font-mono rounded border border-[var(--ui-border)] text-[var(--ui-text-toned)]"
                                >
                                    {{ scope }}
                                </span>
                            </div>
                        </div>
                    </div>

                    <UAlert
                        v-if="errorMessage"
                        color="error"
                        variant="subtle"
                        :description="errorMessage"
                        class="mt-4"
                    />

                    <div class="mt-5 grid grid-cols-2 gap-2.5">
                        <UButton
                            color="neutral"
                            variant="outline"
                            size="md"
                            block
                            :loading="submitting === 'deny'"
                            :disabled="submitting !== null"
                            @click="submitConsent(false)"
                        >
                            Deny
                        </UButton>
                        <UButton
                            color="neutral"
                            variant="solid"
                            size="md"
                            block
                            :loading="submitting === 'approve'"
                            :disabled="submitting !== null"
                            @click="submitConsent(true)"
                        >
                            Approve
                        </UButton>
                    </div>
                </template>
            </div>
        </div>
    </main>
</template>
