<script setup lang="ts">
import { t } from "vite-hub/i18n";
import type { InviteCallbackProps } from "~~/shared/types/dashboard";

definePageMeta({
    auth: false,
});

const { locale } = useLocale();
const route = useRoute();
const requestEvent = import.meta.server ? useRequestEvent() : undefined;

const queryParams: Record<string, string> = {};
for (const [key, val] of Object.entries(route.query)) {
    if (typeof val === "string") {
        queryParams[key] = val;
    } else if (Array.isArray(val) && typeof val[0] === "string") {
        queryParams[key] = val[0];
    }
}

const { data } = await useFetch<InviteCallbackProps>("/api/invite/callback", {
    query: queryParams,
    watch: false,
    onResponse({ response }) {
        if (!requestEvent) {
            return;
        }
        const cookies =
            typeof response.headers.getSetCookie === "function"
                ? response.headers.getSetCookie()
                : [];
        if (cookies.length > 0) {
            for (const cookie of cookies) {
                requestEvent.res.headers.append("Set-Cookie", cookie);
            }
        } else {
            const setCookie = response.headers.get("set-cookie");
            if (setCookie) {
                requestEvent.res.headers.append("Set-Cookie", setCookie);
            }
        }
        requestEvent.res.headers.set("Cache-Control", "no-store");
        requestEvent.res.headers.set("Referrer-Policy", "no-referrer");
    },
});

const result = computed<InviteCallbackProps>(
    () =>
        data.value ?? {
            status: "error",
            code: "oauth_error",
            heading: "Unable to add bot",
            message: "Authorization did not complete. Try again.",
        },
);

const guildIconFailed = ref(false);

watch(
    () => result.value.guildIconUrl,
    () => {
        guildIconFailed.value = false;
    },
);

const showGuildIcon = computed(
    () =>
        result.value.status === "success" &&
        Boolean(result.value.guildIconUrl) &&
        !guildIconFailed.value,
);

const discordUrl = computed(() => result.value.discordServerUrl || "https://discord.com/app");

const localizedCopy = computed(() => {
    const guildName = result.value.guildName;
    switch (result.value.code) {
        case "added":
            return {
                heading: guildName ? t`${guildName} に追加しました` : t`サーバーに追加しました`,
                message: t`ボイスチャンネルに参加して /join を実行すると読み上げが始まります。`,
            };
        case "cancelled":
            return {
                heading: t`招待をキャンセルしました`,
                message: t`サーバーへの変更は行われていません。`,
            };
        case "session_expired":
            return {
                heading: t`招待の有効期限が切れました`,
                message: t`もう一度招待リンクを開き直してください。`,
            };
        case "missing_code":
            return {
                heading: t`招待を完了できませんでした`,
                message: t`Discordからの応答が不完全でした。もう一度お試しください。`,
            };
        case "oauth_error":
            return {
                heading: t`Botを追加できませんでした`,
                message: t`認証が完了しませんでした。もう一度お試しください。`,
            };
        default:
            return {
                heading: result.value.heading,
                message: result.value.message,
            };
    }
});

useHead({
    title: () => {
        if (result.value.status === "success") {
            return t`追加完了 - voicett`;
        }
        if (result.value.status === "cancelled") {
            return t`招待キャンセル - voicett`;
        }
        return t`招待エラー - voicett`;
    },
    htmlAttrs: {
        lang: () => locale.value,
    },
    link: () =>
        showGuildIcon.value
            ? [
                  { rel: "dns-prefetch", href: "https://cdn.discordapp.com" },
                  { rel: "preconnect", href: "https://cdn.discordapp.com" },
              ]
            : [],
});

const quickCommands = computed(() => [
    { command: "/join", description: t`参加中のボイスチャンネルで読み上げを開始` },
    { command: "/voice", description: t`声の種類や読み上げ速度を変更` },
    { command: "/settings", description: t`サーバーの標準設定を変更` },
    { command: "/dict", description: t`単語の読み方を登録・管理` },
]);
</script>

<template>
    <div class="voicett-public min-h-dvh px-4 py-6 sm:px-8 sm:py-8">
        <div
            class="mx-auto flex min-h-[calc(100dvh-3rem)] w-full max-w-205 flex-col justify-between sm:min-h-[calc(100dvh-4rem)]"
        >
            <PublicPageHeader
                action-href="/uptime"
                :action-label="t`稼働状況`"
                :action-external="false"
            />

            <main class="flex flex-1 flex-col justify-between">
                <section class="my-auto py-12 sm:py-16">
                    <div class="flex items-center gap-4">
                        <img
                            v-if="showGuildIcon"
                            :src="result.guildIconUrl"
                            :alt="result.guildName ?? t`Discordサーバー`"
                            width="44"
                            height="44"
                            decoding="async"
                            class="h-11 w-11 shrink-0 border border-(--pub-rule) object-cover"
                            @error="guildIconFailed = true"
                        />
                        <h1
                            class="min-w-0 wrap-anywhere text-[clamp(1.75rem,4.6vw,2.625rem)] font-medium leading-[1.18] tracking-[-0.04em] text-(--pub-ink)"
                        >
                            {{ localizedCopy.heading }}
                        </h1>
                    </div>

                    <p
                        class="mt-3.5 max-w-[52ch] text-[15px] leading-[1.65] text-(--pub-ink-muted)"
                    >
                        {{ localizedCopy.message }}
                    </p>

                    <div class="mt-6.5">
                        <a
                            v-if="result.status === 'success'"
                            :href="discordUrl"
                            target="_blank"
                            rel="noopener noreferrer"
                            class="inline-flex h-10.5 items-center gap-2 bg-(--pub-cta-bg) px-5 text-[14px] font-medium text-(--pub-cta-ink) transition-colors duration-150 hover:bg-(--pub-cta-hover) focus-visible:outline-2 focus-visible:outline-offset-4 focus-visible:outline-(--pub-ring)"
                        >
                            <span>{{ t`Discordを開く` }}</span>
                            <span aria-hidden="true">↗</span>
                        </a>
                        <a
                            v-else
                            href="/invite"
                            class="inline-flex h-10.5 items-center gap-2 bg-(--pub-cta-bg) px-5 text-[14px] font-medium text-(--pub-cta-ink) transition-colors duration-150 hover:bg-(--pub-cta-hover) focus-visible:outline-2 focus-visible:outline-offset-4 focus-visible:outline-(--pub-ring)"
                        >
                            <span>{{ t`もう一度招待する` }}</span>
                        </a>
                    </div>
                </section>

                <section
                    v-if="result.status === 'success'"
                    :aria-label="t`よく使うコマンド`"
                    class="border-t border-(--pub-rule)"
                >
                    <dl class="divide-y divide-(--pub-rule)">
                        <div
                            v-for="item in quickCommands"
                            :key="item.command"
                            class="grid grid-cols-1 gap-1 py-3.25 text-[14px] sm:grid-cols-[128px_1fr] sm:items-baseline sm:gap-4"
                        >
                            <dt class="font-semibold text-(--pub-ink)">
                                {{ item.command }}
                            </dt>
                            <dd class="text-(--pub-ink-muted)">
                                {{ item.description }}
                            </dd>
                        </div>
                    </dl>
                </section>

                <footer
                    v-else
                    class="flex items-baseline justify-between border-t border-(--pub-rule) pt-4 text-[13px] text-(--pub-ink-muted)"
                >
                    <span>voicett</span>
                </footer>
            </main>
        </div>
    </div>
</template>
