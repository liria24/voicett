<script setup lang="ts">
import { computed, onMounted } from "vue";
import AdminCostPage from "../src/pages/admin/cost.vue";
import AdminIndexPage from "../src/pages/admin/index.vue";
import AdminUsagePage from "../src/pages/admin/usage.vue";
import InviteCallbackPage from "../src/pages/invite/callback.vue";
import LoginPage from "../src/pages/login.vue";
import {
    PREVIEW_GUILDS,
    PREVIEW_INVITE_CANCELLED,
    PREVIEW_INVITE_SUCCESS,
    PREVIEW_OVERVIEW,
    PREVIEW_OWNER,
    PREVIEW_RAILWAY,
    PREVIEW_SERIES_24H,
    PREVIEW_SERIES_7D,
} from "./fixtures";

const params = new URLSearchParams(window.location.search);
const view = computed(() => params.get("view") ?? "admin-overview");
const theme = params.get("theme") ?? "light";

onMounted(() => {
    if (theme === "dark") {
        document.documentElement.classList.add("dark");
        document.documentElement.style.colorScheme = "dark";
    } else {
        document.documentElement.classList.remove("dark");
        document.documentElement.style.colorScheme = "light";
    }
});
</script>

<template>
    <UApp>
        <LoginPage v-if="view === 'login'" :error-message="null" />
        <InviteCallbackPage
            v-else-if="view === 'invite-success'"
            v-bind="PREVIEW_INVITE_SUCCESS"
        />
        <InviteCallbackPage
            v-else-if="view === 'invite-cancelled'"
            v-bind="PREVIEW_INVITE_CANCELLED"
        />
        <AdminUsagePage
            v-else-if="view === 'admin-usage'"
            :owner="PREVIEW_OWNER"
            :initial-overview="PREVIEW_OVERVIEW"
            :initial-series="PREVIEW_SERIES_7D"
            :initial-guilds="PREVIEW_GUILDS"
        />
        <AdminCostPage
            v-else-if="view === 'admin-cost'"
            :owner="PREVIEW_OWNER"
            :initial-railway="PREVIEW_RAILWAY"
            :initial-overview="PREVIEW_OVERVIEW"
            :initial-guilds30d="PREVIEW_GUILDS"
        />
        <AdminIndexPage
            v-else
            :owner="PREVIEW_OWNER"
            :initial-overview="PREVIEW_OVERVIEW"
            :initial-series="PREVIEW_SERIES_24H"
            :initial-railway="PREVIEW_RAILWAY"
        />
    </UApp>
</template>
