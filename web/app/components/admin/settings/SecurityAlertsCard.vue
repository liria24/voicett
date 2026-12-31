<script setup lang="ts">
import type { SegmentedOption } from "~~/shared/types/dashboard";
import type {
    AdminSecurityAlertConfigResponse,
    SecurityIncidentSeverity,
} from "~~/shared/types/security";
import { formatDateTime, formatRelativeTime, formatUsd } from "~~/shared/utils/format";

import { formatSecurityEventSeverity } from "~/utils/security-styles";

const DISCORD_WEBHOOK_RE =
    /^https:\/\/(?:(?:canary|ptb)\.)?discord(?:app)?\.com\/api\/webhooks\/(\d{17,22})\/[A-Za-z0-9_-]{20,128}(?:\?thread_id=(\d{17,22}))?$/;

const SEVERITY_OPTIONS: readonly SegmentedOption<SecurityIncidentSeverity>[] = [
    { value: "low", label: "Low", dotClass: "bg-neutral-500 dark:bg-neutral-400" },
    { value: "medium", label: "Medium", dotClass: "bg-amber-500" },
    { value: "high", label: "High", dotClass: "bg-rose-500" },
    { value: "critical", label: "Critical", dotClass: "bg-rose-600" },
];

const props = withDefaults(
    defineProps<{
        data: AdminSecurityAlertConfigResponse | null;
        loading: boolean;
        saving: boolean;
        removing: boolean;
        testing: boolean;
        syncVersion?: number;
        errorMessage?: string | null;
        successMessage?: string | null;
    }>(),
    {
        syncVersion: 0,
        errorMessage: null,
        successMessage: null,
    },
);

const emit = defineEmits<{
    save: [payload: { webhook_url?: string; alert_min_severity?: SecurityIncidentSeverity }];
    removeWebhook: [];
    testWebhook: [];
}>();

const { timeZone } = useAdminTimeZone();
const snapshotNowMs = computed<number | undefined>(() => {
    const raw = props.data?.timestamp;
    if (!raw) {
        return undefined;
    }
    const parsed = Date.parse(raw);
    return Number.isFinite(parsed) ? parsed : undefined;
});

const webhookInput = ref("");
const showWebhook = ref(false);
const editingWebhook = ref(false);
const confirmRemove = ref(false);
const severityDraft = ref<SecurityIncidentSeverity>("medium");
const hydrated = ref(false);

function hydrateFromServer(source: AdminSecurityAlertConfigResponse | null): void {
    if (!source) {
        return;
    }
    severityDraft.value = source.alert_min_severity;
    editingWebhook.value = false;
    confirmRemove.value = false;
    webhookInput.value = "";
    showWebhook.value = false;
    hydrated.value = true;
}

const isSeverityDirty = computed(
    () =>
        hydrated.value &&
        props.data !== null &&
        severityDraft.value !== props.data.alert_min_severity,
);

watch(
    [() => props.data, () => props.syncVersion],
    ([next, nextSync], [, prevSync]) => {
        if (!next) {
            return;
        }
        if (
            nextSync !== prevSync ||
            !hydrated.value ||
            (!isSeverityDirty.value && !editingWebhook.value)
        ) {
            hydrateFromServer(next);
        }
    },
    { immediate: true },
);

const parsedWebhookPreview = computed<{
    host: string;
    webhookId: string;
    threadId: string | null;
} | null>(() => {
    const trimmed = webhookInput.value.trim();
    if (!trimmed) {
        return null;
    }
    const match = DISCORD_WEBHOOK_RE.exec(trimmed);
    if (!match) {
        return null;
    }
    try {
        const parsed = new URL(trimmed);
        return {
            host: parsed.hostname,
            webhookId: match[1]!,
            threadId: match[2] ?? null,
        };
    } catch {
        return null;
    }
});

const webhookInputInvalid = computed(
    () => webhookInput.value.trim().length > 0 && parsedWebhookPreview.value === null,
);

const isBusy = computed(() => props.saving || props.removing || props.testing);
const isConfigured = computed(() => Boolean(props.data?.webhook_configured));
const showWebhookForm = computed(() => !isConfigured.value || editingWebhook.value);

const canSaveWebhook = computed(() => !isBusy.value && parsedWebhookPreview.value !== null);
const canSaveSeverity = computed(
    () => !isBusy.value && props.data !== null && isSeverityDirty.value,
);
const canTestWebhook = computed(() => !isBusy.value && isConfigured.value && !editingWebhook.value);

const sourceBadgeLabel = computed(() => {
    const src = props.data?.webhook_source;
    if (src === "d1") {
        return "Dynamic · D1";
    }
    if (src === "env") {
        return "Env fallback";
    }
    return "Not configured";
});

const webhookStatusMeta = computed<{ label: string; dotClass: string }>(() => {
    const src = props.data?.webhook_source;
    if (src === "d1") {
        return { label: "Configured (D1)", dotClass: "bg-emerald-500" };
    }
    if (src === "env") {
        return { label: "Active (env fallback)", dotClass: "bg-amber-500" };
    }
    return { label: "Not configured", dotClass: "bg-neutral-400 dark:bg-neutral-600" };
});

function handleSaveWebhook(): void {
    if (!canSaveWebhook.value) {
        return;
    }
    emit("save", { webhook_url: webhookInput.value.trim() });
}

function handleSaveSeverity(): void {
    if (!canSaveSeverity.value) {
        return;
    }
    emit("save", { alert_min_severity: severityDraft.value });
}

function handleCancelWebhookEdit(): void {
    editingWebhook.value = false;
    webhookInput.value = "";
    showWebhook.value = false;
}

function handleDiscardSeverity(): void {
    if (props.data) {
        severityDraft.value = props.data.alert_min_severity;
    }
}
</script>

<template>
    <div class="flex flex-1 flex-col">
        <div class="max-w-3xl space-y-6 p-5 sm:p-6">
            <UAlert
                v-if="props.errorMessage"
                color="error"
                variant="subtle"
                icon="i-ph-warning-circle"
                :description="props.errorMessage"
            />
            <UAlert
                v-else-if="props.successMessage"
                color="success"
                variant="subtle"
                icon="i-ph-check-circle"
                :description="props.successMessage"
            />

            <div v-if="props.loading && !props.data" class="space-y-4" aria-hidden="true">
                <USkeleton class="h-14 w-full rounded-lg" />
                <USkeleton class="h-10 w-72 rounded-lg" />
                <USkeleton class="h-24 w-full rounded-lg" />
            </div>

            <template v-else-if="props.data">
                <!-- 1. Dynamic Discord Webhook Destination -->
                <section class="space-y-4">
                    <div class="flex flex-wrap items-baseline justify-between gap-2">
                        <div>
                            <h2
                                class="text-[15px]/6 font-semibold text-neutral-950 dark:text-white"
                            >
                                Discord webhook
                            </h2>
                            <p class="mt-0.5 text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                                Security incidents above the severity threshold are delivered to
                                this webhook. Tokens are encrypted at rest and never returned to the
                                browser.
                            </p>
                        </div>
                        <span
                            class="inline-flex items-center gap-1.5 text-[12px]/4 font-medium text-neutral-700 dark:text-neutral-300"
                        >
                            <span
                                class="size-1.5 shrink-0 rounded-full"
                                :class="webhookStatusMeta.dotClass"
                                aria-hidden="true"
                            />
                            <span>{{ sourceBadgeLabel }}</span>
                        </span>
                    </div>

                    <div
                        v-if="!showWebhookForm"
                        class="space-y-3 rounded-lg border border-neutral-200 bg-neutral-50/70 p-3.5 dark:border-neutral-800 dark:bg-neutral-900/50"
                    >
                        <div class="min-w-0">
                            <p
                                class="font-id break-all text-[13px]/5 text-neutral-900 dark:text-neutral-100"
                            >
                                {{ props.data.masked_url || "Webhook configured" }}
                            </p>
                            <div
                                class="mt-2 flex flex-wrap items-center gap-x-3 gap-y-1 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                            >
                                <span v-if="props.data.webhook_host">
                                    Host:
                                    <code class="font-id text-neutral-700 dark:text-neutral-300">
                                        {{ props.data.webhook_host }}
                                    </code>
                                </span>
                                <span v-if="props.data.webhook_id">
                                    ID:
                                    <code class="font-id text-neutral-700 dark:text-neutral-300">
                                        {{ props.data.webhook_id }}
                                    </code>
                                </span>
                                <span v-if="props.data.webhook_thread_id">
                                    Thread:
                                    <code class="font-id text-neutral-700 dark:text-neutral-300">
                                        {{ props.data.webhook_thread_id }}
                                    </code>
                                </span>
                            </div>
                        </div>

                        <div class="flex flex-wrap items-center gap-2 pt-1">
                            <UButton
                                type="button"
                                color="neutral"
                                variant="outline"
                                size="sm"
                                icon="i-ph-pencil-simple"
                                :disabled="isBusy"
                                @click="
                                    editingWebhook = true;
                                    confirmRemove = false;
                                "
                            >
                                Replace webhook
                            </UButton>

                            <UButton
                                type="button"
                                color="neutral"
                                variant="outline"
                                size="sm"
                                icon="i-ph-paper-plane-tilt"
                                :loading="props.testing"
                                :disabled="!canTestWebhook"
                                @click="emit('testWebhook')"
                            >
                                Send test alert
                            </UButton>

                            <template v-if="confirmRemove">
                                <UButton
                                    type="button"
                                    color="error"
                                    variant="solid"
                                    size="sm"
                                    :loading="props.removing"
                                    :disabled="props.saving || props.testing"
                                    @click="emit('removeWebhook')"
                                >
                                    Confirm remove
                                </UButton>
                                <UButton
                                    type="button"
                                    color="neutral"
                                    variant="ghost"
                                    size="sm"
                                    :disabled="isBusy"
                                    @click="confirmRemove = false"
                                >
                                    Keep
                                </UButton>
                            </template>
                            <UButton
                                v-else
                                type="button"
                                color="neutral"
                                variant="ghost"
                                size="sm"
                                icon="i-ph-trash"
                                :disabled="isBusy"
                                @click="confirmRemove = true"
                            >
                                Remove webhook
                            </UButton>
                        </div>
                    </div>

                    <form v-else class="space-y-3" @submit.prevent="handleSaveWebhook">
                        <div>
                            <label
                                for="security-webhook-url"
                                class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                            >
                                {{
                                    isConfigured ? "New Discord webhook URL" : "Discord webhook URL"
                                }}
                            </label>
                            <div class="flex items-center gap-2">
                                <UInput
                                    id="security-webhook-url"
                                    v-model="webhookInput"
                                    :type="showWebhook ? 'text' : 'password'"
                                    autocomplete="off"
                                    spellcheck="false"
                                    placeholder="https://discord.com/api/webhooks/123456789012345678/..."
                                    size="sm"
                                    :disabled="isBusy"
                                    :aria-invalid="webhookInputInvalid ? 'true' : undefined"
                                    class="font-id min-w-0 flex-1"
                                />
                                <UButton
                                    type="button"
                                    color="neutral"
                                    variant="outline"
                                    size="sm"
                                    square
                                    :icon="showWebhook ? 'i-ph-eye-slash' : 'i-ph-eye'"
                                    :aria-label="
                                        showWebhook ? 'Hide webhook URL' : 'Show webhook URL'
                                    "
                                    :disabled="isBusy"
                                    @click="showWebhook = !showWebhook"
                                />
                            </div>

                            <p
                                v-if="webhookInputInvalid"
                                role="alert"
                                class="mt-1.5 text-[12px]/4 text-rose-600 dark:text-rose-400"
                            >
                                Must match
                                <code class="font-id">
                                    https://discord.com/api/webhooks/&lt;id&gt;/&lt;token&gt;
                                </code>
                                (optional <code class="font-id">?thread_id=&lt;id&gt;</code>).
                            </p>
                            <p
                                v-else-if="parsedWebhookPreview"
                                class="mt-1.5 flex flex-wrap items-center gap-x-3 text-[12px]/4 text-emerald-700 dark:text-emerald-400"
                            >
                                <span>Valid Discord webhook</span>
                                <span class="font-id text-neutral-600 dark:text-neutral-300">
                                    {{ parsedWebhookPreview.host }} · #{{
                                        parsedWebhookPreview.webhookId
                                    }}
                                    <template v-if="parsedWebhookPreview.threadId">
                                        · thread {{ parsedWebhookPreview.threadId }}
                                    </template>
                                </span>
                            </p>
                            <p
                                v-else
                                class="mt-1.5 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                            >
                                Accepts <code class="font-id">discord.com</code>,
                                <code class="font-id">canary.discord.com</code>, or
                                <code class="font-id">ptb.discord.com</code> webhook URLs.
                            </p>
                        </div>

                        <div class="flex items-center gap-2">
                            <UButton
                                type="submit"
                                color="primary"
                                variant="solid"
                                size="sm"
                                :loading="props.saving"
                                :disabled="!canSaveWebhook"
                            >
                                Save webhook
                            </UButton>
                            <UButton
                                v-if="isConfigured"
                                type="button"
                                color="neutral"
                                variant="ghost"
                                size="sm"
                                :disabled="isBusy"
                                @click="handleCancelWebhookEdit"
                            >
                                Cancel
                            </UButton>
                        </div>
                    </form>
                </section>

                <!-- 2. Dynamic Notification Policy -->
                <section class="space-y-4 border-t border-neutral-200 pt-6 dark:border-neutral-800">
                    <div class="flex flex-wrap items-baseline justify-between gap-2">
                        <div>
                            <h2
                                class="text-[15px]/6 font-semibold text-neutral-950 dark:text-white"
                            >
                                Alert policy
                            </h2>
                            <p class="mt-0.5 text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                                Choose the minimum severity that triggers Discord notifications.
                            </p>
                        </div>
                        <span class="text-micro text-neutral-500 dark:text-neutral-400">
                            {{
                                props.data.alert_min_severity_source === "d1"
                                    ? "Custom · D1"
                                    : props.data.alert_min_severity_source === "env"
                                      ? "Env default"
                                      : "Built-in default"
                            }}
                        </span>
                    </div>

                    <div class="flex flex-wrap items-center justify-between gap-3">
                        <ResponsiveSegmentedControl
                            v-model="severityDraft"
                            :options="SEVERITY_OPTIONS"
                            label="Minimum alert severity"
                            breakpoint="sm"
                            select-class="w-full sm:w-48"
                            :disabled="isBusy"
                        />

                        <div v-if="isSeverityDirty" class="flex items-center gap-2">
                            <UButton
                                type="button"
                                color="neutral"
                                variant="ghost"
                                size="sm"
                                :disabled="isBusy"
                                @click="handleDiscardSeverity"
                            >
                                Discard
                            </UButton>
                            <UButton
                                type="button"
                                color="primary"
                                variant="solid"
                                size="sm"
                                :loading="props.saving"
                                :disabled="!canSaveSeverity"
                                @click="handleSaveSeverity"
                            >
                                Save policy
                            </UButton>
                        </div>
                    </div>

                    <dl
                        class="divide-y divide-neutral-100 rounded-lg border border-neutral-200 px-3.5 text-[13px]/5 dark:divide-neutral-900 dark:border-neutral-800"
                    >
                        <div class="flex flex-wrap items-center justify-between gap-2 py-2.5">
                            <dt class="text-neutral-500 dark:text-neutral-400">Delivery trigger</dt>
                            <dd class="font-medium text-neutral-900 dark:text-neutral-100">
                                Initial detection &amp; severity escalation
                            </dd>
                        </div>
                        <div class="flex flex-wrap items-center justify-between gap-2 py-2.5">
                            <dt class="text-neutral-500 dark:text-neutral-400">Repeat reminders</dt>
                            <dd class="text-neutral-700 dark:text-neutral-300">
                                Disabled (incidents stay open in queue without re-pinging)
                            </dd>
                        </div>
                        <div class="flex flex-wrap items-center justify-between gap-2 py-2.5">
                            <dt class="text-neutral-500 dark:text-neutral-400">Auto-recovery</dt>
                            <dd class="text-neutral-700 dark:text-neutral-300">
                                Sends resolved alert if previously notified
                            </dd>
                        </div>
                    </dl>
                </section>

                <!-- 3. Integrated Delivery Status -->
                <section class="space-y-3 border-t border-neutral-200 pt-6 dark:border-neutral-800">
                    <div class="flex flex-wrap items-baseline justify-between gap-2">
                        <h2 class="text-micro text-neutral-500 dark:text-neutral-400">
                            Delivery status
                        </h2>
                        <span
                            v-if="props.data.updated_at"
                            class="font-mono text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            Saved {{ formatDateTime(props.data.updated_at, timeZone) }}
                        </span>
                    </div>

                    <dl
                        class="divide-y divide-neutral-100 rounded-lg border border-neutral-200 px-3.5 text-[13px]/5 dark:divide-neutral-900 dark:border-neutral-800"
                    >
                        <div class="flex items-center justify-between gap-3 py-2.5">
                            <dt class="text-neutral-500 dark:text-neutral-400">Webhook</dt>
                            <dd
                                class="inline-flex items-center gap-1.5 font-medium text-neutral-950 dark:text-white"
                            >
                                <span
                                    class="size-1.5 shrink-0 rounded-full"
                                    :class="webhookStatusMeta.dotClass"
                                    aria-hidden="true"
                                />
                                <span>{{ webhookStatusMeta.label }}</span>
                            </dd>
                        </div>

                        <div class="flex items-center justify-between gap-3 py-2.5">
                            <dt class="text-neutral-500 dark:text-neutral-400">Min severity</dt>
                            <dd class="font-medium text-neutral-950 dark:text-white">
                                {{ formatSecurityEventSeverity(props.data.alert_min_severity) }}+
                            </dd>
                        </div>

                        <div class="flex items-center justify-between gap-3 py-2.5">
                            <dt class="text-neutral-500 dark:text-neutral-400">Origin baseline</dt>
                            <dd
                                class="inline-flex items-center gap-1.5 font-medium text-neutral-950 dark:text-white"
                            >
                                <span
                                    class="size-1.5 shrink-0 rounded-full"
                                    :class="
                                        props.data.monitor.baseline_initialized
                                            ? 'bg-emerald-500'
                                            : 'bg-amber-500'
                                    "
                                    aria-hidden="true"
                                />
                                <span>
                                    {{
                                        props.data.monitor.baseline_initialized
                                            ? "Initialized"
                                            : "Learning"
                                    }}
                                </span>
                            </dd>
                        </div>

                        <div class="flex items-center justify-between gap-3 py-2.5">
                            <dt class="text-neutral-500 dark:text-neutral-400">Last test</dt>
                            <dd
                                class="font-mono tabular-nums text-neutral-700 dark:text-neutral-300"
                                :title="
                                    props.data.last_test_at
                                        ? formatDateTime(props.data.last_test_at, timeZone)
                                        : undefined
                                "
                            >
                                {{
                                    props.data.last_test_at
                                        ? formatRelativeTime(props.data.last_test_at, snapshotNowMs)
                                        : "Never"
                                }}
                            </dd>
                        </div>
                    </dl>
                </section>

                <!-- 4. Env-only Monitor Guardrails -->
                <section class="space-y-3 border-t border-neutral-200 pt-6 dark:border-neutral-800">
                    <div class="flex flex-wrap items-baseline justify-between gap-2">
                        <div>
                            <h2
                                class="text-[15px]/6 font-semibold text-neutral-950 dark:text-white"
                            >
                                Monitor guardrails
                            </h2>
                            <p class="mt-0.5 text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                                Environment-level safety thresholds evaluated during scheduled
                                security sweeps.
                            </p>
                        </div>
                        <span class="text-micro text-neutral-500 dark:text-neutral-400">
                            Read-only env
                        </span>
                    </div>

                    <dl
                        class="divide-y divide-neutral-100 rounded-lg border border-neutral-200 px-3.5 text-[13px]/5 dark:divide-neutral-900 dark:border-neutral-800"
                    >
                        <div class="flex flex-wrap items-center justify-between gap-2 py-2.5">
                            <dt class="text-neutral-500 dark:text-neutral-400">
                                Allowed owner countries
                            </dt>
                            <dd class="font-id text-neutral-900 dark:text-neutral-100">
                                {{
                                    props.data.monitor.allowed_countries.length > 0
                                        ? props.data.monitor.allowed_countries.join(", ")
                                        : "Any (baseline learning)"
                                }}
                            </dd>
                        </div>
                        <div class="flex flex-wrap items-center justify-between gap-2 py-2.5">
                            <dt class="text-neutral-500 dark:text-neutral-400">
                                Railway monthly spend cap
                            </dt>
                            <dd
                                class="font-mono tabular-nums text-neutral-900 dark:text-neutral-100"
                            >
                                {{ formatUsd(props.data.monitor.railway_monthly_usd_threshold) }} /
                                mo
                            </dd>
                        </div>
                        <div class="flex flex-wrap items-center justify-between gap-2 py-2.5">
                            <dt class="text-neutral-500 dark:text-neutral-400">
                                Railway memory pressure
                            </dt>
                            <dd
                                class="font-mono tabular-nums text-neutral-900 dark:text-neutral-100"
                            >
                                {{ props.data.railway_memory_pressure_mib }} MiB
                            </dd>
                        </div>
                    </dl>
                </section>

                <!-- Footer Links -->
                <div
                    class="flex flex-wrap items-center justify-between gap-3 border-t border-neutral-200 pt-4 dark:border-neutral-800"
                >
                    <UButton
                        type="button"
                        color="neutral"
                        variant="outline"
                        size="sm"
                        icon="i-ph-paper-plane-tilt"
                        :loading="props.testing"
                        :disabled="!canTestWebhook"
                        @click="emit('testWebhook')"
                    >
                        Send test alert
                    </UButton>
                    <UButton
                        to="/admin/security"
                        color="neutral"
                        variant="ghost"
                        size="sm"
                        trailing-icon="i-ph-arrow-right"
                    >
                        Open Security Console
                    </UButton>
                </div>
            </template>
        </div>
    </div>
</template>
