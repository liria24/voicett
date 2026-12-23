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
            clientError.value =
                "ログインを開始できませんでした。しばらく待ってから再度お試しください。";
            loading.value = false;
        }
    } catch {
        clientError.value =
            "ログイン処理中に問題が発生しました。しばらく待ってから再度お試しください。";
        loading.value = false;
    }
}
</script>

<template>
    <div
        class="flex min-h-screen items-center justify-center bg-slate-50 px-4 py-12 dark:bg-slate-950"
    >
        <div class="w-full max-w-md">
            <UCard>
                <div class="text-center">
                    <div
                        class="mx-auto mb-4 flex h-12 w-12 items-center justify-center rounded-2xl bg-indigo-600 text-white shadow-sm"
                    >
                        <UIcon name="i-lucide-shield-check" class="h-6 w-6" />
                    </div>
                    <h1 class="text-xl font-bold tracking-tight">voicett 管理コンソール</h1>
                    <p class="mt-2 text-sm text-slate-600 dark:text-slate-400">
                        Discord OAuth で認証し、Bot のオーナー権限を確認して管理画面を開きます。
                    </p>
                </div>

                <UAlert
                    v-if="props.errorMessage || clientError"
                    class="mt-5"
                    color="error"
                    variant="subtle"
                    icon="i-lucide-alert-circle"
                    :description="clientError ?? props.errorMessage ?? ''"
                />

                <div class="mt-6 space-y-3">
                    <UButton
                        block
                        size="lg"
                        color="primary"
                        icon="i-lucide-log-in"
                        :loading="loading"
                        @click="signInWithDiscord"
                    >
                        Discord でログイン
                    </UButton>

                    <UButton
                        as="a"
                        href="/invite"
                        block
                        size="sm"
                        color="neutral"
                        variant="ghost"
                        icon="i-lucide-user-plus"
                    >
                        サーバーへ Bot を招待する
                    </UButton>
                </div>

                <p class="mt-6 text-center text-xs text-slate-500 dark:text-slate-400">
                    許可されるのは Discord Application のオーナーおよび承認済み Team 管理者のみです。
                </p>
            </UCard>
        </div>
    </div>
</template>
