<script setup lang="ts">
import type { NuxtError } from "#app";

const props = defineProps<{
    error: NuxtError;
}>();

const statusCode = computed(() => props.error.statusCode ?? 500);
const isNotFound = computed(() => statusCode.value === 404);

const heading = computed(() => (isNotFound.value ? "Page not found" : "Something went wrong"));

const description = computed(() =>
    isNotFound.value
        ? "The page you requested does not exist or may have moved."
        : "An unexpected error occurred while loading this page. Try again shortly.",
);

useHead({
    title: () => `${statusCode.value} - voicett`,
    htmlAttrs: {
        lang: "en",
    },
    meta: [{ name: "robots", content: "noindex, nofollow" }],
});

function returnToStatus(): void {
    void clearError({ redirect: "/uptime" });
}
</script>

<template>
    <div
        class="flex min-h-dvh flex-col items-center justify-center bg-neutral-50 px-4 py-12 text-neutral-950 dark:bg-black dark:text-neutral-50"
    >
        <main class="w-full max-w-105">
            <div class="mb-6 flex items-center gap-2.5">
                <BrandIcon size="sm" />
                <span class="text-[15px] font-semibold tracking-tight">voicett</span>
            </div>

            <section
                class="rounded-2xl border border-neutral-200 bg-white p-8 dark:border-neutral-800 dark:bg-neutral-950"
            >
                <p
                    class="text-[13px] font-medium tabular-nums text-neutral-500 dark:text-neutral-400"
                >
                    {{ statusCode }}
                </p>
                <h1 class="mt-2 text-[22px] font-semibold leading-snug tracking-tight">
                    {{ heading }}
                </h1>
                <p class="mt-2 text-[14px] leading-relaxed text-neutral-600 dark:text-neutral-400">
                    {{ description }}
                </p>

                <div class="mt-6 flex flex-wrap items-center gap-3">
                    <button
                        type="button"
                        class="inline-flex h-10 cursor-pointer items-center justify-center rounded-lg bg-neutral-950 px-4 text-[14px] font-medium text-white transition-colors duration-150 hover:bg-neutral-800 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:bg-white dark:text-neutral-950 dark:hover:bg-neutral-200 dark:focus-visible:outline-white"
                        @click="returnToStatus"
                    >
                        View service status
                    </button>

                    <a
                        href="/invite"
                        class="inline-flex h-10 items-center justify-center rounded-lg border border-neutral-200 px-4 text-[14px] font-medium text-neutral-700 transition-colors duration-150 hover:bg-neutral-100 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:border-neutral-800 dark:text-neutral-300 dark:hover:bg-neutral-900 dark:focus-visible:outline-white"
                    >
                        Invite bot
                    </a>
                </div>
            </section>
        </main>
    </div>
</template>
