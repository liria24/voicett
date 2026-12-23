<script setup lang="ts">
import type { NavigationMenuItem } from "@nuxt/ui";
import { useRouter, useShared } from "@void/vue";
import { computed, ref, watch } from "vue";
import type { AdminSharedData } from "../../types/dashboard";

const router = useRouter();
const shared = useShared<AdminSharedData>();
const sidebarOpen = ref(false);
const signingOut = ref(false);

const owner = computed(() => shared.owner ?? null);
const currentPath = computed(() => {
    const raw = router.path.replace(/\/+$/, "");
    return raw || "/";
});

// Nuxt UI's built-in autoClose watches Nuxt's useRoute() stub under router:false,
// so close the mobile slideover explicitly on Void route changes.
watch(
    () => router.path,
    () => {
        sidebarOpen.value = false;
    },
);

const primaryNavItems = computed<NavigationMenuItem[]>(() => [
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
    {
        label: "Feedback",
        icon: "i-ph-chat-text",
        to: "/admin/feedback",
        active: currentPath.value === "/admin/feedback",
    },
]);

const secondaryNavItems: NavigationMenuItem[] = [
    {
        label: "Invite bot",
        icon: "i-ph-user-plus",
        to: "/invite",
        target: "_blank",
        external: true,
    },
];

async function handleSignOut(): Promise<void> {
    signingOut.value = true;
    try {
        const { auth } = await import("void/client/vue");
        await auth.signOut();
    } finally {
        window.location.href = "/login";
    }
}
</script>

<template>
    <UDashboardGroup
        storage="local"
        storage-key="voicett-admin"
        :storage-options="{ initOnMounted: true }"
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
                content: 'bg-white dark:bg-neutral-950 max-w-[272px] border-e border-neutral-200 dark:border-neutral-800',
            }"
        >
            <template #header="{ collapsed }">
                <ULink
                    to="/admin"
                    class="flex items-center gap-2 text-neutral-950 transition-opacity duration-150 hover:opacity-75 dark:text-white"
                    :class="collapsed ? 'mx-auto justify-center' : 'w-full'"
                    aria-label="voicett home"
                >
                    <UIcon v-if="collapsed" name="i-ph-waveform" class="h-5 w-5 shrink-0" />
                    <span
                        v-else
                        class="text-[15px] font-semibold tracking-[-0.025em]"
                    >
                        voicett
                    </span>
                </ULink>
            </template>

            <template #default="{ collapsed }">
                <UNavigationMenu
                    :collapsed="collapsed"
                    :items="primaryNavItems"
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

                <UNavigationMenu
                    :collapsed="collapsed"
                    :items="secondaryNavItems"
                    orientation="vertical"
                    color="neutral"
                    variant="pill"
                    tooltip
                    class="mt-auto"
                    :ui="{
                        link: collapsed
                            ? 'justify-center py-2.5'
                            : 'py-2 text-[13px] font-medium',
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
