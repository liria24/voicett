<script setup lang="ts">
import type { InviteCallbackProps } from "../../types/dashboard";

const props = defineProps<InviteCallbackProps>();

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
        <div class="w-full max-w-[440px]">
            <div
                class="rounded-2xl border border-neutral-200 bg-white p-8 dark:border-neutral-800 dark:bg-neutral-950"
            >
                <div class="mb-5">
                    <img
                        v-if="props.guildIconUrl && props.status === 'success'"
                        :src="props.guildIconUrl"
                        :alt="props.guildName ?? 'Discord server'"
                        class="h-12 w-12 rounded-xl object-cover ring-1 ring-neutral-200 dark:ring-neutral-800"
                    />
                    <UIcon
                        v-else
                        :name="
                            props.status === 'success'
                                ? 'i-lucide-check-circle-2'
                                : props.status === 'cancelled'
                                  ? 'i-lucide-minus-circle'
                                  : 'i-lucide-alert-circle'
                        "
                        class="h-6 w-6"
                        :class="{
                            'text-emerald-600 dark:text-emerald-400': props.status === 'success',
                            'text-neutral-500 dark:text-neutral-400': props.status === 'cancelled',
                            'text-rose-600 dark:text-rose-400': props.status === 'error',
                        }"
                    />
                </div>

                <h1 class="text-[22px] font-semibold leading-snug tracking-[-0.025em] text-neutral-950 dark:text-white">
                    {{ props.heading }}
                </h1>
                <p class="mt-2 text-[14px] leading-relaxed text-neutral-500 dark:text-neutral-400">
                    {{ props.message }}
                </p>

                <dl
                    v-if="props.status === 'success'"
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
                    <a
                        v-if="props.status === 'success' && props.discordServerUrl"
                        :href="props.discordServerUrl"
                        target="_blank"
                        rel="noopener noreferrer"
                        class="inline-flex h-10 w-full items-center justify-center rounded-lg bg-neutral-950 px-4 text-[14px] font-medium text-white transition-colors duration-150 hover:bg-neutral-800 dark:bg-white dark:text-neutral-950 dark:hover:bg-neutral-200"
                    >
                        Open Discord
                    </a>
                    <a
                        v-else
                        href="/invite"
                        class="inline-flex h-10 w-full items-center justify-center rounded-lg bg-neutral-950 px-4 text-[14px] font-medium text-white transition-colors duration-150 hover:bg-neutral-800 dark:bg-white dark:text-neutral-950 dark:hover:bg-neutral-200"
                    >
                        Try again
                    </a>
                </div>
            </div>
        </div>
    </main>
</template>
