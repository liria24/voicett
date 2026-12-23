<script setup lang="ts">
import { Link, useNavigation } from "@void/vue";
import { computed, ref } from "vue";
import { auth } from "void/client/vue";
import type { OwnerProfile } from "../types/dashboard";

export type AdminNavPath = "/admin" | "/admin/usage" | "/admin/cost" | "/admin/feedback";

const props = defineProps<{
    owner: OwnerProfile;
    activePath: AdminNavPath;
    title: string;
    loading?: boolean;
    showAutoRefresh?: boolean;
    autoRefresh?: boolean;
    lastUpdated?: string;
}>();

const emit = defineEmits<{
    refresh: [];
    "update:autoRefresh": [value: boolean];
}>();

const signingOut = ref(false);
const navigation = useNavigation();
const isNavigating = computed(() => navigation.state !== "idle");

interface NavItem {
    href: AdminNavPath;
    label: string;
}

const navItems: NavItem[] = [
    { href: "/admin", label: "Overview" },
    { href: "/admin/usage", label: "Usage" },
    { href: "/admin/cost", label: "Cost" },
    { href: "/admin/feedback", label: "Feedback" },
];

async function handleSignOut(): Promise<void> {
    signingOut.value = true;
    try {
        await auth.signOut();
    } finally {
        window.location.href = "/login";
    }
}
</script>

<template>
    <div class="min-h-screen bg-neutral-50 text-neutral-950 dark:bg-black dark:text-neutral-50">
        <header
            class="sticky top-0 z-30 border-b border-neutral-200 bg-white/90 backdrop-blur-md dark:border-neutral-800 dark:bg-black/90"
        >
            <div class="mx-auto flex h-14 max-w-6xl items-center justify-between gap-2 px-4 sm:gap-4 sm:px-6">
                <div class="flex h-full min-w-0 items-center gap-2.5 sm:gap-5">
                    <Link
                        href="/admin"
                        prefetch="hover"
                        cache-for="30s"
                        class="shrink-0 text-[15px] font-semibold tracking-[-0.025em] text-neutral-950 transition-opacity duration-150 hover:opacity-75 dark:text-white"
                    >
                        voicett
                    </Link>

                    <span
                        class="hidden h-4 w-px shrink-0 bg-neutral-200 sm:block dark:bg-neutral-800"
                        aria-hidden="true"
                    />

                    <nav
                        class="flex h-full items-center gap-2.5 overflow-x-auto overflow-y-hidden [scrollbar-width:none] sm:gap-5 [&::-webkit-scrollbar]:hidden"
                        aria-label="Primary navigation"
                    >
                        <Link
                            v-for="item in navItems"
                            :key="item.href"
                            :href="item.href"
                            prefetch="hover"
                            cache-for="30s"
                            class="relative flex h-full shrink-0 items-center text-[13px] font-medium transition-colors duration-150 sm:text-[14px]"
                            :class="
                                props.activePath === item.href
                                    ? 'text-neutral-950 after:absolute after:inset-x-0 after:-bottom-px after:h-[2px] after:bg-neutral-950 dark:text-white dark:after:bg-white'
                                    : 'text-neutral-500 hover:text-neutral-950 dark:text-neutral-400 dark:hover:text-white'
                            "
                        >
                            {{ item.label }}
                        </Link>
                    </nav>
                </div>

                <div class="flex shrink-0 items-center gap-1.5">
                    <a
                        href="/invite"
                        target="_blank"
                        rel="noopener noreferrer"
                        aria-label="Invite bot"
                        title="Invite bot"
                        class="inline-flex h-8 w-8 items-center justify-center rounded-lg text-neutral-500 transition-colors duration-150 hover:bg-neutral-100 hover:text-neutral-950 dark:text-neutral-400 dark:hover:bg-neutral-900 dark:hover:text-white"
                    >
                        <UIcon name="i-ph-user-plus" class="h-4 w-4" />
                    </a>

                    <span
                        class="hidden h-4 w-px bg-neutral-200 sm:block dark:bg-neutral-800"
                        aria-hidden="true"
                    />

                    <div class="hidden items-center gap-2 px-1.5 sm:flex">
                        <img
                            v-if="props.owner.image"
                            :src="props.owner.image"
                            :alt="props.owner.name"
                            class="h-5 w-5 rounded-full object-cover ring-1 ring-neutral-200 dark:ring-neutral-800"
                        />
                        <span class="max-w-28 truncate text-[13px] font-medium text-neutral-600 dark:text-neutral-400">
                            {{ props.owner.name }}
                        </span>
                    </div>

                    <button
                        type="button"
                        aria-label="Sign out"
                        title="Sign out"
                        :disabled="signingOut"
                        class="inline-flex h-8 w-8 items-center justify-center rounded-lg text-neutral-500 transition-colors duration-150 hover:bg-neutral-100 hover:text-neutral-950 disabled:opacity-40 dark:text-neutral-400 dark:hover:bg-neutral-900 dark:hover:text-white"
                        @click="handleSignOut"
                    >
                        <UIcon name="i-ph-sign-out" class="h-4 w-4" />
                    </button>
                </div>
            </div>

            <div
                v-if="isNavigating"
                aria-hidden="true"
                class="pointer-events-none absolute inset-x-0 bottom-0 h-[1.5px] overflow-hidden bg-neutral-200/50 dark:bg-neutral-800/50"
            >
                <div class="h-full w-1/3 animate-pulse bg-neutral-950 dark:bg-white" />
            </div>
        </header>

        <main class="mx-auto max-w-6xl px-4 py-7 sm:px-6">
            <div class="mb-6 flex flex-wrap items-center justify-between gap-3">
                <h1 class="text-2xl font-semibold tracking-[-0.03em] text-neutral-950 dark:text-white">
                    {{ props.title }}
                </h1>

                <div class="flex flex-wrap items-center gap-2">
                    <slot name="controls" />

                    <button
                        v-if="props.showAutoRefresh"
                        type="button"
                        :aria-pressed="props.autoRefresh"
                        :title="
                            props.autoRefresh
                                ? 'Auto-refresh every 30s (on)'
                                : 'Auto-refresh every 30s (off)'
                        "
                        class="inline-flex h-8 items-center gap-1.5 rounded-lg border px-2.5 text-[13px] font-medium transition-colors duration-150"
                        :class="
                            props.autoRefresh
                                ? 'border-neutral-300 bg-white text-neutral-950 dark:border-neutral-700 dark:bg-neutral-950 dark:text-white'
                                : 'border-neutral-200 bg-transparent text-neutral-500 hover:text-neutral-950 dark:border-neutral-800 dark:text-neutral-400 dark:hover:text-white'
                        "
                        @click="emit('update:autoRefresh', !props.autoRefresh)"
                    >
                        <span
                            class="h-1.5 w-1.5 rounded-full"
                            :class="
                                props.autoRefresh
                                    ? 'bg-emerald-500'
                                    : 'bg-neutral-300 dark:bg-neutral-600'
                            "
                        />
                        <span>Auto-refresh</span>
                    </button>

                    <span
                        v-if="props.lastUpdated"
                        class="hidden px-1 text-[13px] text-neutral-500 tabular-nums sm:inline dark:text-neutral-400"
                    >
                        {{ props.lastUpdated }}
                    </span>

                    <button
                        type="button"
                        aria-label="Refresh"
                        :title="props.lastUpdated ? `Refresh (${props.lastUpdated})` : 'Refresh'"
                        :disabled="props.loading"
                        class="inline-flex h-8 w-8 items-center justify-center rounded-lg border border-neutral-200 bg-white text-neutral-600 transition-colors duration-150 hover:border-neutral-300 hover:text-neutral-950 disabled:opacity-40 dark:border-neutral-800 dark:bg-neutral-950 dark:text-neutral-400 dark:hover:border-neutral-700 dark:hover:text-white"
                        @click="emit('refresh')"
                    >
                        <UIcon
                            name="i-ph-arrows-clockwise"
                            class="h-3.5 w-3.5"
                            :class="props.loading ? 'animate-spin' : ''"
                        />
                    </button>
                </div>
            </div>

            <slot />
        </main>
    </div>
</template>
