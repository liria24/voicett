<script setup lang="ts">
import type { OfficialServerGuildOption } from "~~/shared/types/voicett";

const ROLE_LABELS: Record<string, string> = {
    owner: "Owner",
    administrator: "Administrator",
    manage_guild: "Manage Server",
};

const open = defineModel<boolean>("open", { default: false });

const props = defineProps<{
    guilds: readonly OfficialServerGuildOption[];
    selectedGuildId: string;
}>();

const emit = defineEmits<{
    select: [guild: OfficialServerGuildOption];
}>();

const guildSearch = ref("");

const filteredGuilds = computed(() => {
    const q = guildSearch.value.trim().toLowerCase();
    if (!q) {
        return props.guilds;
    }
    return props.guilds.filter((g) => g.name.toLowerCase().includes(q) || g.id.includes(q));
});

function formatRoleLabel(role: OfficialServerGuildOption["permission_role"]): string {
    return ROLE_LABELS[role] ?? "Configured";
}

function handlePick(guild: OfficialServerGuildOption): void {
    open.value = false;
    emit("select", guild);
}

watch(open, (isOpen) => {
    if (!isOpen) {
        guildSearch.value = "";
    }
});
</script>

<template>
    <UModal
        v-model:open="open"
        title="Select official Discord server"
        description="Only servers where voicett is currently installed and you hold Owner, Administrator, or Manage Server permissions are listed."
        :ui="{ content: 'max-w-lg' }"
    >
        <template #body>
            <div class="space-y-3">
                <UInput
                    v-model="guildSearch"
                    icon="i-ph-magnifying-glass"
                    placeholder="Filter servers by name or ID..."
                    aria-label="Filter servers by name or ID"
                    size="sm"
                    class="w-full"
                />

                <div
                    v-if="filteredGuilds.length === 0"
                    class="py-6 text-center text-[13px]/5 text-neutral-500 dark:text-neutral-400"
                >
                    No matching servers found.
                </div>

                <ul
                    v-else
                    class="max-h-72 divide-y divide-neutral-100 overflow-y-auto dark:divide-neutral-900"
                >
                    <li v-for="guild in filteredGuilds" :key="guild.id">
                        <button
                            type="button"
                            class="flex w-full cursor-pointer items-center justify-between gap-3 py-2.5 text-left transition-colors duration-150 hover:bg-neutral-50 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 dark:hover:bg-neutral-900/60 dark:focus-visible:outline-white"
                            @click="handlePick(guild)"
                        >
                            <div class="flex min-w-0 items-center gap-3">
                                <UAvatar :src="guild.icon_url" :alt="guild.name" size="sm" />
                                <div class="min-w-0">
                                    <p
                                        class="truncate text-[13px]/5 font-medium text-neutral-950 dark:text-white"
                                    >
                                        {{ guild.name }}
                                    </p>
                                    <p
                                        class="flex items-center gap-x-2 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                                    >
                                        <code class="font-id">{{ guild.id }}</code>
                                        <span aria-hidden="true">·</span>
                                        <span>{{ formatRoleLabel(guild.permission_role) }}</span>
                                    </p>
                                </div>
                            </div>

                            <UIcon
                                v-if="props.selectedGuildId === guild.id"
                                name="i-ph-check"
                                class="size-4 shrink-0 text-neutral-950 dark:text-white"
                            />
                        </button>
                    </li>
                </ul>
            </div>
        </template>
    </UModal>
</template>
