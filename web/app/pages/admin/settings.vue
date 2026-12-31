<script setup lang="ts">
definePageMeta({
    auth: "user",
});

useHead({
    title: "Settings - voicett",
});

const route = useRoute();

const requestedFlagKey = computed<string>(() => {
    const raw = route.query.flag;
    const val = Array.isArray(raw) ? raw[0] : raw;
    return typeof val === "string" ? val : "";
});

const {
    activeTab,
    settingsTabs,
    isAnyLoading,
    lastUpdated,
    refreshActiveTab,
    presence,
    official,
    flags,
    security,
} = await useAdminSettings();
</script>

<template>
    <AdminPanel
        id="settings"
        title="Settings"
        :loading="isAnyLoading"
        :last-updated="lastUpdated"
        :flush="true"
        @refresh="refreshActiveTab(true)"
    >
        <AdminTabbedCard
            v-model="activeTab"
            :tabs="settingsTabs"
            label="Settings sections"
            id-prefix="settings"
            :flush="true"
            body-class="p-0"
            min-height-class="min-h-0"
        >
            <AdminSettingsBotPresenceCard
                v-if="activeTab === 'presence'"
                :data="presence.data.value"
                :loading="presence.loading.value"
                :saving="presence.saving.value"
                :resetting="presence.resetting.value"
                :sync-version="presence.syncVersion.value"
                :error-message="presence.errorMessage.value"
                :warning-message="presence.warningMessage.value"
                :success-message="presence.successMessage.value"
                @save="presence.handleSave"
                @reset="presence.handleReset"
            />

            <AdminSettingsOfficialServerCard
                v-else-if="activeTab === 'official'"
                :data="official.data.value"
                :loading="official.loading.value"
                :inspecting="official.inspecting.value"
                :saving="official.saving.value"
                :resetting="official.resetting.value"
                :testing="official.testing.value"
                :sync-version="official.syncVersion.value"
                :error-message="official.errorMessage.value"
                :success-message="official.successMessage.value"
                @inspect-guild="official.handleInspectGuild"
                @save="official.handleSave"
                @reset="official.handleReset"
                @test-review="official.handleTestReview"
            />

            <AdminSettingsFeatureFlagsCard
                v-else-if="activeTab === 'flags'"
                :data="flags.data.value"
                :loading="flags.loading.value"
                :saving-key="flags.savingKey.value"
                :resetting-key="flags.resettingKey.value"
                :sync-version="flags.syncVersion.value"
                :initial-flag-key="requestedFlagKey"
                :error-message="flags.errorMessage.value"
                :success-message="flags.successMessage.value"
                @save="flags.handleSave"
                @reset="flags.handleReset"
            />

            <AdminSettingsSecurityAlertsCard
                v-else
                :data="security.data.value"
                :loading="security.loading.value"
                :saving="security.saving.value"
                :removing="security.removing.value"
                :testing="security.testing.value"
                :sync-version="security.syncVersion.value"
                :error-message="security.errorMessage.value"
                :success-message="security.successMessage.value"
                @save="security.handleSave"
                @remove-webhook="security.handleRemoveWebhook"
                @test-webhook="security.handleTestWebhook"
            />
        </AdminTabbedCard>
    </AdminPanel>
</template>
