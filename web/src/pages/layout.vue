<script setup lang="ts">
import { useRouter } from "@void/vue";
import { provide } from "vue";

interface NuxtUiRouterOptions {
    href: string;
    external: boolean;
    target?: string;
}

const router = useRouter();

/**
 * Connects Nuxt UI's router:false <ULink> / <UButton :to> / <UNavigationMenu>
 * directly to Void's client-side SPA router while keeping native <a> semantics.
 */
provide(
    "nuxtui:router",
    (e: MouseEvent, opts: NuxtUiRouterOptions) => {
        if (!opts.href || opts.external || (opts.target && opts.target !== "_self")) {
            return;
        }
        if (
            e.defaultPrevented ||
            e.metaKey ||
            e.ctrlKey ||
            e.shiftKey ||
            e.altKey ||
            e.button !== 0
        ) {
            return;
        }
        const targetUrl = new URL(opts.href, window.location.href);
        if (targetUrl.origin !== window.location.origin) {
            return;
        }
        e.preventDefault();
        void router.visit(opts.href);
    },
);
</script>

<template>
    <UApp :toaster="null" :tooltip="{ delayDuration: 300 }">
        <slot />
    </UApp>
</template>
