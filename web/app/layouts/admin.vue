<script setup lang="ts">
import type { NavigationMenuItem } from "@nuxt/ui";
import { formatNumber } from "~~/shared/utils/format";

import type { CommandPaletteItem } from "~/components/AdminCommandPalette.vue";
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
const commandPaletteOpen = ref(false);
const clientHydrated = ref(false);

const owner = computed(() => user.value ?? null);
const currentPath = computed(() => {
    const raw = route.path.replace(/\/+$/, "");
    return raw || "/";
});

const MONO_BADGE_CLASS =
    "inline-flex h-4.5 min-w-5 items-center justify-center rounded-full px-1.5 text-[11px] font-medium leading-none tabular-nums text-trim bg-neutral-200/80 text-neutral-700 inset-ring inset-ring-black/8 dark:bg-neutral-800 dark:text-neutral-200 dark:inset-ring-white/10";
const ROSE_BADGE_CLASS =
    "inline-flex h-4.5 min-w-5 items-center justify-center rounded-full px-1.5 text-[11px] font-medium leading-none tabular-nums text-trim bg-rose-500/12 text-rose-700 inset-ring inset-ring-rose-500/25 dark:bg-rose-500/20 dark:text-rose-300 dark:inset-ring-rose-500/35";
const MONO_CHIP_UI = {
    base: "bg-neutral-900 dark:bg-neutral-100 ring-neutral-100 dark:ring-black",
};
const ROSE_CHIP_UI = {
    base: "bg-rose-500 ring-neutral-100 dark:ring-black",
};

interface SidebarNavGroups {
    core: NavigationMenuItem[];
    operations: NavigationMenuItem[];
    system: NavigationMenuItem[];
}

function buildNavGroups(collapsed: boolean): SidebarNavGroups {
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

    return {
        core: [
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
        ],
        operations: [
            feedbackItem,
            {
                label: "Changelog",
                icon: "i-ph-megaphone",
                to: "/admin/changelog",
                active:
                    currentPath.value === "/admin/changelog" ||
                    currentPath.value.startsWith("/admin/changelog/"),
            },
            securityItem,
        ],
        system: [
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
            {
                label: "Settings",
                icon: "i-ph-sliders-horizontal",
                to: "/admin/settings",
                active: currentPath.value === "/admin/settings",
            },
        ],
    };
}

const expandedNavGroups = computed<SidebarNavGroups>(() => buildNavGroups(false));
const collapsedNavGroups = computed<SidebarNavGroups>(() => buildNavGroups(true));

const publicLinks = [
    { label: "Status", to: "/uptime" },
    { label: "Changelog", to: "/changelog" },
    { label: "Invite", to: "/invite" },
] as const;

const commandPaletteItems: readonly CommandPaletteItem[] = [
    {
        id: "overview",
        label: "Overview",
        group: "Core",
        icon: "i-ph-squares-four",
        to: "/admin",
        keywords: "dashboard status uptime runtime home",
    },
    {
        id: "usage",
        label: "Usage",
        group: "Core",
        icon: "i-ph-chart-bar",
        to: "/admin/usage",
        keywords: "requests guilds voices cache heatmap",
    },
    {
        id: "cost",
        label: "Cost",
        group: "Core",
        icon: "i-ph-currency-dollar",
        to: "/admin/cost",
        keywords: "billing railway cloudflare budget spend",
    },
    {
        id: "feedback",
        label: "Feedback",
        group: "Operations",
        icon: "i-ph-chat-text",
        to: "/admin/feedback",
        keywords: "reports issues markdown user",
    },
    {
        id: "changelog",
        label: "Changelog",
        group: "Operations",
        icon: "i-ph-megaphone",
        to: "/admin/changelog",
        keywords: "release notes publish announcements",
    },
    {
        id: "security",
        label: "Security",
        group: "Operations",
        icon: "i-ph-shield-warning",
        to: "/admin/security",
        keywords: "incidents audit origins bot signals",
    },
    {
        id: "source-control",
        label: "Source Control",
        group: "System",
        icon: "i-ph-git-branch",
        to: "/admin/source-control",
        keywords: "github prs issues ci packages advisories",
    },
    {
        id: "infra",
        label: "Infrastructure",
        group: "System",
        icon: "i-ph-hard-drives",
        to: "/admin/infra",
        keywords: "railway cloudflare logs deployments env d1 volume",
    },
    {
        id: "settings",
        label: "Settings",
        group: "System",
        icon: "i-ph-sliders-horizontal",
        to: "/admin/settings",
        keywords: "bot status presence activity online idle dnd custom message config",
    },
    {
        id: "public-status",
        label: "Public status",
        group: "Public",
        icon: "i-ph-heartbeat",
        to: "/uptime",
        keywords: "uptime external",
        external: true,
    },
    {
        id: "public-changelog",
        label: "Public changelog",
        group: "Public",
        icon: "i-ph-newspaper",
        to: "/changelog",
        keywords: "releases external",
        external: true,
    },
    {
        id: "public-invite",
        label: "Invite bot",
        group: "Public",
        icon: "i-ph-user-plus",
        to: "/invite",
        keywords: "discord add server external",
        external: true,
    },
];

interface CachedSidebarSummary {
    statusLabel: string;
    dotClass: string;
    requestsLabel: string | null;
    uptimeLabel: string | null;
    bars: readonly { heightPct: number; dim: boolean }[];
}

/**
 * Reads only already-cached client snapshots (zero network fetches) so the sidebar
 * telemetry card never wakes dormant TTS engines or increases request load.
 */
const cachedSidebarSummary = computed<CachedSidebarSummary | null>(() => {
    if (!clientHydrated.value) {
        return null;
    }
    // Subscribe to client cache updates.
    void adminClientCache.getRevision();
    const env = adminClientCache.getOverview();
    if (!env) {
        return null;
    }
    const ov = env.overview;
    const statusLabel = ov?.discord_connected ? "Online" : env.online ? "Standby" : "Offline";
    const dotClass = ov?.discord_connected
        ? "bg-emerald-500"
        : env.online
          ? "bg-amber-500"
          : "bg-rose-500";
    const requestsLabel = ov ? `${formatNumber(ov.telemetry.last_24h.requests)} req` : null;

    const selectedWin = adminClientCache.getSelectedUptimeWindow();
    const uptime =
        adminClientCache.getUptime(selectedWin) ??
        adminClientCache.getUptime("30d") ??
        adminClientCache.getUptime("72h");
    const uptimeLabel = uptime?.has_data ? `${uptime.overall_pct.toFixed(2)}% up` : null;

    const series = adminClientCache.getSeries("24h");
    const buckets = series?.buckets ?? [];
    const barCount = 16;
    const bars: Array<{ heightPct: number; dim: boolean }> = [];
    if (buckets.length > 0) {
        const sliced = buckets.slice(-barCount);
        const totals = sliced.map((b) => b.requests);
        const maxVal = Math.max(1, ...totals);
        const padCount = Math.max(0, barCount - totals.length);
        for (let i = 0; i < padCount; i++) {
            bars.push({ heightPct: 16, dim: true });
        }
        for (const total of totals) {
            const pct = total <= 0 ? 16 : Math.max(22, Math.round((total / maxVal) * 100));
            bars.push({ heightPct: pct, dim: total <= 0 });
        }
    }

    return {
        statusLabel,
        dotClass,
        requestsLabel,
        uptimeLabel,
        bars,
    };
});

function buildNavUi(collapsed: boolean) {
    return {
        list: "space-y-0.5",
        link: collapsed
            ? "mx-auto size-9 justify-center rounded-lg px-0 py-0 text-neutral-600 hover:bg-neutral-200/70 hover:text-neutral-950 data-[active]:bg-neutral-200/85 data-[active]:text-neutral-950 dark:text-neutral-400 dark:hover:bg-neutral-900 dark:hover:text-white dark:data-[active]:bg-neutral-800/90 dark:data-[active]:text-white"
            : "h-[34px] gap-2.5 rounded-lg px-2 py-0 text-[13px]/5 font-medium text-neutral-600 hover:bg-neutral-200/60 hover:text-neutral-950 data-[active]:bg-neutral-200/80 data-[active]:font-medium data-[active]:text-neutral-950 dark:text-neutral-400 dark:hover:bg-neutral-900 dark:hover:text-white dark:data-[active]:bg-neutral-800/90 dark:data-[active]:text-white",
        linkLeadingIcon:
            "size-4 text-neutral-500 group-hover:text-neutral-900 group-data-[active]:text-neutral-950 dark:text-neutral-500 dark:group-hover:text-neutral-200 dark:group-data-[active]:text-white",
        linkTrailing: "ms-auto",
    };
}

const expandedNavUi = buildNavUi(false);
const collapsedNavUi = buildNavUi(true);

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

function handleGlobalKeyDown(event: KeyboardEvent): void {
    if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "k") {
        event.preventDefault();
        commandPaletteOpen.value = !commandPaletteOpen.value;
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
    clientHydrated.value = true;
    activateNavBadges();
    void refreshNavBadges(false);
    if (typeof document !== "undefined") {
        document.addEventListener("visibilitychange", handleVisibilityChange);
        document.addEventListener("keydown", handleGlobalKeyDown);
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
        document.removeEventListener("keydown", handleGlobalKeyDown);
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
        class="bg-neutral-100 text-neutral-950 dark:bg-black dark:text-neutral-50"
    >
        <UDashboardSidebar
            id="voicett-sidebar"
            v-model:open="sidebarOpen"
            collapsible
            :min-size="200"
            :max-size="280"
            :default-size="236"
            :collapsed-size="64"
            mode="slideover"
            :ui="{
                root: 'bg-transparent border-e-0',
                header: 'h-auto border-b-0 px-3 pt-3.5 pb-2',
                body: 'px-3 py-1 gap-1',
                footer: 'border-t-0 px-3 pt-2 pb-3',
                content:
                    'bg-neutral-100 dark:bg-black max-w-68 border-e border-neutral-200 dark:border-neutral-800',
            }"
        >
            <template #header="{ collapsed }">
                <div
                    class="flex w-full items-center"
                    :class="collapsed ? 'justify-center' : 'justify-between gap-2 ps-1'"
                >
                    <ULink
                        to="/admin"
                        class="flex items-center gap-2 text-neutral-950 hover:opacity-75 dark:text-white"
                        aria-label="voicett home"
                    >
                        <BrandIcon
                            :size="collapsed ? 'md' : 'sm'"
                            class="ring-1 ring-black/10 dark:ring-white/15"
                        />
                        <span
                            v-if="!collapsed"
                            class="text-trim text-[15px]/5 font-semibold tracking-tight"
                        >
                            voicett
                        </span>
                    </ULink>

                    <UDashboardSidebarCollapse
                        v-if="!collapsed"
                        color="neutral"
                        variant="outline"
                        size="xs"
                        square
                        class="touch-target hidden text-neutral-500 hover:text-neutral-950 lg:inline-flex dark:text-neutral-400 dark:hover:text-white"
                    />
                </div>
            </template>

            <template #default="{ collapsed }">
                <button
                    v-if="!collapsed"
                    type="button"
                    aria-label="Jump to page (Command K)"
                    class="mb-2 flex h-8 w-full cursor-pointer items-center justify-between gap-2 rounded-lg border border-neutral-200 bg-white px-2.5 text-[13px]/4 text-neutral-500 transition-colors hover:border-neutral-300 hover:text-neutral-900 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:border-neutral-800 dark:bg-neutral-950 dark:text-neutral-400 dark:hover:border-neutral-700 dark:hover:text-neutral-200 dark:focus-visible:outline-white"
                    @click="commandPaletteOpen = true"
                >
                    <span class="inline-flex items-center gap-2">
                        <UIcon name="i-ph-magnifying-glass" class="size-3.5" aria-hidden="true" />
                        <span>Jump to...</span>
                    </span>
                    <kbd
                        class="font-mono rounded border border-neutral-200 bg-neutral-100 px-1.5 py-0.5 text-[10px] leading-none text-neutral-500 dark:border-neutral-800 dark:bg-neutral-900 dark:text-neutral-400"
                    >
                        ⌘K
                    </kbd>
                </button>

                <div
                    class="flex flex-col"
                    @pointerover="handleNavHoverOrFocus"
                    @pointerleave="cancelAdminRoutePrefetch"
                    @focusin="handleNavHoverOrFocus"
                    @focusout="cancelAdminRoutePrefetch"
                >
                    <UNavigationMenu
                        :collapsed="collapsed"
                        :items="collapsed ? collapsedNavGroups.core : expandedNavGroups.core"
                        orientation="vertical"
                        color="neutral"
                        variant="pill"
                        tooltip
                        :ui="collapsed ? collapsedNavUi : expandedNavUi"
                    />

                    <div
                        v-if="collapsed"
                        class="mx-auto my-2 h-px w-6 bg-neutral-200 dark:bg-neutral-800"
                        aria-hidden="true"
                    />
                    <p
                        v-else
                        class="text-micro px-2 pt-3 pb-1 text-neutral-500 dark:text-neutral-400"
                    >
                        Operations
                    </p>

                    <UNavigationMenu
                        :collapsed="collapsed"
                        :items="
                            collapsed ? collapsedNavGroups.operations : expandedNavGroups.operations
                        "
                        orientation="vertical"
                        color="neutral"
                        variant="pill"
                        tooltip
                        :ui="collapsed ? collapsedNavUi : expandedNavUi"
                    />

                    <div
                        v-if="collapsed"
                        class="mx-auto my-2 h-px w-6 bg-neutral-200 dark:bg-neutral-800"
                        aria-hidden="true"
                    />
                    <p
                        v-else
                        class="text-micro px-2 pt-3 pb-1 text-neutral-500 dark:text-neutral-400"
                    >
                        System
                    </p>

                    <UNavigationMenu
                        :collapsed="collapsed"
                        :items="collapsed ? collapsedNavGroups.system : expandedNavGroups.system"
                        orientation="vertical"
                        color="neutral"
                        variant="pill"
                        tooltip
                        :ui="collapsed ? collapsedNavUi : expandedNavUi"
                    />
                </div>

                <div v-if="!collapsed" class="mt-auto pt-3">
                    <NuxtLink
                        v-if="cachedSidebarSummary"
                        to="/admin"
                        class="block rounded-[10px] border border-neutral-200 bg-white p-3 transition-colors hover:border-neutral-300 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:border-neutral-800 dark:bg-neutral-950 dark:hover:border-neutral-700 dark:focus-visible:outline-white"
                    >
                        <div class="flex items-center justify-between gap-2">
                            <span class="text-micro text-neutral-500 dark:text-neutral-400">
                                Last 24h
                            </span>
                            <span
                                class="inline-flex items-center gap-1.5 text-[12px]/4 font-medium text-neutral-950 dark:text-white"
                            >
                                <span
                                    class="size-1.5 shrink-0 rounded-full"
                                    :class="cachedSidebarSummary.dotClass"
                                    aria-hidden="true"
                                />
                                <span class="text-trim">{{
                                    cachedSidebarSummary.statusLabel
                                }}</span>
                            </span>
                        </div>

                        <div
                            v-if="cachedSidebarSummary.bars.length > 0"
                            class="mt-2.5 flex h-5 items-end gap-0.5"
                            aria-hidden="true"
                        >
                            <span
                                v-for="(bar, idx) in cachedSidebarSummary.bars"
                                :key="idx"
                                class="flex-1 rounded-[1.5px]"
                                :class="
                                    bar.dim
                                        ? 'bg-neutral-300 dark:bg-neutral-800'
                                        : 'bg-neutral-800/80 dark:bg-neutral-200/80'
                                "
                                :style="{ height: `${bar.heightPct}%` }"
                            />
                        </div>

                        <div
                            v-if="
                                cachedSidebarSummary.requestsLabel ||
                                cachedSidebarSummary.uptimeLabel
                            "
                            class="mt-2.5 flex items-baseline justify-between gap-2 text-[11px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            <span v-if="cachedSidebarSummary.requestsLabel">
                                {{ cachedSidebarSummary.requestsLabel }}
                            </span>
                            <span v-if="cachedSidebarSummary.uptimeLabel">
                                {{ cachedSidebarSummary.uptimeLabel }}
                            </span>
                        </div>
                    </NuxtLink>

                    <div class="mt-2 flex items-center justify-between gap-1 px-1">
                        <a
                            v-for="link in publicLinks"
                            :key="link.to"
                            :href="link.to"
                            target="_blank"
                            rel="noopener noreferrer"
                            class="inline-flex items-center gap-0.5 rounded px-1 py-0.5 text-[12px]/4 text-neutral-500 transition-colors hover:bg-neutral-200/60 hover:text-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-neutral-400 dark:hover:bg-neutral-900 dark:hover:text-white dark:focus-visible:outline-white"
                        >
                            <span>{{ link.label }}</span>
                            <UIcon
                                name="i-ph-arrow-up-right"
                                class="size-3 opacity-70"
                                aria-hidden="true"
                            />
                        </a>
                    </div>
                </div>
            </template>

            <template #footer="{ collapsed }">
                <div
                    class="flex w-full border-t border-neutral-200 pt-2.5 dark:border-neutral-800"
                    :class="
                        collapsed
                            ? 'flex-col items-center gap-2'
                            : 'items-center justify-between gap-2 ps-1'
                    "
                >
                    <UTooltip
                        v-if="owner"
                        :disabled="!collapsed"
                        :text="owner.name"
                        :content="{ side: 'right' }"
                    >
                        <div class="flex min-w-0 items-center gap-2.5">
                            <UAvatar :src="owner.image ?? undefined" :alt="owner.name" size="xs" />
                            <div v-if="!collapsed" class="min-w-0">
                                <p
                                    class="truncate text-[13px]/4 font-medium text-neutral-900 dark:text-neutral-100"
                                >
                                    {{ owner.name }}
                                </p>
                                <p class="text-[11px]/4 text-neutral-500 dark:text-neutral-400">
                                    Bot owner
                                </p>
                            </div>
                        </div>
                    </UTooltip>

                    <div class="flex items-center gap-1" :class="collapsed ? 'flex-col' : ''">
                        <UDashboardSidebarCollapse
                            v-if="collapsed"
                            color="neutral"
                            variant="outline"
                            size="xs"
                            square
                            class="touch-target hidden text-neutral-500 hover:text-neutral-950 lg:inline-flex dark:text-neutral-400 dark:hover:text-white"
                        />

                        <UTooltip
                            v-if="owner"
                            text="Sign out"
                            :content="{ side: collapsed ? 'right' : 'top' }"
                        >
                            <UButton
                                icon="i-ph-sign-out"
                                color="neutral"
                                variant="ghost"
                                size="sm"
                                square
                                aria-label="Sign out"
                                :loading="signingOut"
                                class="touch-target text-neutral-500 hover:text-neutral-950 dark:text-neutral-400 dark:hover:text-white"
                                @click="handleSignOut"
                            />
                        </UTooltip>
                    </div>
                </div>
            </template>
        </UDashboardSidebar>

        <slot />

        <AdminCommandPalette v-model:open="commandPaletteOpen" :items="commandPaletteItems" />
    </UDashboardGroup>
</template>
