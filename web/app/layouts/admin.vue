<script setup lang="ts">
import type { NavigationMenuItem } from "@nuxt/ui";

import { adminClientCache } from "~/utils/admin-cache";
import { cancelAdminRoutePrefetch, scheduleAdminRoutePrefetch } from "~/utils/admin-prefetch";

// Nuxt 5 `useCookie` stores plain strings by default, but Nuxt UI persists `{ size, collapsed }`.
const SIDEBAR_COOKIE_OPTIONS = { serializer: "json" };

let chartChunkWarmed = false;

function warmChartChunk(): void {
    if (chartChunkWarmed || !import.meta.client) {
        return;
    }
    chartChunkWarmed = true;
    void import("~/components/LineChartCanvas.client.vue").catch(() => {
        chartChunkWarmed = false;
    });
}

const route = useRoute();
const { user, signOut } = useUserSession();
const { badges, activateNavBadges, refreshNavBadges, resetNavBadges } = useAdminNavBadges();

useHead({
    htmlAttrs: {
        lang: "en",
    },
    link: [
        { rel: "dns-prefetch", href: "https://cdn.discordapp.com" },
        { rel: "preconnect", href: "https://cdn.discordapp.com", crossorigin: "" },
    ],
});
const sidebarOpen = ref(false);
const signingOut = ref(false);

const owner = computed(() => user.value ?? null);
const currentPath = computed(() => {
    const raw = route.path.replace(/\/+$/, "");
    return raw || "/";
});

const MONO_BADGE_CLASS =
    "tabular-nums font-medium px-1.5 py-0.5 text-[11px] leading-none rounded-full bg-neutral-100 text-neutral-700 inset-ring inset-ring-neutral-200/80 dark:bg-neutral-800 dark:text-neutral-200 dark:inset-ring-neutral-700/80";
const ROSE_BADGE_CLASS =
    "tabular-nums font-medium px-1.5 py-0.5 text-[11px] leading-none rounded-full bg-rose-500/12 text-rose-700 inset-ring inset-ring-rose-500/30 dark:bg-rose-500/20 dark:text-rose-300 dark:inset-ring-rose-500/35";
const MONO_CHIP_UI = {
    base: "bg-neutral-900 dark:bg-neutral-100 ring-white dark:ring-neutral-950",
};
const ROSE_CHIP_UI = {
    base: "bg-rose-500 ring-white dark:ring-neutral-950",
};

function buildPrimaryNavItems(collapsed: boolean): NavigationMenuItem[] {
    const feedbackOpen = badges.value.feedbackOpen;
    const securityOpen = badges.value.securityOpen;
    const securityHighPlus = badges.value.securityOpenHighPlus;

    const feedbackItem: NavigationMenuItem = {
        label: "Feedback",
        icon: "i-ph-chat-text",
        to: "/admin/feedback",
        active: currentPath.value === "/admin/feedback",
        ...(feedbackOpen > 0
            ? collapsed
                ? {
                      chip: { color: "neutral", size: "2xs", inset: true, ui: MONO_CHIP_UI },
                      tooltip: { text: `Feedback · ${feedbackOpen} open` },
                  }
                : {
                      badge: {
                          label: formatNavBadgeCount(feedbackOpen),
                          color: "neutral",
                          variant: "subtle",
                          class: MONO_BADGE_CLASS,
                      },
                  }
            : {}),
    };

    const securityIsHigh = securityHighPlus > 0;
    const securityItem: NavigationMenuItem = {
        label: "Security",
        icon: "i-ph-shield-warning",
        to: "/admin/security",
        active: currentPath.value === "/admin/security",
        ...(securityOpen > 0
            ? collapsed
                ? {
                      chip: {
                          color: securityIsHigh ? "error" : "neutral",
                          size: "2xs",
                          inset: true,
                          ui: securityIsHigh ? ROSE_CHIP_UI : MONO_CHIP_UI,
                      },
                      tooltip: {
                          text: securityIsHigh
                              ? `Security · ${securityOpen} open (${securityHighPlus} high+)`
                              : `Security · ${securityOpen} open`,
                      },
                  }
                : {
                      badge: {
                          label: formatNavBadgeCount(securityOpen),
                          color: securityIsHigh ? "error" : "neutral",
                          variant: "subtle",
                          class: securityIsHigh ? ROSE_BADGE_CLASS : MONO_BADGE_CLASS,
                      },
                  }
            : {}),
    };

    return [
        {
            label: "Overview",
            icon: "i-ph-squares-four",
            to: "/admin",
            active: currentPath.value === "/admin",
        },
        {
            label: "Usage",
            icon: "i-ph-chart-bar",
            to: "/admin/usage",
            active: currentPath.value === "/admin/usage",
        },
        {
            label: "Cost",
            icon: "i-ph-currency-dollar",
            to: "/admin/cost",
            active: currentPath.value === "/admin/cost",
        },
        feedbackItem,
        {
            label: "Changelog",
            icon: "i-ph-megaphone",
            to: "/admin/changelog",
            active: currentPath.value === "/admin/changelog",
        },
        securityItem,
        {
            label: "Source Control",
            icon: "i-ph-git-branch",
            to: "/admin/source-control",
            active: currentPath.value === "/admin/source-control",
        },
        {
            label: "Infrastructure",
            icon: "i-ph-hard-drives",
            to: "/admin/infra",
            active: currentPath.value === "/admin/infra",
        },
    ];
}

const expandedPrimaryNavItems = computed<NavigationMenuItem[]>(() => buildPrimaryNavItems(false));
const collapsedPrimaryNavItems = computed<NavigationMenuItem[]>(() => buildPrimaryNavItems(true));

const secondaryNavItems: NavigationMenuItem[] = [
    {
        label: "Public status",
        icon: "i-ph-heartbeat",
        to: "/uptime",
        target: "_blank",
        external: true,
    },
    {
        label: "Public changelog",
        icon: "i-ph-newspaper",
        to: "/changelog",
        target: "_blank",
        external: true,
    },
    {
        label: "Invite bot",
        icon: "i-ph-user-plus",
        to: "/invite",
        target: "_blank",
        external: true,
    },
];

function extractAnchorPath(target: EventTarget | null): string | null {
    if (!(target instanceof Element)) {
        return null;
    }
    const anchor = target.closest("a[href]");
    if (!(anchor instanceof HTMLAnchorElement)) {
        return null;
    }
    const href = anchor.getAttribute("href");
    return href && href.startsWith("/admin") ? href : null;
}

function handleNavHoverOrFocus(event: Event): void {
    if (event instanceof PointerEvent && event.pointerType === "touch") {
        return;
    }
    const path = extractAnchorPath(event.target);
    if (path) {
        scheduleAdminRoutePrefetch(path, currentPath.value);
    } else {
        cancelAdminRoutePrefetch();
    }
}

watch(currentPath, () => {
    sidebarOpen.value = false;
    cancelAdminRoutePrefetch();
});

async function handleSignOut(): Promise<void> {
    signingOut.value = true;
    cancelAdminRoutePrefetch();
    adminClientCache.clearAll();
    resetNavBadges();
    try {
        await signOut({ redirectTo: "/login" });
    } catch {
        window.location.href = "/login";
    } finally {
        signingOut.value = false;
    }
}

let idleHandle: number | null = null;
let fallbackTimer: ReturnType<typeof setTimeout> | null = null;

function handleVisibilityChange(): void {
    if (typeof document !== "undefined" && !document.hidden) {
        void refreshNavBadges(false);
    }
}

onMounted(() => {
    activateNavBadges();
    void refreshNavBadges(false);
    if (typeof document !== "undefined") {
        document.addEventListener("visibilitychange", handleVisibilityChange);
    }
    if (chartChunkWarmed || typeof window === "undefined") {
        return;
    }
    if (typeof window.requestIdleCallback === "function") {
        idleHandle = window.requestIdleCallback(() => {
            idleHandle = null;
            warmChartChunk();
        });
    } else {
        fallbackTimer = setTimeout(() => {
            fallbackTimer = null;
            warmChartChunk();
        }, 120);
    }
});

onBeforeUnmount(() => {
    cancelAdminRoutePrefetch();
    if (typeof document !== "undefined") {
        document.removeEventListener("visibilitychange", handleVisibilityChange);
    }
    if (
        idleHandle !== null &&
        typeof window !== "undefined" &&
        typeof window.cancelIdleCallback === "function"
    ) {
        window.cancelIdleCallback(idleHandle);
        idleHandle = null;
    }
    if (fallbackTimer !== null) {
        clearTimeout(fallbackTimer);
        fallbackTimer = null;
    }
});
</script>

<template>
    <UDashboardGroup
        storage="cookie"
        storage-key="voicett-admin"
        :storage-options="SIDEBAR_COOKIE_OPTIONS"
        unit="px"
        class="bg-neutral-50 text-neutral-950 dark:bg-black dark:text-neutral-50"
    >
        <UDashboardSidebar
            id="voicett-sidebar"
            v-model:open="sidebarOpen"
            collapsible
            :min-size="180"
            :max-size="280"
            :default-size="224"
            :collapsed-size="64"
            mode="slideover"
            :ui="{
                root: 'bg-white dark:bg-neutral-950 border-e border-neutral-200 dark:border-neutral-800',
                header: 'border-b border-neutral-200/80 dark:border-neutral-800/80 px-4',
                body: 'px-2.5 py-3 gap-2',
                footer: 'border-t border-neutral-200 dark:border-neutral-800 p-2.5',
                content:
                    'bg-white dark:bg-neutral-950 max-w-68 border-e border-neutral-200 dark:border-neutral-800',
            }"
        >
            <template #header="{ collapsed }">
                <ULink
                    to="/admin"
                    class="flex items-center gap-2 text-neutral-950 transition-opacity duration-150 hover:opacity-75 dark:text-white"
                    :class="collapsed ? 'mx-auto justify-center' : 'w-full'"
                    aria-label="voicett home"
                >
                    <BrandIcon :size="collapsed ? 'md' : 'sm'" />
                    <span v-if="!collapsed" class="text-[15px] font-semibold tracking-tight">
                        voicett
                    </span>
                </ULink>
            </template>

            <template #default="{ collapsed }">
                <div
                    @pointerover="handleNavHoverOrFocus"
                    @pointerleave="cancelAdminRoutePrefetch"
                    @focusin="handleNavHoverOrFocus"
                    @focusout="cancelAdminRoutePrefetch"
                >
                    <UNavigationMenu
                        :collapsed="collapsed"
                        :items="collapsed ? collapsedPrimaryNavItems : expandedPrimaryNavItems"
                        orientation="vertical"
                        color="neutral"
                        variant="pill"
                        tooltip
                        :ui="{
                            link: collapsed
                                ? 'justify-center py-2.5'
                                : 'py-2 text-[14px] font-medium',
                            linkLeadingIcon: 'size-4',
                        }"
                    />
                </div>

                <UNavigationMenu
                    :collapsed="collapsed"
                    :items="secondaryNavItems"
                    orientation="vertical"
                    color="neutral"
                    variant="pill"
                    tooltip
                    class="mt-auto"
                    :ui="{
                        link: collapsed ? 'justify-center py-2.5' : 'py-2 text-[13px] font-medium',
                        linkLeadingIcon: 'size-4',
                    }"
                />
            </template>

            <template #footer="{ collapsed }">
                <div
                    v-if="owner"
                    class="flex w-full items-center"
                    :class="collapsed ? 'flex-col gap-1.5' : 'justify-between gap-2 px-1'"
                >
                    <UTooltip
                        :disabled="!collapsed"
                        :text="owner.name"
                        :content="{ side: 'right' }"
                    >
                        <div class="flex min-w-0 items-center gap-2">
                            <UAvatar
                                :src="owner.image ?? undefined"
                                :alt="owner.name"
                                size="xs"
                                class="ring-1 ring-neutral-200 dark:ring-neutral-800"
                            />
                            <span
                                v-if="!collapsed"
                                class="truncate text-[13px] font-medium text-neutral-700 dark:text-neutral-300"
                            >
                                {{ owner.name }}
                            </span>
                        </div>
                    </UTooltip>

                    <UTooltip text="Sign out" :content="{ side: collapsed ? 'right' : 'top' }">
                        <UButton
                            icon="i-ph-sign-out"
                            color="neutral"
                            variant="ghost"
                            size="sm"
                            square
                            aria-label="Sign out"
                            :loading="signingOut"
                            @click="handleSignOut"
                        />
                    </UTooltip>
                </div>
            </template>
        </UDashboardSidebar>

        <slot />
    </UDashboardGroup>
</template>
