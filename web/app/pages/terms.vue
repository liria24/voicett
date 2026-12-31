<script setup lang="ts">
import { t } from "vite-hub/i18n";
import { TERMS_DOCUMENT } from "~~/shared/content/legal";

definePageMeta({
    auth: false,
});

const { locale } = useLocale();
const isPreview = useState<boolean>("voicett-preview-mode", () =>
    import.meta.server ? useRequestEvent()?.res.headers.get("x-voicett-preview") === "1" : false,
);

useHead({
    title: () => t`利用規約 - voicett`,
    htmlAttrs: {
        lang: () => locale.value,
    },
    meta: [
        {
            name: "description",
            content: () =>
                t`Discord読み上げBotおよび配信コメント読み上げ「voicett」の利用規約です。`,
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
    <PublicLegalDocument :doc="TERMS_DOCUMENT" :locale="locale" active-page="terms" />
</template>
