<script setup lang="ts">
import { t } from "vite-hub/i18n";

definePageMeta({
    auth: false,
});

const route = useRoute();
const { locale } = useLocale();
const { signIn, loggedIn, ready, refresh } = useUserSession();

const busyProvider = ref<"twitch" | "google" | null>(null);
const clientError = ref<string | null>(null);

const queryErrorMessage = computed<string | null>(() => {
    const raw = route.query.error;
    const code = typeof raw === "string" ? raw.trim().toLowerCase() : "";
    if (!code) {
        return null;
    }
    if (code === "access_denied") {
        return t`ログインがキャンセルされました。もう一度お試しください。`;
    }
    if (code === "session_expired") {
        return t`セッションの有効期限が切れました。再度ログインしてください。`;
    }
    return t`ログインを完了できませんでした。しばらくしてから再度お試しください。`;
});

if (import.meta.server) {
    const cacheControl = useResponseHeader("Cache-Control");
    const referrerPolicy = useResponseHeader("Referrer-Policy");
    const robots = useResponseHeader("X-Robots-Tag");
    const vary = useResponseHeader("Vary");
    cacheControl.value = "private, no-store";
    referrerPolicy.value = "no-referrer";
    robots.value = "noindex, nofollow";
    vary.value = "Accept-Language, Cookie";

    const existing = await refresh();
    if (existing?.user && !queryErrorMessage.value) {
        await navigateTo("/live", { replace: true });
    }
}

useHead({
    title: () => t`配信コメント読み上げにログイン - voicett`,
    htmlAttrs: {
        lang: () => locale.value,
    },
    meta: [
        { name: "robots", content: "noindex, nofollow" },
        { name: "referrer", content: "no-referrer" },
        {
            name: "description",
            content: () =>
                t`Twitch または Google アカウントでログインして、OBS 向けコメント読み上げを設定できます。`,
        },
    ],
});

watch(
    [ready, loggedIn, queryErrorMessage],
    async ([isReady, isLoggedIn, qErr]) => {
        if (!import.meta.client || !isReady || !isLoggedIn || qErr) {
            return;
        }
        await navigateTo("/live", { replace: true });
    },
    { immediate: true },
);

async function signInWith(provider: "twitch" | "google"): Promise<void> {
    if (busyProvider.value !== null) {
        return;
    }
    busyProvider.value = provider;
    clientError.value = null;
    try {
        const res = await signIn.social({
            provider,
            callbackURL: "/live",
            errorCallbackURL: "/live/login?error=oauth_failed",
        });
        if (res?.error) {
            clientError.value = t`ログイン画面を開けませんでした。設定状況をご確認のうえ再試行してください。`;
            busyProvider.value = null;
        }
    } catch {
        clientError.value = t`ログイン処理中にエラーが発生しました。もう一度お試しください。`;
        busyProvider.value = null;
    }
}
</script>

<template>
    <div class="voicett-public min-h-dvh px-4 py-6 sm:px-8 sm:py-8">
        <div
            class="mx-auto flex min-h-[calc(100dvh-3rem)] w-full max-w-205 flex-col sm:min-h-[calc(100dvh-4rem)]"
        >
            <PublicPageHeader active-page="live" />

            <main class="flex flex-1 flex-col justify-center py-12 sm:py-16">
                <section class="w-full max-w-120">
                    <p class="text-[12px] tracking-[0.04em] text-(--pub-ink-muted)">
                        {{ t`配信コメント読み上げ` }}
                    </p>
                    <h1
                        class="mt-2 text-[clamp(1.625rem,4vw,2.25rem)] font-medium leading-[1.2] tracking-[-0.04em] text-(--pub-ink)"
                    >
                        {{ t`配信コメント読み上げにログイン` }}
                    </h1>
                    <p class="mt-3 text-[14px] leading-[1.7] text-(--pub-ink-muted)">
                        {{
                            t`配信プラットフォームのアカウントでログインするだけで、OBS ブラウザソース用の読み上げ URL と音声設定を作成できます。Discord アカウントは不要です。`
                        }}
                    </p>

                    <div
                        v-if="clientError || queryErrorMessage"
                        role="alert"
                        class="mt-6 border border-(--pub-err) px-3.5 py-2.5 text-[13px] leading-[1.6] text-(--pub-err-text)"
                    >
                        {{ clientError || queryErrorMessage }}
                    </div>

                    <div class="mt-8 flex flex-col gap-3">
                        <button
                            type="button"
                            :disabled="busyProvider !== null"
                            class="inline-flex min-h-11 w-full cursor-pointer items-center justify-between border border-(--pub-cta-bg) bg-(--pub-cta-bg) px-4 py-2.5 text-[14px] font-medium text-(--pub-cta-ink) transition-colors duration-150 hover:bg-(--pub-cta-hover) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                            @click="signInWith('twitch')"
                        >
                            <span>
                                {{
                                    busyProvider === "twitch"
                                        ? t`Twitch へ移動中…`
                                        : t`Twitch でログイン`
                                }}
                            </span>
                            <span aria-hidden="true">→</span>
                        </button>

                        <button
                            type="button"
                            :disabled="busyProvider !== null"
                            class="inline-flex min-h-11 w-full cursor-pointer items-center justify-between border border-(--pub-rule-strong) bg-transparent px-4 py-2.5 text-[14px] font-medium text-(--pub-ink) transition-colors duration-150 hover:border-(--pub-ink) hover:bg-(--pub-rule)/35 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                            @click="signInWith('google')"
                        >
                            <span>
                                {{
                                    busyProvider === "google"
                                        ? t`Google へ移動中…`
                                        : t`Google (YouTube) でログイン`
                                }}
                            </span>
                            <span aria-hidden="true">→</span>
                        </button>
                    </div>

                    <p class="mt-4 text-[12px] leading-[1.65] text-(--pub-ink-muted)">
                        <template v-if="locale.toLowerCase().startsWith('en')">
                            By signing in, you agree to the
                            <a
                                href="/terms"
                                class="border-b border-(--pub-rule-strong) pb-px text-(--pub-ink) transition-opacity hover:opacity-80 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                            >
                                Terms of Service
                            </a>
                            and
                            <a
                                href="/privacy"
                                class="border-b border-(--pub-rule-strong) pb-px text-(--pub-ink) transition-opacity hover:opacity-80 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                            >
                                Privacy Policy</a
                            >.
                        </template>
                        <template v-else>
                            ログインすることで、
                            <a
                                href="/terms"
                                class="border-b border-(--pub-rule-strong) pb-px text-(--pub-ink) transition-opacity hover:opacity-80 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                            >
                                {{ t`利用規約` }}
                            </a>
                            および
                            <a
                                href="/privacy"
                                class="border-b border-(--pub-rule-strong) pb-px text-(--pub-ink) transition-opacity hover:opacity-80 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                            >
                                {{ t`プライバシーポリシー` }}
                            </a>
                            に同意したものとみなします。
                        </template>
                    </p>
                </section>
            </main>

            <PublicPageFooter active-page="live" />
        </div>
    </div>
</template>
