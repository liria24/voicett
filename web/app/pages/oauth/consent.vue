<script setup lang="ts">
import { isSafeOAuthRedirectUrl } from "~/utils/redirect";

definePageMeta({
    auth: "user",
});

useHead({
    title: "Authorize MCP Client - voicett",
    htmlAttrs: {
        lang: "en",
    },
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
const { user } = useUserSession();
const authClient = useAuthClient();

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

const hasSignedQuery = computed(
    () => typeof route.query.sig === "string" && route.query.sig.length > 0,
);

const { data: fetchedClientInfo, pending: loadingClient } = await useFetch<PublicClientInfo>(
    "/api/auth/oauth2/public-client",
    {
        query: computed(() => ({ client_id: clientId.value })),
        key: computed(() => `oauth-public-client:${clientId.value}`),
        immediate: Boolean(clientId.value),
        watch: [clientId],
        default: () => ({}),
    },
);

const clientInfo = computed<PublicClientInfo | null>(() => {
    const val = fetchedClientInfo.value;
    if (!val || (!val.client_id && !val.client_name && !val.client_uri && !val.icon)) {
        return null;
    }
    return val;
});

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
            if (!isSafeOAuthRedirectUrl(targetUrl)) {
                errorMessage.value = "Authorization returned an unsafe redirect URL.";
                return;
            }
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
    <main
        class="flex min-h-dvh items-center justify-center bg-neutral-100 px-5 py-10 dark:bg-black"
    >
        <div class="w-full max-w-100">
            <div class="mb-6 flex items-center gap-2.5">
                <BrandIcon size="sm" />
                <span class="text-sm font-semibold tracking-tight text-(--ui-text-highlighted)">
                    voicett
                </span>
                <span class="text-micro text-trim text-(--ui-text-dimmed)">MCP</span>
            </div>

            <div
                class="rounded-xl border border-neutral-200 bg-white p-6 dark:border-neutral-800 dark:bg-neutral-950"
            >
                <template v-if="!hasSignedQuery">
                    <h1 class="text-base font-semibold tracking-tight text-(--ui-text-highlighted)">
                        Invalid authorization request
                    </h1>
                    <p class="mt-2 text-sm text-(--ui-text-muted)">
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
                            <h1
                                class="truncate text-base font-semibold tracking-tight text-(--ui-text-highlighted)"
                            >
                                Authorize {{ loadingClient ? "client" : clientDisplayName }}
                            </h1>
                            <p class="mt-1 text-sm text-(--ui-text-muted)">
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
                        class="font-id mt-3 truncate text-xs text-(--ui-text-dimmed)"
                    >
                        {{ clientInfo.client_uri }}
                    </div>

                    <USeparator class="my-4" />

                    <div class="space-y-3 text-sm">
                        <div class="flex items-center justify-between gap-3">
                            <span class="text-(--ui-text-muted)">Account</span>
                            <div class="flex min-w-0 items-center gap-2">
                                <UAvatar :src="userImage" :alt="userDisplayName" size="2xs" />
                                <span class="truncate font-medium text-(--ui-text-highlighted)">
                                    {{ userDisplayName }}
                                </span>
                            </div>
                        </div>

                        <div class="flex items-start justify-between gap-3">
                            <span class="shrink-0 text-(--ui-text-muted)">Access</span>
                            <div class="text-right text-xs/5 text-(--ui-text-toned)">
                                Monitor overview, uptime, usage, Railway cost, and manage feedback
                                and changelog entries.
                            </div>
                        </div>

                        <div
                            v-if="requestedScopes.length > 0"
                            class="flex items-start justify-between gap-3"
                        >
                            <span class="shrink-0 text-(--ui-text-muted)">Scopes</span>
                            <div class="flex flex-wrap justify-end gap-1.5">
                                <span
                                    v-for="scope in requestedScopes"
                                    :key="scope"
                                    class="font-id text-trim rounded border border-neutral-200 px-1.5 py-1 text-[12px]/4 text-(--ui-text-toned) dark:border-neutral-800"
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
                        icon="i-ph-warning-circle"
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
