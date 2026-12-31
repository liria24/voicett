<script setup lang="ts">
import { t } from "vite-hub/i18n";
import type { PublicUptimeResponse } from "~~/shared/types/voicett";

definePageMeta({
    auth: false,
});

const { locale } = useLocale();
const isPreview = useState<boolean>("voicett-preview-mode", () =>
    import.meta.server ? useRequestEvent()?.res.headers.get("x-voicett-preview") === "1" : false,
);

useHead({
    title: () => t`稼働状況 - voicett`,
    htmlAttrs: {
        lang: () => locale.value,
    },
    meta: [
        {
            name: "description",
            content: () =>
                t`Discord読み上げBot「voicett」の現在の稼働状況とこれまでの稼働履歴です。`,
        },
        {
            name: "robots",
            content: () => (isPreview.value ? "noindex, nofollow" : "index, follow"),
        },
    ],
});

const { data: currentData, status: fetchStatus } = await useFetch<PublicUptimeResponse>(
    "/api/public/uptime",
    {
        query: { window: "72h" },
        key: "public-uptime-72h",
    },
);

if (import.meta.server) {
    const cacheControl = useResponseHeader("Cache-Control");
    const cdnCacheControl = useResponseHeader("CDN-Cache-Control");
    const vary = useResponseHeader("Vary");
    vary.value = "Accept-Language, Cookie";
    if (!currentData.value) {
        cacheControl.value = "no-store";
        cdnCacheControl.value = "no-store";
    } else if (currentData.value.status === "outage") {
        cacheControl.value = "public, max-age=15, s-maxage=15, stale-while-revalidate=60";
        cdnCacheControl.value = "public, max-age=15, stale-while-revalidate=60";
    } else {
        cacheControl.value = "public, max-age=30, s-maxage=60, stale-while-revalidate=300";
        cdnCacheControl.value = "public, max-age=60, stale-while-revalidate=300";
    }
}

const statusMeta = computed<{ heading: string; detail: string | null }>(() => {
    switch (currentData.value?.status) {
        case "operational":
            return {
                heading: t`正常に稼働しています`,
                detail: null,
            };
        case "degraded":
            return {
                heading: t`一部で不安定な状態です`,
                detail: t`一部のボイスチャンネルで読み上げが途切れる場合があります。`,
            };
        case "outage":
            return {
                heading: t`現在サービスが停止しています`,
                detail: t`現在Botへ接続できません。復旧に向けて対応しています。`,
            };
        default:
            if (fetchStatus.value === "error") {
                return {
                    heading: t`稼働状況を確認できませんでした`,
                    detail: t`しばらくしてから再読み込みしてください。`,
                };
            }
            return {
                heading: t`稼働状況を確認中`,
                detail: null,
            };
    }
});

const uptime = computed(() => currentData.value?.uptime ?? null);
const serviceStatus = computed(() => currentData.value?.status ?? null);
</script>

<template>
    <div class="voicett-public min-h-dvh px-4 py-6 sm:px-8 sm:py-8">
        <div
            class="mx-auto flex min-h-[calc(100dvh-3rem)] w-full max-w-205 flex-col sm:min-h-[calc(100dvh-4rem)]"
        >
            <PublicPageHeader
                active-page="uptime"
                action-href="/invite"
                :action-label="t`Botを招待`"
            />

            <main class="flex flex-1 flex-col justify-center gap-10 py-12 sm:gap-12 sm:py-16">
                <section>
                    <h1
                        class="text-[clamp(1.75rem,4.6vw,2.625rem)] font-medium leading-[1.18] tracking-[-0.04em] text-(--pub-ink)"
                    >
                        {{ statusMeta.heading }}
                    </h1>

                    <p
                        v-if="statusMeta.detail"
                        class="mt-3.5 max-w-[52ch] text-[15px] leading-[1.65] text-(--pub-ink-muted)"
                    >
                        {{ statusMeta.detail }}
                    </p>

                    <p
                        v-if="currentData?.stale"
                        role="status"
                        class="mt-4 inline-flex items-center gap-2 text-[13px] text-(--pub-warn-text)"
                    >
                        <span
                            class="inline-block h-2 w-2 shrink-0 bg-(--pub-warn)"
                            aria-hidden="true"
                        />
                        <span>
                            {{
                                t`監視データの同期が遅れています。直近に記録された履歴を表示しています。`
                            }}
                        </span>
                    </p>
                </section>

                <PublicUptimeTimeline
                    :uptime="uptime"
                    :status="serviceStatus"
                    :locale="locale"
                    :loading="fetchStatus === 'pending' && !uptime"
                />
            </main>

            <PublicPageFooter active-page="uptime" />
        </div>
    </div>
</template>
