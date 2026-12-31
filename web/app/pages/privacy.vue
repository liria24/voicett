<script setup lang="ts">
import { t } from "vite-hub/i18n";
import { PRIVACY_DOCUMENT } from "~~/shared/content/legal";

definePageMeta({
    auth: false,
});

const { locale } = useLocale();
const isPreview = useState<boolean>("voicett-preview-mode", () =>
    import.meta.server ? useRequestEvent()?.res.headers.get("x-voicett-preview") === "1" : false,
);

useHead({
    title: () => t`プライバシーポリシー - voicett`,
    htmlAttrs: {
        lang: () => locale.value,
    },
    meta: [
        {
            name: "description",
            content: () =>
                t`Discord読み上げBotおよび配信コメント読み上げ「voicett」のプライバシーポリシーです。`,
        },
        {
            name: "robots",
            content: () => (isPreview.value ? "noindex, nofollow" : "index, follow"),
        },
    ],
});

if (import.meta.server) {
    const cacheControl = useResponseHeader("Cache-Control");
    const cdnCacheControl = useResponseHeader("CDN-Cache-Control");
    const vary = useResponseHeader("Vary");
    vary.value = "Accept-Language, Cookie";
    cacheControl.value = "public, max-age=300, s-maxage=3600, stale-while-revalidate=86400";
    cdnCacheControl.value = "public, max-age=3600, stale-while-revalidate=86400";
}
</script>

<template>
    <PublicLegalDocument :doc="PRIVACY_DOCUMENT" :locale="locale" active-page="privacy" />
</template>
