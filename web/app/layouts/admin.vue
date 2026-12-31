<script setup lang="ts">
import type { NavigationMenuItem } from "@nuxt/ui";
import { formatNumber } from "~~/shared/utils/format";

import type { CommandPaletteItem } from "~/components/AdminCommandPalette.vue";
import { formatDailyBurnBadge, formatNavBadgeCount } from "~/composables/useAdminNavBadges";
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
const sidebarCollapsed = ref(false);
const signingOut = ref(false);
const commandPaletteOpen = ref(false);
const publicPopoverOpen = ref(false);
const clientHydrated = ref(false);

provide("voicett-sidebar-collapsed", sidebarCollapsed);

const owner = computed(() => user.value ?? null);
const ownerHandle = computed<string | null>(() => {
    const raw = owner.value as { discordUsername?: unknown; discord_username?: unknown } | null;
    const candidate =
        typeof raw?.discordUsername === "string"
            ? raw.discordUsername.trim()
            : typeof raw?.discord_username === "string"
              ? raw.discord_username.trim()
              : "";
    return candidate ? `@${candidate.replace(/^@+/, "")}` : null;
});

const currentPath = computed(() => {
    const raw = route.path.replace(/\/+$/, "");
    return raw || "/";
});

const MONO_BADGE_CLASS =
    "font-mono inline-flex h-4.5 min-w-5 items-center justify-center rounded-full px-1.5 text-[11px] font-medium leading-none tabular-nums text-trim bg-neutral-200/80 text-neutral-700 inset-ring inset-ring-black/8 dark:bg-neutral-800 dark:text-neutral-200 dark:inset-ring-white/10";
const ROSE_BADGE_CLASS =
    "font-mono inline-flex h-4.5 min-w-5 items-center justify-center rounded-full px-1.5 text-[11px] font-medium leading-none tabular-nums text-trim bg-rose-500/12 text-rose-700 inset-ring inset-ring-rose-500/25 dark:bg-rose-500/20 dark:text-rose-300 dark:inset-ring-rose-500/35";
const MONO_CHIP_UI = {
    base: "bg-neutral-900 dark:bg-neutral-100 ring-neutral-100 dark:ring-black",
};
const ROSE_CHIP_UI = {
    base: "bg-rose-500 ring-neutral-100 dark:ring-black",
};

type AdminNavGroupKey = "core" | "operations" | "system";

interface AdminNavRouteSpec {
    id: string;
    label: string;
    group: AdminNavGroupKey;
    groupLabel: "Core" | "Operations" | "System";
    icon: string;
    to: string;
    keywords: string;
    matchPrefix?: boolean;
}

const ADMIN_NAV_ROUTES: readonly AdminNavRouteSpec[] = [
    {
        id: "overview",
        label: "Overview",
        group: "core",
        groupLabel: "Core",
        icon: "i-ph-squares-four",
        to: "/admin",
        keywords: "dashboard status uptime usage live sessions voices prewarm cache heatmap",
    },
    {
        id: "cost",
        label: "Cost",
        group: "core",
        groupLabel: "Core",
        icon: "i-ph-currency-dollar",
        to: "/admin/cost",
        keywords: "billing railway cloudflare budget spend daily burn",
    },
    {
        id: "security",
        label: "Security",
        group: "operations",
        groupLabel: "Operations",
        icon: "i-ph-shield-warning",
        to: "/admin/security",
        keywords: "incidents audit origins bot signals bans moderation blind ban",
    },
    {
        id: "feedback",
        label: "Feedback",
        group: "operations",
        groupLabel: "Operations",
        icon: "i-ph-chat-text",
        to: "/admin/feedback",
        keywords: "reports issues markdown submissions",
    },
    {
        id: "changelog",
        label: "Changelog",
        group: "operations",
        groupLabel: "Operations",
        icon: "i-ph-megaphone",
        to: "/admin/changelog",
        keywords: "release notes publish announcements policy template",
        matchPrefix: true,
    },
    {
        id: "source-control",
        label: "Source Control",
        group: "system",
        groupLabel: "System",
        icon: "i-ph-git-branch",
        to: "/admin/source-control",
        keywords: "github prs issues ci packages advisories",
    },
    {
        id: "infra",
        label: "Infrastructure",
        group: "system",
        groupLabel: "System",
        icon: "i-ph-hard-drives",
        to: "/admin/infra",
        keywords: "topology railway cloudflare logs deployments env d1 volume",
    },
    {
        id: "settings",
        label: "Settings",
        group: "system",
        groupLabel: "System",
        icon: "i-ph-sliders-horizontal",
        to: "/admin/settings",
        keywords: "presence flags rollout official server alerts webhook",
    },
];

interface PublicPageLinkSpec {
    id: string;
    label: string;
    group: "Product" | "Legal";
    icon: string;
    to: string;
    keywords: string;
}

/**
 * Typed registry of live public-facing routes. Future routes (e.g. Home `/` and User Guide `/guide`)
 * can be added here without changing the sidebar layout.
 */
const PUBLIC_NAV_PAGES: readonly PublicPageLinkSpec[] = [
    {
        id: "public-live",
        label: "Live TTS",
        group: "Product",
        icon: "i-ph-broadcast",
        to: "/live",
        keywords: "live tts stream overlay obs youtube twitch 配信",
    },
    {
        id: "public-status",
        label: "Status",
        group: "Product",
        icon: "i-ph-heartbeat",
        to: "/uptime",
        keywords: "uptime status public 稼働状況",
    },
    {
        id: "public-changelog",
        label: "Changelog",
        group: "Product",
        icon: "i-ph-newspaper",
        to: "/changelog",
        keywords: "releases notes public 更新履歴",
    },
    {
        id: "public-invite",
        label: "Invite Bot",
        group: "Product",
        icon: "i-ph-user-plus",
        to: "/invite",
        keywords: "discord add server invite 招待",
    },
    {
        id: "public-terms",
        label: "Terms of Service",
        group: "Legal",
        icon: "i-ph-file-text",
        to: "/terms",
        keywords: "legal terms tos 利用規約",
    },
    {
        id: "public-privacy",
        label: "Privacy Policy",
        group: "Legal",
        icon: "i-ph-shield-check",
        to: "/privacy",
        keywords: "legal privacy data プライバシーポリシー",
    },
];

const PUBLIC_PRODUCT_PAGES = PUBLIC_NAV_PAGES.filter((p) => p.group === "Product");
const PUBLIC_LEGAL_PAGES = PUBLIC_NAV_PAGES.filter((p) => p.group === "Legal");

const SETTINGS_DEEP_ITEMS: readonly CommandPaletteItem[] = [
    {
        id: "settings-tab-presence",
        label: "Bot presence",
        group: "Settings",
        scope: "settings",
        icon: "i-ph-sliders-horizontal",
        to: "/admin/settings?tab=presence",
        subtitle: "Online status & Discord activity",
        keywords: "presence status online idle dnd activity",
    },
    {
        id: "settings-tab-official",
        label: "Official support server",
        group: "Settings",
        scope: "settings",
        icon: "i-ph-sliders-horizontal",
        to: "/admin/settings?tab=official",
        subtitle: "Review & announcement channels",
        keywords: "official server review announce crosspost",
    },
    {
        id: "settings-tab-flags",
        label: "Feature flags",
        group: "Settings",
        scope: "settings",
        icon: "i-ph-flag",
        to: "/admin/settings?tab=flags",
        subtitle: "Rollout percentages & overrides",
        keywords: "flags rollout override live feature",
    },
    {
        id: "settings-tab-security",
        label: "Security alerts",
        group: "Settings",
        scope: "settings",
        icon: "i-ph-bell",
        to: "/admin/settings?tab=security",
        subtitle: "Webhook & alert threshold",
        keywords: "security alert webhook severity",
    },
];

const NAV_SECTIONS: readonly { key: AdminNavGroupKey; title: string | null }[] = [
    { key: "core", title: null },
    { key: "operations", title: "Operations" },
    { key: "system", title: "System" },
];

type SidebarNavGroups = Record<AdminNavGroupKey, NavigationMenuItem[]>;

function buildBadgeDecoration(
    count: number,
    tooltipText: string,
    isHigh: boolean,
    collapsed: boolean,
): Partial<NavigationMenuItem> {
    if (count <= 0) {
        return {};
    }
    if (collapsed) {
        return {
            chip: {
                color: isHigh ? "error" : "neutral",
                size: "2xs",
                inset: true,
                ui: isHigh ? ROSE_CHIP_UI : MONO_CHIP_UI,
            },
            tooltip: { text: tooltipText },
        };
    }
    return {
        badge: {
            label: formatNavBadgeCount(count),
            color: isHigh ? "error" : "neutral",
            variant: "subtle",
            class: isHigh ? ROSE_BADGE_CLASS : MONO_BADGE_CLASS,
        },
    };
}

function buildTextBadgeDecoration(
    text: string,
    tooltipText: string,
    collapsed: boolean,
): Partial<NavigationMenuItem> {
    if (!text) {
        return {};
    }
    if (collapsed) {
        return {
            tooltip: { text: tooltipText },
        };
    }
    return {
        badge: {
            label: text,
            color: "neutral",
            variant: "subtle",
            class: MONO_BADGE_CLASS,
        },
    };
}

function buildNavGroups(collapsed: boolean): SidebarNavGroups {
    const feedbackOpen = badges.value.feedbackOpen;
    const securityOpen = badges.value.securityOpen;
    const securityHighPlus = badges.value.securityOpenHighPlus;
    const securityIsHigh = securityHighPlus > 0;
    const dailyBurnText = formatDailyBurnBadge(badges.value.dailyBurnUsd);
    const path = currentPath.value;

    const groups: SidebarNavGroups = { core: [], operations: [], system: [] };
    for (const spec of ADMIN_NAV_ROUTES) {
        const active = spec.matchPrefix
            ? path === spec.to || path.startsWith(`${spec.to}/`)
            : path === spec.to;
        const extra =
            spec.id === "cost"
                ? buildTextBadgeDecoration(
                      dailyBurnText,
                      dailyBurnText ? `Cost · ${dailyBurnText}` : "Cost",
                      collapsed,
                  )
                : spec.id === "feedback"
                  ? buildBadgeDecoration(
                        feedbackOpen,
                        `Feedback · ${feedbackOpen} open`,
                        false,
                        collapsed,
                    )
                  : spec.id === "security"
                    ? buildBadgeDecoration(
                          securityOpen,
                          securityIsHigh
                              ? `Security · ${securityOpen} open (${securityHighPlus} high+)`
                              : `Security · ${securityOpen} open`,
                          securityIsHigh,
                          collapsed,
                      )
                    : {};
        groups[spec.group].push({
            label: spec.label,
            icon: spec.icon,
            to: spec.to,
            active,
            ...extra,
        });
    }
    return groups;
}

const expandedNavGroups = computed<SidebarNavGroups>(() => buildNavGroups(false));
const collapsedNavGroups = computed<SidebarNavGroups>(() => buildNavGroups(true));

const commandPaletteItems: readonly CommandPaletteItem[] = [
    ...ADMIN_NAV_ROUTES.map(({ id, label, groupLabel, icon, to, keywords }) => ({
        id,
        label,
        group: groupLabel,
        scope: "pages" as const,
        icon,
        to,
        keywords,
    })),
    ...SETTINGS_DEEP_ITEMS,
    ...PUBLIC_NAV_PAGES.map(({ id, label, icon, to, keywords }) => ({
        id,
        label,
        group: "Public pages",
        scope: "pages" as const,
        icon,
        to,
        subtitle: to,
        keywords,
        external: true,
    })),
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
    void adminClientCache.getRevision();
    const env = adminClientCache.getOverview();
    if (!env) {
        return null;
    }
    const ov = env.overview;
    const statusLabel = ov?.discord_connected ? "Healthy" : env.online ? "Standby" : "Offline";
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
    publicPopoverOpen.value = false;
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

onMounted(() => {
    clientHydrated.value = true;
    activateNavBadges();
    void refreshNavBadges();
    if (typeof document !== "undefined") {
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
            v-model:collapsed="sidebarCollapsed"
            collapsible
            :min-size="200"
            :max-size="280"
            :default-size="240"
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
                        aria-label="Collapse sidebar"
                        class="touch-target hidden text-neutral-500 hover:text-neutral-950 lg:inline-flex dark:text-neutral-400 dark:hover:text-white"
                    />
                </div>
            </template>

            <template #default="{ collapsed }">
                <UTooltip v-if="collapsed" text="Search... (⌘K)" :content="{ side: 'right' }">
                    <UButton
                        icon="i-ph-magnifying-glass"
                        color="neutral"
                        variant="outline"
                        size="sm"
                        square
                        aria-label="Search admin console (Command K)"
                        class="mx-auto mb-2"
                        @click="commandPaletteOpen = true"
                    />
                </UTooltip>
                <button
                    v-else
                    type="button"
                    aria-label="Search admin console (Command K)"
                    class="mb-2 flex h-8 w-full cursor-pointer items-center justify-between gap-2 rounded-lg border border-neutral-200 bg-white px-2.5 text-[13px]/4 text-neutral-500 transition-colors hover:border-neutral-300 hover:text-neutral-900 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:border-neutral-800 dark:bg-neutral-950 dark:text-neutral-400 dark:hover:border-neutral-700 dark:hover:text-neutral-200 dark:focus-visible:outline-white"
                    @click="commandPaletteOpen = true"
                >
                    <span class="inline-flex items-center gap-2">
                        <UIcon name="i-ph-magnifying-glass" class="size-3.5" aria-hidden="true" />
                        <span>Search...</span>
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
                    <template v-for="section in NAV_SECTIONS" :key="section.key">
                        <template v-if="section.title">
                            <div
                                v-if="collapsed"
                                class="mx-auto my-2 h-px w-6 bg-neutral-200 dark:bg-neutral-800"
                                aria-hidden="true"
                            />
                            <p
                                v-else
                                class="text-micro px-2 pt-3 pb-1 text-neutral-500 dark:text-neutral-400"
                            >
                                {{ section.title }}
                            </p>
                        </template>

                        <UNavigationMenu
                            :collapsed="collapsed"
                            :items="
                                collapsed
                                    ? collapsedNavGroups[section.key]
                                    : expandedNavGroups[section.key]
                            "
                            orientation="vertical"
                            color="neutral"
                            variant="pill"
                            tooltip
                            :ui="collapsed ? collapsedNavUi : expandedNavUi"
                        />
                    </template>
                </div>

                <div class="mt-auto pt-3">
                    <NuxtLink
                        v-if="!collapsed && cachedSidebarSummary"
                        to="/admin"
                        class="mb-2.5 block rounded-xl border border-neutral-200 bg-white p-3 transition-colors hover:border-neutral-300 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:border-neutral-800 dark:bg-neutral-950 dark:hover:border-neutral-700 dark:focus-visible:outline-white"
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
                            class="font-mono mt-2.5 flex items-baseline justify-between gap-2 border-t border-neutral-100 pt-2 text-[11px]/4 tabular-nums text-neutral-500 dark:border-neutral-900 dark:text-neutral-400"
                        >
                            <span v-if="cachedSidebarSummary.requestsLabel">
                                {{ cachedSidebarSummary.requestsLabel }}
                            </span>
                            <span v-if="cachedSidebarSummary.uptimeLabel">
                                {{ cachedSidebarSummary.uptimeLabel }}
                            </span>
                        </div>
                    </NuxtLink>

                    <UPopover
                        v-model:open="publicPopoverOpen"
                        :content="{
                            side: collapsed ? 'right' : 'top',
                            align: collapsed ? 'end' : 'start',
                            sideOffset: 8,
                        }"
                        :ui="{
                            content:
                                'w-56 rounded-xl border border-neutral-200 bg-white p-1.5 shadow-lg dark:border-neutral-800 dark:bg-neutral-950',
                        }"
                    >
                        <button
                            v-if="!collapsed"
                            type="button"
                            class="flex h-8.5 w-full cursor-pointer items-center justify-between gap-2 rounded-lg border border-neutral-200/80 bg-white/70 px-2.5 text-[12.5px]/4 font-medium text-neutral-700 transition-colors hover:border-neutral-300 hover:bg-white hover:text-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:border-neutral-800/80 dark:bg-neutral-950/70 dark:text-neutral-300 dark:hover:border-neutral-700 dark:hover:bg-neutral-950 dark:hover:text-white dark:focus-visible:outline-white"
                        >
                            <span class="inline-flex items-center gap-2">
                                <UIcon
                                    name="i-ph-globe"
                                    class="size-3.5 text-neutral-500 dark:text-neutral-400"
                                    aria-hidden="true"
                                />
                                <span>Public pages</span>
                            </span>
                            <span
                                class="font-mono inline-flex items-center gap-1 text-[11px] tabular-nums text-neutral-500 dark:text-neutral-400"
                            >
                                <span>{{ PUBLIC_NAV_PAGES.length }}</span>
                                <UIcon
                                    name="i-ph-caret-up"
                                    class="size-3 transition-transform"
                                    :class="publicPopoverOpen ? 'rotate-180' : ''"
                                    aria-hidden="true"
                                />
                            </span>
                        </button>

                        <UButton
                            v-else
                            icon="i-ph-globe"
                            color="neutral"
                            variant="ghost"
                            size="sm"
                            square
                            aria-label="Public pages"
                            class="mx-auto flex text-neutral-500 hover:text-neutral-950 dark:text-neutral-400 dark:hover:text-white"
                        />

                        <template #content>
                            <div class="space-y-1">
                                <p
                                    class="text-micro px-2 pt-1 pb-0.5 text-neutral-500 dark:text-neutral-400"
                                >
                                    Product
                                </p>
                                <a
                                    v-for="page in PUBLIC_PRODUCT_PAGES"
                                    :key="page.id"
                                    :href="page.to"
                                    target="_blank"
                                    rel="noopener noreferrer"
                                    class="flex items-center justify-between gap-2 rounded-lg px-2 py-1.5 text-[12.5px]/4 text-neutral-700 transition-colors hover:bg-neutral-100 hover:text-neutral-950 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 dark:text-neutral-300 dark:hover:bg-neutral-900 dark:hover:text-white dark:focus-visible:outline-white"
                                    @click="publicPopoverOpen = false"
                                >
                                    <span class="inline-flex min-w-0 items-center gap-2">
                                        <UIcon
                                            :name="page.icon"
                                            class="size-3.5 shrink-0 text-neutral-400 dark:text-neutral-500"
                                            aria-hidden="true"
                                        />
                                        <span class="truncate">{{ page.label }}</span>
                                    </span>
                                    <span
                                        class="font-mono inline-flex shrink-0 items-center gap-0.5 text-[11px] text-neutral-400 dark:text-neutral-500"
                                    >
                                        <span>{{ page.to }}</span>
                                        <UIcon
                                            name="i-ph-arrow-up-right"
                                            class="size-3"
                                            aria-hidden="true"
                                        />
                                    </span>
                                </a>

                                <div class="my-1 h-px bg-neutral-200 dark:bg-neutral-800" />

                                <p
                                    class="text-micro px-2 pt-0.5 pb-0.5 text-neutral-500 dark:text-neutral-400"
                                >
                                    Legal
                                </p>
                                <a
                                    v-for="page in PUBLIC_LEGAL_PAGES"
                                    :key="page.id"
                                    :href="page.to"
                                    target="_blank"
                                    rel="noopener noreferrer"
                                    class="flex items-center justify-between gap-2 rounded-lg px-2 py-1.5 text-[12.5px]/4 text-neutral-700 transition-colors hover:bg-neutral-100 hover:text-neutral-950 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 dark:text-neutral-300 dark:hover:bg-neutral-900 dark:hover:text-white dark:focus-visible:outline-white"
                                    @click="publicPopoverOpen = false"
                                >
                                    <span class="inline-flex min-w-0 items-center gap-2">
                                        <UIcon
                                            :name="page.icon"
                                            class="size-3.5 shrink-0 text-neutral-400 dark:text-neutral-500"
                                            aria-hidden="true"
                                        />
                                        <span class="truncate">{{ page.label }}</span>
                                    </span>
                                    <span
                                        class="font-mono inline-flex shrink-0 items-center gap-0.5 text-[11px] text-neutral-400 dark:text-neutral-500"
                                    >
                                        <span>{{ page.to }}</span>
                                        <UIcon
                                            name="i-ph-arrow-up-right"
                                            class="size-3"
                                            aria-hidden="true"
                                        />
                                    </span>
                                </a>
                            </div>
                        </template>
                    </UPopover>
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
                        :text="ownerHandle ? `${owner.name} (${ownerHandle})` : owner.name"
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
                                <p
                                    v-if="ownerHandle"
                                    class="font-mono truncate text-[11px]/4 text-neutral-500 dark:text-neutral-400"
                                >
                                    {{ ownerHandle }}
                                </p>
                            </div>
                        </div>
                    </UTooltip>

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
            </template>
        </UDashboardSidebar>

        <slot />

        <AdminCommandPalette v-model:open="commandPaletteOpen" :items="commandPaletteItems" />
    </UDashboardGroup>
</template>
