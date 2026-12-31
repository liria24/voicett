<script setup lang="ts">
import type { AdminSearchResultItem, AdminSearchScope } from "~~/shared/types/search";

import { adminClientCache } from "~/utils/admin-cache";

export interface CommandPaletteItem {
    id: string;
    label: string;
    group: string;
    scope: Exclude<AdminSearchScope, "all">;
    icon: string;
    to: string;
    subtitle?: string;
    keywords?: string;
    external?: boolean;
}

interface PaletteRow {
    id: string;
    scope: Exclude<AdminSearchScope, "all">;
    group: string;
    kind?: string;
    title: string;
    subtitle?: string;
    snippetParts?: readonly { text: string; match: boolean }[];
    badge?: string;
    badgeTone?: "neutral" | "warn" | "error" | "ok";
    icon: string;
    to: string;
    external?: boolean;
    keywords?: string;
}

const SCOPES: readonly { id: AdminSearchScope; label: string }[] = [
    { id: "all", label: "All" },
    { id: "pages", label: "Pages" },
    { id: "security", label: "Security" },
    { id: "feedback", label: "Feedback" },
    { id: "changelog", label: "Changelog" },
    { id: "source", label: "Source" },
    { id: "infra", label: "Infra" },
    { id: "settings", label: "Settings" },
];

const SCOPE_ICON: Record<Exclude<AdminSearchScope, "all">, string> = {
    pages: "i-ph-squares-four",
    security: "i-ph-shield-warning",
    feedback: "i-ph-chat-text",
    changelog: "i-ph-megaphone",
    source: "i-ph-git-branch",
    infra: "i-ph-hard-drives",
    settings: "i-ph-sliders-horizontal",
};

const SCOPE_GROUP_LABEL: Record<Exclude<AdminSearchScope, "all">, string> = {
    pages: "Pages",
    security: "Security",
    feedback: "Feedback",
    changelog: "Changelog",
    source: "Source Control",
    infra: "Infrastructure",
    settings: "Settings",
};

const props = defineProps<{
    open: boolean;
    items: readonly CommandPaletteItem[];
}>();

const emit = defineEmits<{
    "update:open": [value: boolean];
}>();

const router = useRouter();
const { handleAuthFailure } = useAdminAuth();

const query = ref("");
const activeScope = ref<AdminSearchScope>("all");
const activeIndex = ref(0);
const serverItems = ref<AdminSearchResultItem[]>([]);
const serverLoading = ref(false);
const inputRef = ref<HTMLInputElement | null>(null);
const listboxRef = ref<HTMLElement | null>(null);

let searchTimer: ReturnType<typeof setTimeout> | null = null;
let searchController: AbortController | null = null;

function cancelRemoteSearch(): void {
    if (searchTimer !== null) {
        clearTimeout(searchTimer);
        searchTimer = null;
    }
    if (searchController) {
        searchController.abort();
        searchController = null;
    }
    serverLoading.value = false;
}

const openTick = ref(0);

/**
 * Collects instant local search entries from already-populated client caches (zero network calls)
 * so Feedback, Security, Feature Flags, Changelog, Source Control, and Infrastructure items are
 * immediately searchable without waking Railway Core.
 */
const cachedClientRows = computed<PaletteRow[]>(() => {
    void adminClientCache.getRevision();
    void openTick.value;
    const out: PaletteRow[] = [];

    const fbOpen = adminClientCache.getFeedback("open");
    const fbAll = adminClientCache.getFeedback("all");
    const fbSeen = new Set<number>();
    for (const snap of [fbOpen, fbAll]) {
        for (const item of snap?.items ?? []) {
            if (fbSeen.has(item.id)) {
                continue;
            }
            fbSeen.add(item.id);
            out.push({
                id: `feedback:${item.id}`,
                scope: "feedback",
                group: "Feedback",
                kind: `#${item.id}`,
                title: item.message.slice(0, 96),
                subtitle: [item.category, item.user_key, item.guild_key]
                    .filter(Boolean)
                    .join(" · "),
                badge: item.status,
                badgeTone: item.status === "resolved" ? "ok" : "neutral",
                icon: "i-ph-chat-text",
                to: `/admin/feedback?selected=${item.id}`,
                keywords: `${item.id} ${item.category} ${item.user_key ?? ""} ${item.guild_key ?? ""}`,
            });
        }
    }

    const secOpen = adminClientCache.getSecurity("open");
    const secSeen = new Set<number>();
    for (const inc of secOpen?.incidents ?? []) {
        if (secSeen.has(inc.id)) {
            continue;
        }
        secSeen.add(inc.id);
        out.push({
            id: `incident:${inc.id}`,
            scope: "security",
            group: "Security",
            kind: `INC-${inc.id}`,
            title: inc.title,
            subtitle: `${inc.category} · ${inc.status}`,
            badge: inc.severity,
            badgeTone:
                inc.severity === "critical" || inc.severity === "high"
                    ? "error"
                    : inc.severity === "medium"
                      ? "warn"
                      : "neutral",
            icon: "i-ph-shield-warning",
            to: `/admin/security?tab=incidents&incident=${inc.id}&status=${encodeURIComponent(inc.status)}`,
            keywords: `${inc.id} ${inc.category} ${inc.severity} ${inc.fingerprint}`,
        });
    }

    const clAll = adminClientCache.getChangelog("all");
    for (const entry of clAll?.items ?? []) {
        out.push({
            id: `changelog:${entry.id}`,
            scope: "changelog",
            group: "Changelog",
            kind: entry.version,
            title: entry.title_ja || entry.title_en || entry.version,
            subtitle: entry.title_en || undefined,
            badge: entry.status,
            badgeTone: entry.status === "published" ? "ok" : "neutral",
            icon: "i-ph-megaphone",
            to: `/admin/changelog/${entry.id}`,
            keywords: `${entry.version} ${entry.status} ${entry.title_ja} ${entry.title_en ?? ""}`,
        });
    }

    const flags = adminClientCache.getFlags();
    for (const flag of flags?.flags ?? []) {
        out.push({
            id: `cache:flag:${flag.key}`,
            scope: "settings",
            group: "Settings",
            kind: "Flag",
            title: flag.title,
            subtitle: flag.key,
            badge: flag.config.enabled ? `${flag.config.rollout_percent}%` : "off",
            badgeTone: flag.config.enabled ? "ok" : "neutral",
            icon: "i-ph-flag",
            to: `/admin/settings?tab=flags&flag=${encodeURIComponent(flag.key)}`,
            keywords: `${flag.key} ${flag.title} ${flag.description} feature flag`,
        });
    }

    const infra = adminClientCache.getInfra();
    if (infra) {
        for (const dep of (infra.core?.deployments ?? []).slice(0, 6)) {
            const sha = dep.commit_hash ? dep.commit_hash.slice(0, 7) : dep.id.slice(0, 8);
            const region = dep.instances[0]?.region ?? infra.core?.service?.region ?? null;
            out.push({
                id: `cache:dep:${dep.id}`,
                scope: "infra",
                group: "Infrastructure",
                kind: `Core · ${sha}`,
                title: dep.commit_message ?? `Deployment ${sha}`,
                subtitle: [dep.status, region, dep.branch].filter(Boolean).join(" · "),
                icon: "i-ph-hard-drives",
                to: "/admin/infra?tab=deployments",
                keywords: `deploy railway core ${dep.id} ${sha} ${dep.status} ${dep.branch ?? ""}`,
            });
        }
    }

    const sc = adminClientCache.getSourceControl("open");
    if (sc) {
        for (const pr of sc.pull_requests.slice(0, 8)) {
            const authorLogin = pr.author?.login ?? "";
            out.push({
                id: `pr:${pr.repo}:${pr.number}`,
                scope: "source",
                group: "Source Control",
                kind: `PR #${pr.number}`,
                title: pr.title,
                subtitle: [pr.repo, authorLogin].filter(Boolean).join(" · "),
                icon: "i-ph-git-pull-request",
                to: "/admin/source-control?tab=pull_requests",
                keywords: `pr ${pr.number} ${pr.repo} ${authorLogin}`,
            });
        }
        for (const alert of sc.security_alerts.slice(0, 6)) {
            out.push({
                id: `alert:${alert.repo ?? ""}:${alert.id}`,
                scope: "source",
                group: "Source Control",
                kind: "Advisory",
                title: alert.title,
                subtitle: [alert.repo, alert.package_name].filter(Boolean).join(" · "),
                badge: alert.severity,
                badgeTone:
                    alert.severity === "critical" || alert.severity === "high"
                        ? "error"
                        : alert.severity === "medium"
                          ? "warn"
                          : "neutral",
                icon: "i-ph-shield-warning",
                to: "/admin/source-control?tab=security",
                keywords: `advisory security ${alert.repo ?? ""} ${alert.package_name ?? ""}`,
            });
        }
    }

    return out;
});

const staticRows = computed<PaletteRow[]>(() =>
    props.items.map((item) => ({
        id: item.id,
        scope: item.scope,
        group: item.group,
        title: item.label,
        subtitle: item.subtitle,
        icon: item.icon,
        to: item.to,
        external: item.external,
        keywords: item.keywords,
    })),
);

function matchesQuery(row: PaletteRow, terms: readonly string[]): boolean {
    if (terms.length === 0) {
        return true;
    }
    const haystack = [
        row.title,
        row.subtitle ?? "",
        row.kind ?? "",
        row.group,
        row.keywords ?? "",
        row.to,
    ]
        .join(" ")
        .toLowerCase();
    return terms.every((term) => haystack.includes(term));
}

const visibleRows = computed<PaletteRow[]>(() => {
    const scope = activeScope.value;
    const raw = query.value.trim().toLowerCase();
    const terms = raw ? raw.split(/\s+/).filter(Boolean) : [];

    const merged: PaletteRow[] = [];
    const seenIds = new Set<string>();

    const pushIfMatches = (row: PaletteRow, checkTerms: boolean): void => {
        if (scope !== "all" && row.scope !== scope) {
            return;
        }
        if (seenIds.has(row.id)) {
            return;
        }
        if (checkTerms && !matchesQuery(row, terms)) {
            return;
        }
        seenIds.add(row.id);
        merged.push(row);
    };

    for (const row of staticRows.value) {
        pushIfMatches(row, true);
    }

    for (const remote of serverItems.value) {
        pushIfMatches(
            {
                id: remote.id,
                scope: remote.scope,
                group: SCOPE_GROUP_LABEL[remote.scope],
                kind: remote.kind,
                title: remote.title,
                subtitle: remote.subtitle,
                snippetParts: remote.snippetParts,
                badge: remote.badge,
                badgeTone: remote.badgeTone,
                icon: SCOPE_ICON[remote.scope],
                to: remote.to,
            },
            false,
        );
    }

    if (terms.length > 0 || scope !== "all") {
        for (const cached of cachedClientRows.value) {
            pushIfMatches(cached, true);
        }
    }

    return merged.slice(0, 36);
});

const groupedVisibleRows = computed(() => {
    const groups: Array<{ name: string; items: Array<{ row: PaletteRow; flatIndex: number }> }> =
        [];
    const byName = new Map<
        string,
        { name: string; items: Array<{ row: PaletteRow; flatIndex: number }> }
    >();
    visibleRows.value.forEach((row, flatIndex) => {
        let group = byName.get(row.group);
        if (!group) {
            group = { name: row.group, items: [] };
            byName.set(row.group, group);
            groups.push(group);
        }
        group.items.push({ row, flatIndex });
    });
    return groups;
});

async function runRemoteSearch(q: string, scope: AdminSearchScope): Promise<void> {
    cancelRemoteSearch();
    if (
        !import.meta.client ||
        q.length < 2 ||
        scope === "pages" ||
        scope === "infra" ||
        scope === "settings"
    ) {
        serverItems.value = [];
        return;
    }

    const controller = new AbortController();
    searchController = controller;
    serverLoading.value = true;
    try {
        const params = new URLSearchParams({ q, scope, limit: "20" });
        const res = await fetch(`/api/admin/search?${params.toString()}`, {
            signal: controller.signal,
        });
        if (handleAuthFailure(res)) {
            emit("update:open", false);
            return;
        }
        if (!res.ok) {
            return;
        }
        const payload = (await res.json()) as { items?: AdminSearchResultItem[] };
        if (searchController === controller) {
            serverItems.value = Array.isArray(payload.items) ? payload.items : [];
        }
    } catch {
        // Ignore aborts and transient network errors; local instant results remain visible.
    } finally {
        if (searchController === controller) {
            searchController = null;
            serverLoading.value = false;
        }
    }
}

watch([query, activeScope], ([nextQuery, nextScope]) => {
    activeIndex.value = 0;
    const trimmed = nextQuery.trim();
    if (trimmed.length < 2) {
        cancelRemoteSearch();
        serverItems.value = [];
        return;
    }
    if (searchTimer !== null) {
        clearTimeout(searchTimer);
    }
    searchTimer = setTimeout(() => {
        searchTimer = null;
        void runRemoteSearch(trimmed, nextScope);
    }, 160);
});

watch(
    () => props.open,
    (isOpen) => {
        if (isOpen) {
            openTick.value++;
            query.value = "";
            activeScope.value = "all";
            activeIndex.value = 0;
            serverItems.value = [];
            void nextTick(() => {
                inputRef.value?.focus();
            });
        } else {
            cancelRemoteSearch();
        }
    },
);

onBeforeUnmount(() => {
    cancelRemoteSearch();
});

function optionId(index: number): string {
    return `admin-cmd-option-${index}`;
}

const activeOptionId = computed<string | undefined>(() =>
    visibleRows.value.length > 0 &&
    activeIndex.value >= 0 &&
    activeIndex.value < visibleRows.value.length
        ? optionId(activeIndex.value)
        : undefined,
);

watch(activeIndex, (idx) => {
    if (!props.open || !import.meta.client) {
        return;
    }
    void nextTick(() => {
        const el = listboxRef.value?.querySelector<HTMLElement>(`[data-cmd-index="${idx}"]`);
        el?.scrollIntoView({ block: "nearest" });
    });
});

function openRow(row: PaletteRow): void {
    emit("update:open", false);
    if (row.external) {
        if (import.meta.client) {
            window.open(row.to, "_blank", "noopener,noreferrer");
        }
        return;
    }
    void router.push(row.to);
}

function handleKeyDown(event: KeyboardEvent): void {
    const total = visibleRows.value.length;
    if (event.key === "ArrowDown") {
        event.preventDefault();
        if (total > 0) {
            activeIndex.value = (activeIndex.value + 1) % total;
        }
    } else if (event.key === "ArrowUp") {
        event.preventDefault();
        if (total > 0) {
            activeIndex.value = (activeIndex.value - 1 + total) % total;
        }
    } else if (event.key === "Enter") {
        const chosen = visibleRows.value[activeIndex.value];
        if (chosen) {
            event.preventDefault();
            openRow(chosen);
        }
    }
}

function badgeClass(tone?: "neutral" | "warn" | "error" | "ok"): string {
    if (tone === "error") {
        return "bg-rose-500/12 text-rose-700 dark:bg-rose-500/20 dark:text-rose-300";
    }
    if (tone === "warn") {
        return "bg-amber-500/12 text-amber-800 dark:bg-amber-500/20 dark:text-amber-300";
    }
    if (tone === "ok") {
        return "bg-emerald-500/12 text-emerald-700 dark:bg-emerald-500/20 dark:text-emerald-300";
    }
    return "bg-neutral-200/80 text-neutral-700 dark:bg-neutral-800 dark:text-neutral-300";
}
</script>

<template>
    <UModal
        :open="props.open"
        title="Search admin console"
        description="Search pages, security incidents, feedback, changelog entries, source control, and settings."
        :ui="{
            content: 'max-w-xl divide-y divide-neutral-200 dark:divide-neutral-800',
            header: 'sr-only',
            body: 'p-0 sm:p-0',
        }"
        @update:open="emit('update:open', $event)"
    >
        <template #body>
            <div>
                <div
                    class="flex items-center gap-2.5 border-b border-neutral-200 px-4 py-3 dark:border-neutral-800"
                >
                    <UIcon
                        name="i-ph-magnifying-glass"
                        class="size-4 shrink-0 text-neutral-400 dark:text-neutral-500"
                        aria-hidden="true"
                    />
                    <input
                        ref="inputRef"
                        v-model="query"
                        type="search"
                        role="combobox"
                        aria-autocomplete="list"
                        :aria-expanded="visibleRows.length > 0"
                        aria-controls="admin-cmd-listbox"
                        :aria-activedescendant="activeOptionId"
                        aria-label="Search admin console"
                        placeholder="Search pages, incidents, releases, PRs, flags..."
                        class="h-7 w-full bg-transparent text-[14px]/5 text-neutral-950 placeholder:text-neutral-500 focus:outline-none dark:text-white dark:placeholder:text-neutral-400"
                        @keydown="handleKeyDown"
                    />
                    <UIcon
                        v-if="serverLoading"
                        name="i-ph-spinner-gap"
                        class="size-4 shrink-0 animate-spin text-neutral-400"
                        aria-hidden="true"
                    />
                    <kbd
                        class="font-mono shrink-0 rounded border border-neutral-200 bg-neutral-100 px-1.5 py-0.5 text-[11px] leading-none text-neutral-500 dark:border-neutral-800 dark:bg-neutral-900 dark:text-neutral-400"
                    >
                        Esc
                    </kbd>
                </div>

                <div
                    role="group"
                    aria-label="Filter search scope"
                    class="no-scrollbar flex items-center gap-1 overflow-x-auto border-b border-neutral-200 bg-neutral-50 px-3 py-1.5 dark:border-neutral-800 dark:bg-neutral-900/60"
                >
                    <button
                        v-for="scope in SCOPES"
                        :key="scope.id"
                        type="button"
                        :aria-pressed="activeScope === scope.id"
                        class="cursor-pointer whitespace-nowrap rounded-md px-2 py-1 text-[12px]/4 font-medium transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:focus-visible:outline-white"
                        :class="
                            activeScope === scope.id
                                ? 'bg-neutral-950 text-white dark:bg-white dark:text-neutral-950'
                                : 'text-neutral-600 hover:bg-neutral-200/70 hover:text-neutral-950 dark:text-neutral-400 dark:hover:bg-neutral-800 dark:hover:text-white'
                        "
                        @click="activeScope = scope.id"
                    >
                        {{ scope.label }}
                    </button>
                </div>

                <div class="max-h-96 overflow-y-auto p-2">
                    <div
                        v-if="visibleRows.length === 0"
                        class="py-10 text-center text-[13px]/5 text-neutral-500 dark:text-neutral-400"
                    >
                        No matching results.
                    </div>

                    <div
                        v-else
                        id="admin-cmd-listbox"
                        ref="listboxRef"
                        role="listbox"
                        aria-label="Search results"
                        class="space-y-2"
                    >
                        <div
                            v-for="group in groupedVisibleRows"
                            :key="group.name"
                            class="space-y-0.5"
                        >
                            <p
                                class="text-micro px-2.5 pt-1.5 pb-1 text-neutral-500 dark:text-neutral-400"
                            >
                                {{ group.name }}
                            </p>
                            <button
                                v-for="{ row, flatIndex } in group.items"
                                :id="optionId(flatIndex)"
                                :key="row.id"
                                :data-cmd-index="flatIndex"
                                type="button"
                                role="option"
                                :aria-selected="activeIndex === flatIndex"
                                class="flex w-full cursor-pointer items-center justify-between gap-3 rounded-lg px-2.5 py-2 text-left transition-colors focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 dark:focus-visible:outline-white"
                                :class="
                                    activeIndex === flatIndex
                                        ? 'bg-neutral-100 text-neutral-950 dark:bg-neutral-900 dark:text-white'
                                        : 'text-neutral-700 hover:bg-neutral-100/70 dark:text-neutral-300 dark:hover:bg-neutral-900/70'
                                "
                                @mouseenter="activeIndex = flatIndex"
                                @click="openRow(row)"
                            >
                                <span class="flex min-w-0 items-start gap-2.5">
                                    <UIcon
                                        :name="row.icon"
                                        class="mt-0.5 size-4 shrink-0 text-neutral-500 dark:text-neutral-400"
                                        aria-hidden="true"
                                    />
                                    <span class="min-w-0">
                                        <span class="flex items-center gap-2">
                                            <span
                                                v-if="row.kind"
                                                class="font-mono shrink-0 text-[11px]/4 text-neutral-500 dark:text-neutral-400"
                                            >
                                                {{ row.kind }}
                                            </span>
                                            <span class="truncate text-[13px]/5 font-medium">
                                                {{ row.title }}
                                            </span>
                                        </span>
                                        <span
                                            v-if="row.snippetParts && row.snippetParts.length > 0"
                                            class="mt-0.5 block truncate text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                                        >
                                            <template
                                                v-for="(part, idx) in row.snippetParts"
                                                :key="idx"
                                            >
                                                <mark
                                                    v-if="part.match"
                                                    class="rounded-xs bg-neutral-200 px-0.5 text-neutral-950 dark:bg-neutral-700 dark:text-white"
                                                >
                                                    {{ part.text }}
                                                </mark>
                                                <template v-else>{{ part.text }}</template>
                                            </template>
                                        </span>
                                        <span
                                            v-else-if="row.subtitle"
                                            class="font-mono mt-0.5 block truncate text-[11.5px]/4 text-neutral-500 dark:text-neutral-400"
                                        >
                                            {{ row.subtitle }}
                                        </span>
                                    </span>
                                </span>

                                <span class="flex shrink-0 items-center gap-2">
                                    <span
                                        v-if="row.badge"
                                        class="font-mono rounded-full px-1.5 py-0.5 text-[10.5px]/3.5 font-medium capitalize"
                                        :class="badgeClass(row.badgeTone)"
                                    >
                                        {{ row.badge }}
                                    </span>
                                    <UIcon
                                        v-if="row.external"
                                        name="i-ph-arrow-up-right"
                                        class="size-3.5 text-neutral-400 dark:text-neutral-500"
                                        aria-hidden="true"
                                    />
                                </span>
                            </button>
                        </div>
                    </div>
                </div>

                <div
                    class="font-mono flex items-center justify-between gap-3 border-t border-neutral-200 bg-neutral-50 px-3.5 py-2 text-[11px]/4 text-neutral-500 dark:border-neutral-800 dark:bg-neutral-900/60 dark:text-neutral-400"
                >
                    <span class="tabular-nums">{{ visibleRows.length }} results</span>
                    <span>↑↓ navigate · ↵ open · Esc close</span>
                </div>
            </div>
        </template>
    </UModal>
</template>
