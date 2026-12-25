<script setup lang="ts">
import { t } from "vite-hub/i18n";
import type { PublicUptimeResponse } from "~~/shared/types/voicett";

definePageMeta({
    auth: false,
});

const { locale } = useLocale();

useHead({
    title: () => t`Status - voicett`,
    htmlAttrs: {
        lang: () => locale.value,
    },
    meta: [
        {
            name: "description",
            content: () =>
                t`Live availability and uptime history for the voicett Discord text-to-speech bot.`,
        },
        { name: "robots", content: "index, follow" },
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
                heading: t`All systems operational`,
                detail: null,
            };
        case "degraded":
            return {
                heading: t`Degraded performance`,
                detail: t`Some Discord voice channels may experience intermittent interruptions.`,
            };
        case "outage":
            return {
                heading: t`Service outage`,
                detail: t`The bot is currently unreachable. Service recovery is underway.`,
            };
        default:
            if (fetchStatus.value === "error") {
                return {
                    heading: t`Unable to check status`,
                    detail: t`Try reloading this page shortly.`,
                };
            }
            return {
                heading: t`Checking status`,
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
            class="mx-auto flex min-h-[calc(100dvh-3rem)] w-full max-w-205 flex-col justify-between sm:min-h-[calc(100dvh-4rem)]"
        >
            <PublicPageHeader action-href="/invite" :action-label="t`Invite bot`" />

            <main class="flex flex-1 flex-col justify-between">
                <section class="my-auto py-12 sm:py-16">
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
                                t`Status monitor sync is delayed. Showing latest recorded history.`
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
        </div>
    </div>
</template>
