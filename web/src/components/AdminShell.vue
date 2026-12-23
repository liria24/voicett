<script setup lang="ts">
import { Link } from "@void/vue";
import { ref } from "vue";
import { auth } from "void/client/vue";
import type { OwnerProfile } from "../types/dashboard";

const props = defineProps<{
    owner: OwnerProfile;
    activePath: "/admin" | "/admin/usage" | "/admin/cost";
    title: string;
    subtitle?: string;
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

interface NavItem {
    href: "/admin" | "/admin/usage" | "/admin/cost";
    label: string;
    icon: string;
}

const navItems: NavItem[] = [
    { href: "/admin", label: "稼働状況", icon: "i-lucide-activity" },
    { href: "/admin/usage", label: "ユーザー運用", icon: "i-lucide-bar-chart-3" },
    { href: "/admin/cost", label: "コスト & Railway", icon: "i-lucide-coins" },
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
    <div class="min-h-screen bg-slate-50 text-slate-900 dark:bg-slate-950 dark:text-slate-100">
        <header
            class="sticky top-0 z-30 border-b border-slate-200/80 bg-white/90 backdrop-blur dark:border-slate-800/80 dark:bg-slate-950/90"
        >
            <div class="mx-auto flex max-w-7xl flex-wrap items-center justify-between gap-3 px-4 py-3 sm:px-6">
                <div class="flex items-center gap-6">
                    <Link href="/admin" class="flex items-center gap-2.5 font-semibold tracking-tight">
                        <span
                            class="flex h-8 w-8 items-center justify-center rounded-lg bg-indigo-600 text-white shadow-sm"
                        >
                            <UIcon name="i-lucide-volume-2" class="h-4 w-4" />
                        </span>
                        <span class="text-base">voicett</span>
                        <UBadge color="primary" variant="subtle" size="xs">Admin</UBadge>
                    </Link>

                    <nav class="flex items-center gap-1" aria-label="管理メニュー">
                        <Link
                            v-for="item in navItems"
                            :key="item.href"
                            :href="item.href"
                            class="inline-flex items-center gap-1.5 rounded-md px-3 py-1.5 text-sm font-medium transition-colors"
                            :class="
                                props.activePath === item.href
                                    ? 'bg-indigo-50 text-indigo-700 dark:bg-indigo-950/70 dark:text-indigo-300'
                                    : 'text-slate-600 hover:bg-slate-100 hover:text-slate-900 dark:text-slate-400 dark:hover:bg-slate-800/60 dark:hover:text-slate-100'
                            "
                        >
                            <UIcon :name="item.icon" class="h-4 w-4" />
                            <span>{{ item.label }}</span>
                        </Link>
                    </nav>
                </div>

                <div class="flex items-center gap-2.5">
                    <UButton
                        as="a"
                        href="/invite"
                        target="_blank"
                        rel="noopener noreferrer"
                        color="neutral"
                        variant="ghost"
                        size="xs"
                        icon="i-lucide-user-plus"
                    >
                        Bot 招待
                    </UButton>

                    <div
                        class="hidden items-center gap-2 rounded-full border border-slate-200 bg-slate-50 px-2.5 py-1 text-xs sm:flex dark:border-slate-800 dark:bg-slate-900"
                    >
                        <img
                            v-if="props.owner.image"
                            :src="props.owner.image"
                            :alt="props.owner.name"
                            class="h-5 w-5 rounded-full object-cover"
                        />
                        <span class="max-w-32 truncate font-medium">{{ props.owner.name }}</span>
                    </div>

                    <UButton
                        color="neutral"
                        variant="outline"
                        size="xs"
                        icon="i-lucide-log-out"
                        :loading="signingOut"
                        @click="handleSignOut"
                    >
                        ログアウト
                    </UButton>
                </div>
            </div>
        </header>

        <main class="mx-auto max-w-7xl px-4 py-6 sm:px-6">
            <div class="mb-6 flex flex-wrap items-end justify-between gap-4">
                <div>
                    <h1 class="text-2xl font-bold tracking-tight">{{ props.title }}</h1>
                    <p v-if="props.subtitle" class="mt-1 text-sm text-slate-600 dark:text-slate-400">
                        {{ props.subtitle }}
                    </p>
                </div>

                <div class="flex flex-wrap items-center gap-2">
                    <slot name="controls" />

                    <button
                        v-if="props.showAutoRefresh"
                        type="button"
                        class="inline-flex items-center gap-1.5 rounded-md border px-2.5 py-1.5 text-xs font-medium transition-colors"
                        :class="
                            props.autoRefresh
                                ? 'border-emerald-300 bg-emerald-50 text-emerald-700 dark:border-emerald-800 dark:bg-emerald-950/60 dark:text-emerald-300'
                                : 'border-slate-200 bg-white text-slate-600 dark:border-slate-800 dark:bg-slate-900 dark:text-slate-400'
                        "
                        @click="emit('update:autoRefresh', !props.autoRefresh)"
                    >
                        <span
                            class="h-2 w-2 rounded-full"
                            :class="props.autoRefresh ? 'bg-emerald-500 animate-pulse' : 'bg-slate-400'"
                        />
                        <span>30秒自動更新: {{ props.autoRefresh ? "ON" : "OFF" }}</span>
                    </button>

                    <UButton
                        color="neutral"
                        variant="outline"
                        size="sm"
                        icon="i-lucide-refresh-cw"
                        :loading="props.loading"
                        @click="emit('refresh')"
                    >
                        更新
                    </UButton>
                </div>
            </div>

            <div
                v-if="props.lastUpdated"
                class="mb-4 text-right text-xs text-slate-500 dark:text-slate-400"
            >
                最終更新: {{ props.lastUpdated }}
            </div>

            <slot />
        </main>
    </div>
</template>
