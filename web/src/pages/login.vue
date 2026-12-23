<script setup lang="ts">
import { ref } from "vue";

const props = defineProps<{
    errorMessage: string | null;
}>();

const loading = ref(false);
const clientError = ref<string | null>(null);

async function signInWithDiscord(): Promise<void> {
    loading.value = true;
    clientError.value = null;
    try {
        const { auth } = await import("void/client/vue");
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

                <UAlert
                    v-if="props.errorMessage || clientError"
                    color="error"
                    variant="subtle"
                    :description="clientError ?? props.errorMessage ?? undefined"
                    class="mt-6"
                />

                <UButton
                    color="primary"
                    variant="solid"
                    size="lg"
                    block
                    :loading="loading"
                    label="Continue with Discord"
                    class="mt-7 h-10 justify-center text-[14px]"
                    @click="signInWithDiscord"
                />
            </div>

            <div class="mt-4 text-center">
                <UButton
                    to="/invite"
                    external
                    color="neutral"
                    variant="link"
                    size="sm"
                    trailing-icon="i-ph-arrow-up-right"
                    label="Invite bot"
                    class="text-neutral-500 hover:text-neutral-950 dark:text-neutral-400 dark:hover:text-white"
                />
            </div>
        </div>
    </main>
</template>
