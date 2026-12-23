<script setup lang="ts">
import { ref } from "vue";
import { auth } from "void/client/vue";

const props = defineProps<{
    errorMessage: string | null;
}>();

const loading = ref(false);
const clientError = ref<string | null>(null);

async function signInWithDiscord(): Promise<void> {
    loading.value = true;
    clientError.value = null;
    try {
        const res = await auth.signIn.social({
            provider: "discord",
            callbackURL: "/admin",
            errorCallbackURL: "/login?error=forbidden",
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
        class="flex min-h-screen flex-col items-center justify-center bg-neutral-50 px-4 py-12 dark:bg-black"
    >
        <div class="w-full max-w-[360px]">
            <div
                class="rounded-2xl border border-neutral-200 bg-white p-8 dark:border-neutral-800 dark:bg-neutral-950"
            >
                <h1 class="text-[26px] font-semibold leading-tight tracking-[-0.03em] text-neutral-950 dark:text-white">
                    voicett
                </h1>
                <p class="mt-1.5 text-[14px] text-neutral-500 dark:text-neutral-400">
                    Owner console
                </p>

                <div
                    v-if="props.errorMessage || clientError"
                    role="alert"
                    class="mt-6 rounded-lg border border-rose-200 bg-rose-50 px-3.5 py-2.5 text-[13px] text-rose-700 dark:border-rose-900/70 dark:bg-rose-950/50 dark:text-rose-300"
                >
                    {{ clientError ?? props.errorMessage }}
                </div>

                <button
                    type="button"
                    :disabled="loading"
                    class="mt-7 inline-flex h-10 w-full items-center justify-center rounded-lg bg-neutral-950 px-4 text-[14px] font-medium text-white transition-colors duration-150 hover:bg-neutral-800 disabled:opacity-50 dark:bg-white dark:text-neutral-950 dark:hover:bg-neutral-200"
                    @click="signInWithDiscord"
                >
                    <UIcon
                        v-if="loading"
                        name="i-lucide-loader-2"
                        class="mr-2 h-4 w-4 animate-spin"
                    />
                    <span>Continue with Discord</span>
                </button>
            </div>

            <div class="mt-4 text-center">
                <a
                    href="/invite"
                    class="inline-flex items-center gap-1 text-[13px] text-neutral-500 transition-colors duration-150 hover:text-neutral-950 dark:text-neutral-400 dark:hover:text-white"
                >
                    <span>Invite bot</span>
                    <UIcon name="i-lucide-arrow-up-right" class="h-3.5 w-3.5" />
                </a>
            </div>
        </div>
    </main>
</template>
