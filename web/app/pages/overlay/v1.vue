<script setup lang="ts">
import { t } from "vite-hub/i18n";

definePageMeta({
    auth: false,
});

const { locale } = useLocale();

const { data: overlayConfig } = await useFetch<{ wsUrl: string }>("/api/public/overlay-config", {
    key: "public-overlay-config",
    default: () => ({ wsUrl: "" }),
});

if (import.meta.server) {
    const referrerPolicy = useResponseHeader("Referrer-Policy");
    const robots = useResponseHeader("X-Robots-Tag");
    const vary = useResponseHeader("Vary");
    referrerPolicy.value = "no-referrer";
    robots.value = "noindex, nofollow";
    vary.value = "Accept-Language, Cookie";
}

useHead({
    title: () => t`音声オーバーレイ - voicett`,
    htmlAttrs: {
        lang: () => locale.value,
        class: "bg-transparent",
    },
    bodyAttrs: {
        class: "bg-transparent m-0 overflow-hidden",
    },
    meta: [
        { name: "robots", content: "noindex, nofollow" },
        { name: "referrer", content: "no-referrer" },
    ],
});
</script>

<template>
    <div class="min-h-dvh w-full bg-transparent">
        <ClientOnly>
            <PublicOverlayStage :ws-url="overlayConfig?.wsUrl ?? ''" />
        </ClientOnly>
    </div>
</template>
