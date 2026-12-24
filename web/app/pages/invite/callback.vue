<script setup lang="ts">
import type { InviteCallbackProps } from "~~/shared/types/dashboard";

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
            heading: "Unable to add bot",
            message: "Authorization did not complete. Try again.",
        },
);

useHead({
    title: computed(() => {
        const prefix =
            result.value.status === "success"
                ? "Added"
                : result.value.status === "cancelled"
                  ? "Cancelled"
                  : "Invite error";
        return `${prefix} - voicett`;
    }),
    htmlAttrs: {
        lang: "en",
    },
    link: [
        { rel: "dns-prefetch", href: "https://cdn.discordapp.com" },
        { rel: "preconnect", href: "https://cdn.discordapp.com", crossorigin: "" },
    ],
});

const quickCommands = [
    { command: "/join", description: "Start reading in your voice channel" },
    { command: "/voice", description: "Change voice and speaking speed" },
    { command: "/settings", description: "Configure server defaults" },
    { command: "/dict", description: "Manage custom pronunciations" },
];
</script>

<template>
    <main
        class="flex min-h-screen items-center justify-center bg-neutral-50 px-4 py-12 dark:bg-black"
    >
        <div class="w-full max-w-110">
            <div class="mb-6 flex items-center gap-2">
                <BrandIcon size="sm" />
                <span
                    class="text-[15px] font-semibold tracking-tight text-neutral-950 dark:text-white"
                >
                    voicett
                </span>
            </div>

            <div
                class="rounded-2xl border border-neutral-200 bg-white p-8 dark:border-neutral-800 dark:bg-neutral-950"
            >
                <div class="mb-5">
                    <UAvatar
                        v-if="result.guildIconUrl && result.status === 'success'"
                        :src="result.guildIconUrl"
                        :alt="result.guildName ?? 'Discord server'"
                        size="3xl"
                        class="rounded-xl ring-1 ring-neutral-200 dark:ring-neutral-800"
                    />
                    <UIcon
                        v-else
                        :name="
                            result.status === 'success'
                                ? 'i-ph-check-circle'
                                : result.status === 'cancelled'
                                  ? 'i-ph-minus-circle'
                                  : 'i-ph-warning-circle'
                        "
                        class="h-6 w-6"
                        :class="{
                            'text-emerald-600 dark:text-emerald-400': result.status === 'success',
                            'text-neutral-500 dark:text-neutral-400': result.status === 'cancelled',
                            'text-rose-600 dark:text-rose-400': result.status === 'error',
                        }"
                    />
                </div>

                <h1
                    class="text-[22px] font-semibold leading-snug tracking-tight text-neutral-950 dark:text-white"
                >
                    {{ result.heading }}
                </h1>
                <p class="mt-2 text-[14px] leading-relaxed text-neutral-500 dark:text-neutral-400">
                    {{ result.message }}
                </p>

                <dl
                    v-if="result.status === 'success'"
                    class="mt-6 divide-y divide-neutral-100 border-y border-neutral-200 dark:divide-neutral-900 dark:border-neutral-800"
                >
                    <div
                        v-for="item in quickCommands"
                        :key="item.command"
                        class="flex items-baseline justify-between gap-4 py-2.5 text-[13px]"
                    >
                        <dt class="shrink-0 font-mono font-medium text-neutral-950 dark:text-white">
                            {{ item.command }}
                        </dt>
                        <dd class="text-right text-neutral-500 dark:text-neutral-400">
                            {{ item.description }}
                        </dd>
                    </div>
                </dl>

                <div class="mt-6">
                    <UButton
                        v-if="result.status === 'success' && result.discordServerUrl"
                        :to="result.discordServerUrl"
                        external
                        target="_blank"
                        color="primary"
                        variant="solid"
                        size="lg"
                        block
                        label="Open Discord"
                        class="h-10 justify-center text-[14px]"
                    />
                    <UButton
                        v-else
                        to="/invite"
                        external
                        color="primary"
                        variant="solid"
                        size="lg"
                        block
                        label="Try again"
                        class="h-10 justify-center text-[14px]"
                    />
                </div>
            </div>
        </div>
    </main>
</template>
