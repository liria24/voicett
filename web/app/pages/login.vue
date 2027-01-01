<script setup lang="ts">
import { extractOAuthQueryError } from "~~/shared/utils/oauth-query";

import { resolveSafeRedirectTarget } from "~/utils/redirect";

useHead({
    title: "Sign in - voicett",
    htmlAttrs: {
        lang: "en",
    },
});

const DISCORD_SNOWFLAKE_RE = /^\d{17,22}$/;

function hasDiscordOwnerIdentity(sessionUser: unknown): boolean {
    if (!sessionUser || typeof sessionUser !== "object") {
        return false;
    }
    const raw = (sessionUser as Record<string, unknown>).discordId;
    return typeof raw === "string" && DISCORD_SNOWFLAKE_RE.test(raw.trim());
}

const route = useRoute();
const { signIn, signOut, loggedIn, ready, refresh, user } = useUserSession();

const loading = ref(false);
const switchingAccount = ref(false);
const devLoading = ref(false);
const previewLoading = ref(false);
const devAuthAvailable = ref(false);
const clientError = ref<string | null>(null);
const previewAuthAvailable = useState<boolean>("voicett-preview-auth", () =>
    import.meta.server ? useRequestEvent()?.res.headers.get("x-voicett-preview") === "1" : false,
);

const hasOAuthQuery = computed(
    () => typeof route.query.sig === "string" && route.query.sig.length > 0,
);

const safeRedirectTarget = computed(() => resolveSafeRedirectTarget(route.query.redirect));

const queryErrorMessage = computed<string | null>(() => {
    const code = extractOAuthQueryError(route.query.error);
    if (!code) {
        return null;
    }
    if (code === "forbidden" || code === "bot_owner_required" || code === "auth_not_member") {
        return "This Discord account does not have bot owner access.";
    }
    if (code === "access_denied") {
        return "Sign-in cancelled.";
    }
    return "Sign-in failed. Try again.";
});

const hasOwnerSession = computed(() => hasDiscordOwnerIdentity(user.value));
const isNonOwnerSignedIn = computed(() => ready.value && loggedIn.value && !hasOwnerSession.value);

if (import.meta.server) {
    const existing = await refresh();
    if (existing?.user && !queryErrorMessage.value && hasDiscordOwnerIdentity(existing.user)) {
        const search = route.fullPath.slice(route.path.length);
        const target = hasOAuthQuery.value ? `/oauth/consent${search}` : safeRedirectTarget.value;
        await navigateTo(target, { replace: true });
    }
}

watch(
    [ready, loggedIn, hasOwnerSession, queryErrorMessage],
    async ([isReady, isLoggedIn, isOwner, qErr]) => {
        if (!import.meta.client || !isReady || !isLoggedIn || !isOwner || qErr) {
            return;
        }
        if (hasOAuthQuery.value) {
            await navigateTo(`/oauth/consent${window.location.search}`, { replace: true });
            return;
        }
        await navigateTo(safeRedirectTarget.value, { replace: true });
    },
    { immediate: true },
);

if (import.meta.dev && import.meta.client) {
    onMounted(async () => {
        try {
            const res = await fetch("/api/dev/session", { credentials: "same-origin" });
            if (!res.ok) {
                return;
            }
            const data = (await res.json()) as { enabled?: boolean };
            devAuthAvailable.value = data.enabled === true;
        } catch {
            // Keep local dev bypass hidden if probe fails.
        }
    });
}

async function signOutCurrentSession(): Promise<void> {
    switchingAccount.value = true;
    clientError.value = null;
    try {
        await signOut({ redirectTo: "/login" });
        await refresh();
    } catch {
        clientError.value = "Unable to sign out right now. Try again.";
    } finally {
        switchingAccount.value = false;
    }
}

async function signInWithDevOwner(): Promise<void> {
    if (!import.meta.dev) {
        return;
    }
    devLoading.value = true;
    clientError.value = null;
    try {
        const res = await fetch("/api/dev/session", {
            method: "POST",
            credentials: "same-origin",
        });
        if (!res.ok) {
            clientError.value = "Local dev sign-in is unavailable.";
            devLoading.value = false;
            return;
        }
        await refresh();
        const target = hasOAuthQuery.value
            ? `/oauth/consent${window.location.search}`
            : safeRedirectTarget.value;
        await navigateTo(target, { replace: true });
    } catch {
        clientError.value = "Local dev sign-in failed.";
        devLoading.value = false;
    }
}

async function signInWithCloudflareAccess(): Promise<void> {
    if (!previewAuthAvailable.value) {
        return;
    }
    previewLoading.value = true;
    clientError.value = null;
    try {
        const res = await fetch("/api/preview/session", {
            method: "POST",
            credentials: "same-origin",
        });
        if (!res.ok) {
            clientError.value = "Preview Cloudflare Access sign-in failed.";
            previewLoading.value = false;
            return;
        }
        await refresh();
        await navigateTo(safeRedirectTarget.value, { replace: true });
    } catch {
        clientError.value = "Preview Cloudflare Access sign-in failed.";
        previewLoading.value = false;
    }
}

async function signInWithDiscord(): Promise<void> {
    loading.value = true;
    clientError.value = null;
    try {
        if (loggedIn.value && !hasOwnerSession.value) {
            await signOut();
        }
        const res = await signIn.social({
            provider: "discord",
            callbackURL: safeRedirectTarget.value,
            errorCallbackURL: "/login",
        });
        if (res?.error) {
            clientError.value = "Unable to start sign-in. Try again.";
            loading.value = false;
        }
    } catch {
        clientError.value = "Sign-in failed. Try again.";
        loading.value = false;
    }
}
</script>

<template>
    <main
        class="flex min-h-screen flex-col items-center justify-center bg-neutral-100 px-4 py-12 dark:bg-black"
    >
        <div class="w-full max-w-90">
            <div
                class="rounded-2xl border border-neutral-200 bg-white p-8 dark:border-neutral-800 dark:bg-neutral-950"
            >
                <div class="flex items-center gap-2.5">
                    <BrandIcon size="md" />
                    <h1
                        class="text-trim text-[26px] font-semibold leading-tight tracking-[-0.03em] text-neutral-950 dark:text-white"
                    >
                        voicett
                    </h1>
                </div>
                <p class="mt-2 text-[14px]/5 text-neutral-500 dark:text-neutral-400">
                    {{
                        previewAuthAvailable
                            ? "Preview console · Isolated D1"
                            : hasOAuthQuery
                              ? "Authorize MCP client"
                              : "Owner console"
                    }}
                </p>

                <UAlert
                    v-if="clientError || queryErrorMessage"
                    color="error"
                    variant="subtle"
                    icon="i-ph-warning-circle"
                    :description="clientError ?? queryErrorMessage ?? undefined"
                    class="mt-6"
                />

                <div
                    v-if="isNonOwnerSignedIn"
                    class="mt-6 rounded-xl border border-neutral-200 bg-neutral-50 p-4 text-[13px]/5 text-neutral-700 dark:border-neutral-800 dark:bg-neutral-900/60 dark:text-neutral-300"
                >
                    <p class="font-medium text-neutral-950 dark:text-white">
                        Signed in as {{ user?.name || "Live TTS account" }}
                    </p>
                    <p class="mt-1 text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                        This session does not have owner console access. Switch to a Discord owner
                        account or return to Live TTS.
                    </p>
                    <div class="mt-3 flex flex-wrap gap-2">
                        <UButton
                            color="neutral"
                            variant="outline"
                            size="sm"
                            :loading="switchingAccount"
                            :disabled="loading"
                            label="Sign out"
                            @click="signOutCurrentSession"
                        />
                        <UButton
                            to="/live"
                            color="neutral"
                            variant="ghost"
                            size="sm"
                            label="Open Live TTS"
                        />
                    </div>
                </div>

                <UButton
                    v-if="previewAuthAvailable"
                    color="primary"
                    variant="solid"
                    size="lg"
                    block
                    icon="i-ph-shield-check"
                    :loading="previewLoading"
                    :disabled="loading || devLoading || switchingAccount"
                    label="Continue with Cloudflare Access"
                    class="mt-7 h-10 justify-center text-[14px]"
                    @click="signInWithCloudflareAccess"
                />

                <UButton
                    v-else
                    color="primary"
                    variant="solid"
                    size="lg"
                    block
                    :loading="loading"
                    :disabled="devLoading || switchingAccount"
                    :label="
                        isNonOwnerSignedIn ? 'Switch to Discord owner' : 'Continue with Discord'
                    "
                    class="mt-7 h-10 justify-center text-[14px]"
                    @click="signInWithDiscord"
                />

                <UButton
                    v-if="devAuthAvailable"
                    color="neutral"
                    variant="outline"
                    size="lg"
                    block
                    :loading="devLoading"
                    :disabled="loading || switchingAccount"
                    label="Continue as local dev owner"
                    class="mt-2.5 h-10 justify-center text-[14px]"
                    @click="signInWithDevOwner"
                />
            </div>

            <div class="mt-4 flex items-center justify-center gap-3">
                <UButton
                    to="/uptime"
                    color="neutral"
                    variant="link"
                    size="sm"
                    label="Status"
                    class="h-auto px-0 py-1 text-neutral-500 hover:text-neutral-950 dark:text-neutral-400 dark:hover:text-white"
                />
                <span class="text-neutral-300 dark:text-neutral-700" aria-hidden="true">·</span>
                <UButton
                    to="/invite"
                    external
                    color="neutral"
                    variant="link"
                    size="sm"
                    trailing-icon="i-ph-arrow-up-right"
                    label="Invite bot"
                    class="h-auto px-0 py-1 text-neutral-500 hover:text-neutral-950 dark:text-neutral-400 dark:hover:text-white"
                />
            </div>
        </div>
    </main>
</template>
