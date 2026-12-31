<script setup lang="ts">
import { t } from "vite-hub/i18n";
import type {
    LiveBinding,
    LiveConsentAcceptResponse,
    LiveDictEntry,
    LiveLocale,
    LiveMeResponse,
    LiveProvider,
    LiveSession,
    LiveWorkspace,
    LiveWorkspaceStatus,
} from "~~/shared/types/live";

definePageMeta({
    auth: false,
});

const route = useRoute();
const { locale } = useLocale();
const { client, loggedIn, ready, refresh, signOut, user } = useUserSession();

if (import.meta.server) {
    const cacheControl = useResponseHeader("Cache-Control");
    const referrerPolicy = useResponseHeader("Referrer-Policy");
    const robots = useResponseHeader("X-Robots-Tag");
    const vary = useResponseHeader("Vary");
    cacheControl.value = "private, no-store";
    referrerPolicy.value = "no-referrer";
    robots.value = "noindex, nofollow";
    vary.value = "Accept-Language, Cookie";

    const existing = await refresh();
    if (!existing?.user) {
        await navigateTo("/live/login", { replace: true });
    }
}

useHead({
    title: () => t`配信コメント読み上げ - voicett`,
    htmlAttrs: {
        lang: () => locale.value,
    },
    meta: [
        { name: "robots", content: "noindex, nofollow" },
        { name: "referrer", content: "no-referrer" },
    ],
});

const loading = ref(true);
const inFlightCount = ref(0);
const busy = computed(() => inFlightCount.value > 0);
const notice = ref<string | null>(null);
const errorMessage = ref<string | null>(null);
const confirmDeleteWorkspace = ref(false);
const consentBusy = ref(false);
const consentError = ref<string | null>(null);

const profile = ref<LiveMeResponse | null>(null);
const workspaces = ref<LiveWorkspace[]>([]);
const activeWorkspaceId = ref<string>("");

const sessions = ref<LiveSession[]>([]);
const bindings = ref<LiveBinding[]>([]);
const dictEntries = ref<LiveDictEntry[]>([]);
const liveStatus = ref<LiveWorkspaceStatus | null>(null);

const bindingResetCounter = ref(0);
const dictResetCounter = ref(0);

// Security invariant: plaintext OBS tokens live ONLY in transient in-memory Vue refs
// and are NEVER written to localStorage, sessionStorage, cookies, or query parameters.
const transientObsTokens = ref<Record<string, string>>({});

// Monotonic sequence number guarding loadWorkspaceDetails against stale out-of-order responses (M-2).
let detailsSeq = 0;

const activeWorkspace = computed(
    () => workspaces.value.find((w) => w.workspace_id === activeWorkspaceId.value) ?? null,
);
const requiresLegalReconsent = computed(
    () => !loading.value && profile.value?.legal_consent.requires_reconsent === true,
);

const queryLinkError = computed<string | null>(() => {
    const raw = route.query.error;
    const code = typeof raw === "string" ? raw.trim().toLowerCase() : "";
    if (!code) {
        return null;
    }
    if (code === "access_denied") {
        return t`外部アカウントの連携がキャンセルされました。`;
    }
    return t`外部アカウントの連携を完了できませんでした。時間をおいてもう一度お試しください。`;
});

function setNotice(msg: string): void {
    notice.value = msg;
    errorMessage.value = null;
}

function setError(msg: string): void {
    errorMessage.value = msg;
    notice.value = null;
}

function extractHttpStatus(err: unknown): number | null {
    if (!err || typeof err !== "object") {
        return null;
    }
    const rec = err as Record<string, unknown>;
    if (typeof rec.statusCode === "number") {
        return rec.statusCode;
    }
    if (typeof rec.status === "number") {
        return rec.status;
    }
    const response = rec.response;
    if (response && typeof response === "object") {
        const status = (response as Record<string, unknown>).status;
        if (typeof status === "number") {
            return status;
        }
    }
    return null;
}

function extractErrorCode(err: unknown): string {
    if (!err || typeof err !== "object") {
        return "";
    }
    const rec = err as Record<string, unknown>;
    const data = rec.data;
    if (data && typeof data === "object") {
        const nested = data as Record<string, unknown>;
        if (typeof nested.error === "string") {
            return nested.error;
        }
        const nestedData = nested.data;
        if (nestedData && typeof nestedData === "object") {
            const innerErr = (nestedData as Record<string, unknown>).error;
            if (typeof innerErr === "string") {
                return innerErr;
            }
        }
    }
    return "";
}

async function handleLiveApiError(err: unknown, fallbackMessage: string): Promise<void> {
    const status = extractHttpStatus(err);
    if (status === 401) {
        transientObsTokens.value = {};
        setError(t`セッションの有効期限が切れました。再度ログインしてください。`);
        await navigateTo("/live/login?error=session_expired", { replace: true });
        return;
    }
    const errorCode = extractErrorCode(err);
    if (status === 403 && errorCode === "account_suspended") {
        transientObsTokens.value = {};
        setError(
            t`このアカウントまたは対象チャンネルは現在ご利用が制限されています。お心当たりがない場合はサポートまでお問い合わせください。`,
        );
        return;
    }
    if (status === 403 && errorCode === "legal_reconsent_required") {
        consentError.value = null;
        try {
            profile.value = await $fetch<LiveMeResponse>("/api/live/me");
        } catch {
            // Fall through to generic notice if /api/live/me refresh also fails.
        }
        setError(
            t`利用規約・プライバシーポリシーの改定内容をご確認のうえ、同意後に操作してください。`,
        );
        return;
    }
    setError(fallbackMessage);
}

async function runLiveMutation(
    fn: () => Promise<void>,
    fallbackErrorMessage: string,
): Promise<void> {
    if (busy.value) {
        return;
    }
    inFlightCount.value++;
    try {
        await fn();
    } catch (err) {
        await handleLiveApiError(err, fallbackErrorMessage);
    } finally {
        inFlightCount.value = Math.max(0, inFlightCount.value - 1);
    }
}

function clearWorkspaceDetails(): void {
    sessions.value = [];
    bindings.value = [];
    dictEntries.value = [];
    liveStatus.value = null;
}

async function loadWorkspaceDetails(wsId: string): Promise<void> {
    const seq = ++detailsSeq;
    if (!wsId) {
        clearWorkspaceDetails();
        return;
    }
    const [sessRes, bindRes, dictRes, statusRes] = await Promise.all([
        $fetch<{ sessions: LiveSession[] }>(`/api/live/workspaces/${wsId}/sessions`),
        $fetch<{ bindings: LiveBinding[] }>(`/api/live/workspaces/${wsId}/bindings`),
        $fetch<{ entries: LiveDictEntry[] }>(`/api/live/workspaces/${wsId}/dict`),
        $fetch<LiveWorkspaceStatus>(`/api/live/workspaces/${wsId}/status`),
    ]);
    // Discard stale responses if another switch/reload started while awaiting (M-2).
    if (seq !== detailsSeq || activeWorkspaceId.value !== wsId) {
        return;
    }
    sessions.value = sessRes.sessions ?? [];
    bindings.value = bindRes.bindings ?? [];
    dictEntries.value = dictRes.entries ?? [];
    liveStatus.value = statusRes;
}

async function refreshDetailsAfterMutation(wsId: string, successNotice?: string): Promise<void> {
    if (successNotice) {
        setNotice(successNotice);
    }
    try {
        await loadWorkspaceDetails(wsId);
    } catch (err) {
        if (extractHttpStatus(err) === 401) {
            await handleLiveApiError(
                err,
                t`セッションの有効期限が切れました。再度ログインしてください。`,
            );
            return;
        }
        // Mutation already succeeded; warn gently instead of reporting a false mutation failure (M-3).
        errorMessage.value = t`変更は保存されましたが、最新状態の再取得に失敗しました。「状態を再読込」をお試しください。`;
    }
}

async function loadAll(): Promise<void> {
    loading.value = true;
    errorMessage.value = null;
    try {
        const [meRes, wsRes] = await Promise.all([
            $fetch<LiveMeResponse>("/api/live/me"),
            $fetch<{ workspaces: LiveWorkspace[] }>("/api/live/workspaces"),
        ]);
        profile.value = meRes;
        workspaces.value = wsRes.workspaces ?? [];

        const currentExists = workspaces.value.some(
            (w) => w.workspace_id === activeWorkspaceId.value,
        );
        if (!currentExists) {
            activeWorkspaceId.value = workspaces.value[0]?.workspace_id ?? "";
        }
        if (activeWorkspaceId.value) {
            await loadWorkspaceDetails(activeWorkspaceId.value);
        } else {
            clearWorkspaceDetails();
        }
    } catch (err) {
        await handleLiveApiError(
            err,
            t`設定を読み込めませんでした。時間をおいてページを再読み込みしてください。`,
        );
    } finally {
        loading.value = false;
    }
}

watch(
    [ready, loggedIn],
    async ([isReady, isLoggedIn]) => {
        if (!import.meta.client || !isReady) {
            return;
        }
        if (!isLoggedIn) {
            transientObsTokens.value = {};
            await navigateTo("/live/login", { replace: true });
            return;
        }
        await loadAll();
    },
    { immediate: true },
);

onBeforeUnmount(() => {
    transientObsTokens.value = {};
});

async function selectWorkspace(wsId: string): Promise<void> {
    if (wsId === activeWorkspaceId.value) {
        return;
    }
    await runLiveMutation(
        async () => {
            confirmDeleteWorkspace.value = false;
            activeWorkspaceId.value = wsId;
            clearWorkspaceDetails();
            await loadWorkspaceDetails(wsId);
        },
        t`ワークスペースの切り替えに失敗しました。`,
    );
}

async function reloadActiveWorkspace(): Promise<void> {
    const wsId = activeWorkspaceId.value;
    if (!wsId) {
        return;
    }
    await runLiveMutation(
        async () => {
            await loadWorkspaceDetails(wsId);
            setNotice(t`最新の状態を読み込みました。`);
        },
        t`最新状態の読み込みに失敗しました。`,
    );
}

async function createWorkspace(): Promise<void> {
    await runLiveMutation(
        async () => {
            confirmDeleteWorkspace.value = false;
            const created = await $fetch<LiveWorkspace>("/api/live/workspaces", {
                method: "POST",
                body: {},
            });
            workspaces.value = [created, ...workspaces.value];
            activeWorkspaceId.value = created.workspace_id;
            clearWorkspaceDetails();
            await refreshDetailsAfterMutation(
                created.workspace_id,
                t`新しい配信ワークスペースを作成しました。`,
            );
        },
        t`ワークスペースを作成できませんでした。上限数または設定を確認してください。`,
    );
}

async function deleteActiveWorkspace(): Promise<void> {
    const wsId = activeWorkspaceId.value;
    if (!wsId) {
        return;
    }
    await runLiveMutation(
        async () => {
            const deletedSessionIds = new Set(sessions.value.map((s) => s.session_id));
            confirmDeleteWorkspace.value = false;
            await $fetch(`/api/live/workspaces/${wsId}`, { method: "DELETE" });
            // Scope token eviction strictly to sessions belonging to the deleted workspace (M-2).
            if (deletedSessionIds.size > 0) {
                const nextTokens: Record<string, string> = {};
                for (const [sid, tok] of Object.entries(transientObsTokens.value)) {
                    if (!deletedSessionIds.has(sid)) {
                        nextTokens[sid] = tok;
                    }
                }
                transientObsTokens.value = nextTokens;
            }
            workspaces.value = workspaces.value.filter((w) => w.workspace_id !== wsId);
            activeWorkspaceId.value = workspaces.value[0]?.workspace_id ?? "";
            clearWorkspaceDetails();
            await refreshDetailsAfterMutation(
                activeWorkspaceId.value,
                t`ワークスペースを削除しました。`,
            );
        },
        t`ワークスペースを削除できませんでした。`,
    );
}

async function saveVoiceSettings(payload: {
    default_provider: LiveProvider;
    default_voice_id: string;
    default_style_id: number;
    speed_scale: number;
    volume_percent: number;
    max_chars: number;
    locale: LiveLocale;
    policy_json: string;
}): Promise<void> {
    const wsId = activeWorkspaceId.value;
    if (!wsId) {
        return;
    }
    await runLiveMutation(
        async () => {
            const updated = await $fetch<LiveWorkspace>(`/api/live/workspaces/${wsId}`, {
                method: "PATCH",
                body: payload,
            });
            workspaces.value = workspaces.value.map((w) =>
                w.workspace_id === updated.workspace_id ? updated : w,
            );
            setNotice(t`音声・読み上げフィルタ設定を保存しました。`);
        },
        t`音声設定を保存できませんでした。入力範囲をご確認ください。`,
    );
}

async function createObsSession(): Promise<void> {
    const wsId = activeWorkspaceId.value;
    if (!wsId) {
        return;
    }
    await runLiveMutation(
        async () => {
            const created = await $fetch<LiveSession>(`/api/live/workspaces/${wsId}/sessions`, {
                method: "POST",
                body: { caption_enabled: false, credit_badge_enabled: true },
            });
            if (created.obs_token) {
                transientObsTokens.value = {
                    ...transientObsTokens.value,
                    [created.session_id]: created.obs_token,
                };
            }
            await refreshDetailsAfterMutation(
                wsId,
                t`OBS ブラウザソース URL を発行しました。コピーして OBS へ貼り付けてください。`,
            );
        },
        t`OBS URL を発行できませんでした。`,
    );
}

async function rotateObsToken(sessionId: string): Promise<void> {
    const wsId = activeWorkspaceId.value;
    if (!wsId) {
        return;
    }
    await runLiveMutation(
        async () => {
            const rotated = await $fetch<LiveSession>(
                `/api/live/workspaces/${wsId}/sessions/${sessionId}/rotate-token`,
                { method: "POST" },
            );
            if (rotated.obs_token) {
                transientObsTokens.value = {
                    ...transientObsTokens.value,
                    [sessionId]: rotated.obs_token,
                };
            }
            await refreshDetailsAfterMutation(
                wsId,
                t`OBS URL を再発行し、古い URL を無効化しました。`,
            );
        },
        t`OBS URL の再発行に失敗しました。`,
    );
}

async function updateSessionFlag(
    sessionId: string,
    patch: { caption_enabled?: boolean; credit_badge_enabled?: boolean },
): Promise<void> {
    const wsId = activeWorkspaceId.value;
    if (!wsId) {
        return;
    }
    await runLiveMutation(
        async () => {
            await $fetch(`/api/live/workspaces/${wsId}/sessions/${sessionId}`, {
                method: "PATCH",
                body: patch,
            });
            await refreshDetailsAfterMutation(wsId);
        },
        t`OBS 表示設定の更新に失敗しました。`,
    );
}

async function deleteObsSession(sessionId: string): Promise<void> {
    const wsId = activeWorkspaceId.value;
    if (!wsId) {
        return;
    }
    await runLiveMutation(
        async () => {
            await $fetch(`/api/live/workspaces/${wsId}/sessions/${sessionId}`, {
                method: "DELETE",
            });
            const nextTokens = { ...transientObsTokens.value };
            delete nextTokens[sessionId];
            transientObsTokens.value = nextTokens;
            await refreshDetailsAfterMutation(wsId, t`OBS セッションを削除しました。`);
        },
        t`OBS セッションを削除できませんでした。`,
    );
}

async function linkSocialProvider(provider: "twitch" | "google"): Promise<void> {
    if (busy.value) {
        return;
    }
    inFlightCount.value++;
    try {
        const res = await client.linkSocial({
            provider,
            callbackURL: "/live",
            errorCallbackURL: "/live?error=link_failed",
        });
        if (res?.error) {
            setError(t`外部アカウントの連携を開始できませんでした。設定をご確認ください。`);
        }
    } catch {
        setError(t`外部アカウントの連携画面を開けませんでした。`);
    } finally {
        inFlightCount.value--;
    }
}

async function upsertBinding(payload: {
    platform: "twitch" | "youtube";
    external_id: string;
    role: "source";
    enabled: boolean;
    config_json?: string;
}): Promise<void> {
    const wsId = activeWorkspaceId.value;
    if (!wsId) {
        return;
    }
    await runLiveMutation(
        async () => {
            await $fetch(`/api/live/workspaces/${wsId}/bindings`, {
                method: "PUT",
                body: payload,
            });
            bindingResetCounter.value++;
            await refreshDetailsAfterMutation(wsId, t`配信チャット連携を保存しました。`);
        },
        t`配信チャット連携を保存できませんでした。対象アカウントが連携済みか確認してください。`,
    );
}

async function removeBinding(bindingId: number): Promise<void> {
    const wsId = activeWorkspaceId.value;
    if (!wsId) {
        return;
    }
    await runLiveMutation(
        async () => {
            await $fetch(`/api/live/workspaces/${wsId}/bindings/${bindingId}`, {
                method: "DELETE",
            });
            await refreshDetailsAfterMutation(wsId, t`配信チャット連携を解除しました。`);
        },
        t`配信チャット連携の解除に失敗しました。`,
    );
}

async function addDictEntry(payload: {
    pattern: string;
    replacement: string;
    is_regex: boolean;
    priority: number;
}): Promise<void> {
    const wsId = activeWorkspaceId.value;
    if (!wsId) {
        return;
    }
    await runLiveMutation(
        async () => {
            await $fetch(`/api/live/workspaces/${wsId}/dict`, {
                method: "PUT",
                body: payload,
            });
            dictResetCounter.value++;
            await refreshDetailsAfterMutation(wsId, t`読み上げ辞書へ登録しました。`);
        },
        t`辞書項目を登録できませんでした。パターンの書式を確認してください。`,
    );
}

async function removeDictEntry(entryId: number): Promise<void> {
    const wsId = activeWorkspaceId.value;
    if (!wsId) {
        return;
    }
    await runLiveMutation(
        async () => {
            await $fetch(`/api/live/workspaces/${wsId}/dict/${entryId}`, {
                method: "DELETE",
            });
            await refreshDetailsAfterMutation(wsId, t`辞書項目を削除しました。`);
        },
        t`辞書項目を削除できませんでした。`,
    );
}

async function acceptLegalConsent(version: string): Promise<void> {
    if (consentBusy.value) {
        return;
    }
    consentBusy.value = true;
    consentError.value = null;
    try {
        const res = await $fetch<LiveConsentAcceptResponse>("/api/live/consent", {
            method: "POST",
            body: { version },
        });
        if (profile.value) {
            profile.value = {
                ...profile.value,
                legal_consent: res.legal_consent,
            };
        }
        setNotice(t`改定後の利用規約・プライバシーポリシーへの同意を記録しました。`);
    } catch (err) {
        const status = extractHttpStatus(err);
        if (status === 401) {
            await handleLiveApiError(
                err,
                t`セッションの有効期限が切れました。再度ログインしてください。`,
            );
            return;
        }
        if (status === 409 && extractErrorCode(err) === "consent_version_mismatch") {
            consentError.value = t`より新しい改定が公開されました。ページを再読み込みしてご確認ください。`;
            return;
        }
        consentError.value = t`同意の記録に失敗しました。時間をおいてもう一度お試しください。`;
    } finally {
        consentBusy.value = false;
    }
}

async function handleSignOut(): Promise<void> {
    if (consentBusy.value) {
        return;
    }
    consentBusy.value = true;
    transientObsTokens.value = {};
    try {
        await signOut({ redirectTo: "/live/login" });
    } catch {
        setError(t`ログアウト処理に失敗しました。ページを再読み込みしてください。`);
    } finally {
        consentBusy.value = false;
    }
}
</script>

<template>
    <div class="voicett-public min-h-dvh px-4 py-6 sm:px-8 sm:py-8">
        <div
            class="mx-auto flex min-h-[calc(100dvh-3rem)] w-full max-w-220 flex-col sm:min-h-[calc(100dvh-4rem)]"
        >
            <PublicPageHeader active-page="live" />

            <main class="flex-1 py-10 sm:py-12">
                <header class="flex flex-wrap items-end justify-between gap-4">
                    <div>
                        <p class="text-[12px] tracking-[0.04em] text-(--pub-ink-muted)">
                            {{ t`配信者向け設定` }}
                        </p>
                        <h1
                            class="mt-1.5 text-[clamp(1.5rem,3.8vw,2.125rem)] font-medium leading-[1.2] tracking-[-0.04em] text-(--pub-ink)"
                        >
                            {{ t`配信コメント読み上げ管理` }}
                        </h1>
                    </div>
                    <div class="flex flex-wrap items-center gap-3 text-[13px]">
                        <span v-if="user?.name" class="text-(--pub-ink-muted)">
                            {{ user.name }}
                        </span>
                        <button
                            type="button"
                            class="cursor-pointer border border-(--pub-rule) px-3 py-1.5 text-[12px] text-(--pub-ink-muted) transition-colors hover:border-(--pub-rule-strong) hover:text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                            @click="handleSignOut"
                        >
                            {{ t`ログアウト` }}
                        </button>
                    </div>
                </header>

                <div
                    v-if="notice"
                    role="status"
                    class="mt-6 border border-(--pub-ok) px-4 py-2.5 text-[13px] text-(--pub-ink)"
                >
                    {{ notice }}
                </div>
                <div
                    v-if="errorMessage || queryLinkError"
                    role="alert"
                    class="mt-6 border border-(--pub-err) px-4 py-2.5 text-[13px] text-(--pub-err-text)"
                >
                    {{ errorMessage ?? queryLinkError }}
                </div>

                <div v-if="loading" class="mt-10 text-[13px] text-(--pub-ink-muted)">
                    {{ t`設定を読み込み中…` }}
                </div>

                <template v-else>
                    <section class="mt-8 flex flex-wrap items-center justify-between gap-3">
                        <div class="flex flex-wrap items-center gap-2">
                            <label
                                v-if="workspaces.length > 0"
                                class="inline-flex items-center gap-2 text-[13px]"
                            >
                                <span class="text-(--pub-ink-muted)">{{ t`ワークスペース` }}</span>
                                <select
                                    :value="activeWorkspaceId"
                                    :disabled="busy"
                                    class="border border-(--pub-rule) bg-(--pub-canvas) px-3 py-1.5 text-[13px] text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                                    @change="
                                        selectWorkspace(($event.target as HTMLSelectElement).value)
                                    "
                                >
                                    <option
                                        v-for="(ws, index) in workspaces"
                                        :key="ws.workspace_id"
                                        :value="ws.workspace_id"
                                    >
                                        {{ t`配信ワークスペース` }} #{{ index + 1 }}
                                    </option>
                                </select>
                            </label>
                            <button
                                type="button"
                                :disabled="busy || workspaces.length >= 10"
                                class="cursor-pointer border border-(--pub-cta-bg) bg-(--pub-cta-bg) px-3.5 py-1.5 text-[12px] font-medium text-(--pub-cta-ink) transition-colors hover:bg-(--pub-cta-hover) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                                @click="createWorkspace"
                            >
                                {{ t`新規ワークスペースを作成` }}
                            </button>
                        </div>

                        <div v-if="activeWorkspace" class="flex flex-wrap items-center gap-2">
                            <button
                                type="button"
                                :disabled="busy"
                                class="cursor-pointer border border-(--pub-rule) px-3 py-1.5 text-[12px] text-(--pub-ink-muted) hover:border-(--pub-rule-strong) hover:text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                                @click="reloadActiveWorkspace"
                            >
                                {{ t`状態を再読込` }}
                            </button>
                            <template v-if="confirmDeleteWorkspace">
                                <span class="text-[12px] text-(--pub-err-text)">
                                    {{ t`設定・OBS URL・辞書がすべて削除されます。` }}
                                </span>
                                <button
                                    type="button"
                                    :disabled="busy"
                                    class="cursor-pointer border border-(--pub-err) px-3 py-1.5 text-[12px] font-medium text-(--pub-err-text) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                                    @click="deleteActiveWorkspace"
                                >
                                    {{ t`削除を実行` }}
                                </button>
                                <button
                                    type="button"
                                    :disabled="busy"
                                    class="cursor-pointer border border-(--pub-rule) px-3 py-1.5 text-[12px] text-(--pub-ink-muted) hover:text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                                    @click="confirmDeleteWorkspace = false"
                                >
                                    {{ t`キャンセル` }}
                                </button>
                            </template>
                            <button
                                v-else
                                type="button"
                                :disabled="busy"
                                class="cursor-pointer border border-(--pub-rule) px-3 py-1.5 text-[12px] text-(--pub-ink-muted) hover:border-(--pub-err) hover:text-(--pub-err-text) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                                @click="confirmDeleteWorkspace = true"
                            >
                                {{ t`このワークスペースを削除` }}
                            </button>
                        </div>
                    </section>

                    <div
                        v-if="!activeWorkspace"
                        class="mt-8 border border-(--pub-rule) p-6 text-[13px] leading-[1.7] text-(--pub-ink-muted)"
                    >
                        {{
                            t`まずは「新規ワークスペースを作成」を押して、配信用の読み上げ環境を作成してください。`
                        }}
                    </div>

                    <div v-else :key="activeWorkspaceId" class="mt-8 space-y-10">
                        <PublicLiveObsPanel
                            :sessions="sessions"
                            :session-statuses="liveStatus?.sessions ?? []"
                            :transient-tokens="transientObsTokens"
                            :busy="busy"
                            @create="createObsSession"
                            @rotate="rotateObsToken"
                            @toggle-caption="
                                (sid, enabled) =>
                                    updateSessionFlag(sid, { caption_enabled: enabled })
                            "
                            @toggle-credit-badge="
                                (sid, enabled) =>
                                    updateSessionFlag(sid, { credit_badge_enabled: enabled })
                            "
                            @remove="deleteObsSession"
                        />

                        <PublicLiveBindingsPanel
                            :connected-accounts="profile?.connected_accounts ?? []"
                            :providers-enabled="
                                profile?.providers_enabled ?? { twitch: false, google: false }
                            "
                            :bindings="bindings"
                            :sources="liveStatus?.sources ?? []"
                            :busy="busy"
                            :reset-counter="bindingResetCounter"
                            @link-provider="linkSocialProvider"
                            @upsert-binding="upsertBinding"
                            @remove-binding="removeBinding"
                        />

                        <PublicLiveVoiceSettings
                            :workspace="activeWorkspace"
                            :saving="busy"
                            @save="saveVoiceSettings"
                        />

                        <PublicLiveDictPanel
                            :entries="dictEntries"
                            :busy="busy"
                            :reset-counter="dictResetCounter"
                            @add="addDictEntry"
                            @remove="removeDictEntry"
                        />
                    </div>
                </template>
            </main>

            <PublicPageFooter active-page="live" />
        </div>

        <PublicLiveLegalReconsentModal
            :open="requiresLegalReconsent"
            :locale="locale"
            :busy="consentBusy"
            :error-message="consentError"
            @accept="acceptLegalConsent"
            @sign-out="handleSignOut"
        />
    </div>
</template>
