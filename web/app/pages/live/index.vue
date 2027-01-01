<script setup lang="ts">
import { t } from "vite-hub/i18n";
import type {
    LiveBinding,
    LiveBootstrapResponse,
    LiveConsentAcceptResponse,
    LiveDictEntry,
    LiveLocale,
    LiveMeResponse,
    LiveProvider,
    LiveSession,
    LiveWorkspace,
    LiveWorkspaceBundle,
    LiveWorkspaceStatus,
} from "~~/shared/types/live";
import { extractOAuthQueryError } from "~~/shared/utils/oauth-query";

definePageMeta({
    auth: false,
});

const route = useRoute();
const { locale } = useLocale();
const { client, loggedIn, ready, refresh, signOut, user } = useUserSession();
const requestFetch = useRequestFetch();

let serverAuthenticated = false;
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
    } else {
        serverAuthenticated = true;
    }
}

useHead({
    title: () => t`ライブコメント読上げ - voicett`,
    htmlAttrs: {
        lang: () => locale.value,
    },
    meta: [
        { name: "robots", content: "noindex, nofollow" },
        { name: "referrer", content: "no-referrer" },
    ],
});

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

interface BootstrapResult {
    ok: boolean;
    data: LiveBootstrapResponse | null;
    status: number | null;
    code: string;
}

const { data: ssrBootstrap } = await useAsyncData<BootstrapResult>("live-bootstrap", async () => {
    if (import.meta.server && !serverAuthenticated) {
        return { ok: false, data: null, status: 401, code: "unauthorized" };
    }
    try {
        const data = await requestFetch<LiveBootstrapResponse>("/api/live/bootstrap");
        return { ok: true, data, status: 200, code: "" };
    } catch (err) {
        return {
            ok: false,
            data: null,
            status: extractHttpStatus(err),
            code: extractErrorCode(err),
        };
    }
});

if (ssrBootstrap.value?.status === 401 && (import.meta.client || serverAuthenticated)) {
    await navigateTo("/live/login?error=session_expired", { replace: true });
}

const initialBootstrap = ssrBootstrap.value?.ok ? ssrBootstrap.value.data : null;

const loading = ref(!initialBootstrap && !ssrBootstrap.value);
const bootstrapLoaded = ref(Boolean(initialBootstrap));
const bootstrapSuspended = ref(
    ssrBootstrap.value?.status === 403 && ssrBootstrap.value?.code === "account_suspended",
);
const inFlightCount = ref(0);
const busy = computed(() => inFlightCount.value > 0);
const notice = ref<string | null>(null);
const errorMessage = ref<string | null>(
    ssrBootstrap.value && !ssrBootstrap.value.ok
        ? ssrBootstrap.value.status === 403 && ssrBootstrap.value.code === "account_suspended"
            ? t`このアカウントまたは対象チャンネルは現在ご利用が制限されています。お心当たりがない場合はサポートまでお問い合わせください。`
            : ssrBootstrap.value.status === 401
              ? null
              : t`設定を読み込めませんでした。時間をおいてページを再読み込みしてください。`
        : null,
);
const confirmDeleteWorkspace = ref(false);
const renameModalOpen = ref(false);
const renameError = ref<string | null>(null);
const onboardingError = ref<string | null>(null);
const consentBusy = ref(false);
const consentError = ref<string | null>(null);

const profile = ref<LiveMeResponse | null>(initialBootstrap?.profile ?? null);
const workspaces = ref<LiveWorkspace[]>(initialBootstrap?.workspaces ?? []);
const activeWorkspaceId = ref<string>(initialBootstrap?.active_workspace_id ?? "");

const sessions = ref<LiveSession[]>(initialBootstrap?.bundle?.sessions ?? []);
const bindings = ref<LiveBinding[]>(initialBootstrap?.bundle?.bindings ?? []);
const dictEntries = ref<LiveDictEntry[]>(initialBootstrap?.bundle?.entries ?? []);
const liveStatus = ref<LiveWorkspaceStatus | null>(initialBootstrap?.bundle?.status ?? null);

const bindingResetCounter = ref(0);
const dictResetCounter = ref(0);

// Security invariant: plaintext OBS tokens live ONLY in transient in-memory Vue refs
// and are NEVER written to localStorage, sessionStorage, cookies, or query parameters.
const transientObsTokens = ref<Record<string, string>>({});

// Monotonic sequence number guarding workspace bundle/detail fetches against stale responses (M-2).
let detailsSeq = 0;

const activeWorkspace = computed(
    () => workspaces.value.find((w) => w.workspace_id === activeWorkspaceId.value) ?? null,
);
const activeWorkspaceIndex = computed(() =>
    workspaces.value.findIndex((w) => w.workspace_id === activeWorkspaceId.value),
);
const linkedTwitch = computed(
    () => profile.value?.connected_accounts.find((acc) => acc.provider === "twitch") ?? null,
);
const requiresLegalReconsent = computed(
    () => !loading.value && profile.value?.legal_consent.requires_reconsent === true,
);
const showOnboardingModal = computed(
    () =>
        !loading.value &&
        bootstrapLoaded.value &&
        !requiresLegalReconsent.value &&
        !errorMessage.value &&
        workspaces.value.length === 0,
);

const displayUserName = computed(() => profile.value?.user.name || user.value?.name || "");

const queryLinkError = computed<string | null>(() => {
    const code = extractOAuthQueryError(route.query.error);
    if (!code) {
        return null;
    }
    if (code === "access_denied") {
        return t`外部アカウントの連携がキャンセルされました。`;
    }
    return t`外部アカウントの連携を完了できませんでした。時間をおいてもう一度お試しください。`;
});

function workspaceDisplayName(ws: LiveWorkspace, index: number): string {
    const trimmed = ws.name?.trim();
    if (trimmed) {
        return trimmed;
    }
    return `${t`配信ワークスペース`} #${index + 1}`;
}

const activeWorkspaceLabel = computed(() => {
    if (!activeWorkspace.value) {
        return "";
    }
    return workspaceDisplayName(activeWorkspace.value, Math.max(0, activeWorkspaceIndex.value));
});

function setNotice(msg: string): void {
    notice.value = msg;
    errorMessage.value = null;
}

function setError(msg: string): void {
    errorMessage.value = msg;
    notice.value = null;
}

function openRenameModal(): void {
    renameError.value = null;
    renameModalOpen.value = true;
}

function handleRenameModalOpen(next: boolean): void {
    renameModalOpen.value = next;
    if (!next) {
        renameError.value = null;
    }
}

function stripSessionToken(session: LiveSession): LiveSession {
    const { obs_token: _redacted, ...rest } = session;
    return rest;
}

async function handleLiveApiError(err: unknown, fallbackMessage: string): Promise<void> {
    const status = extractHttpStatus(err);
    if (status === 401) {
        renameModalOpen.value = false;
        renameError.value = null;
        transientObsTokens.value = {};
        setError(t`セッションの有効期限が切れました。再度ログインしてください。`);
        await navigateTo("/live/login?error=session_expired", { replace: true });
        return;
    }
    const errorCode = extractErrorCode(err);
    if (status === 403 && errorCode === "account_suspended") {
        renameModalOpen.value = false;
        renameError.value = null;
        bootstrapSuspended.value = true;
        transientObsTokens.value = {};
        setError(
            t`このアカウントまたは対象チャンネルは現在ご利用が制限されています。お心当たりがない場合はサポートまでお問い合わせください。`,
        );
        return;
    }
    if (status === 403 && errorCode === "legal_reconsent_required") {
        renameModalOpen.value = false;
        renameError.value = null;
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

function applyWorkspaceBundle(bundle: LiveWorkspaceBundle | null): void {
    if (!bundle) {
        clearWorkspaceDetails();
        return;
    }
    sessions.value = bundle.sessions ?? [];
    bindings.value = bundle.bindings ?? [];
    dictEntries.value = bundle.entries ?? [];
    liveStatus.value = bundle.status ?? null;
}

async function loadWorkspaceBundle(wsId: string): Promise<void> {
    const seq = ++detailsSeq;
    if (!wsId) {
        clearWorkspaceDetails();
        return;
    }
    const bundle = await $fetch<LiveWorkspaceBundle>(`/api/live/workspaces/${wsId}/bundle`);
    // Discard stale responses if another switch/reload started while awaiting (M-2).
    if (seq !== detailsSeq || activeWorkspaceId.value !== wsId) {
        return;
    }
    applyWorkspaceBundle(bundle);
}

async function refreshSessionsAndStatus(wsId: string, successNotice?: string): Promise<void> {
    if (successNotice) {
        setNotice(successNotice);
    }
    const seq = ++detailsSeq;
    try {
        const [sessRes, statusRes] = await Promise.all([
            $fetch<{ sessions: LiveSession[] }>(`/api/live/workspaces/${wsId}/sessions`),
            $fetch<LiveWorkspaceStatus>(`/api/live/workspaces/${wsId}/status`),
        ]);
        if (seq !== detailsSeq || activeWorkspaceId.value !== wsId) {
            return;
        }
        sessions.value = sessRes.sessions ?? [];
        liveStatus.value = statusRes;
    } catch (err) {
        if (extractHttpStatus(err) === 401) {
            await handleLiveApiError(
                err,
                t`セッションの有効期限が切れました。再度ログインしてください。`,
            );
            return;
        }
        errorMessage.value = t`変更は保存されましたが、最新状態の再取得に失敗しました。再読込をお試しください。`;
    }
}

async function refreshBindingsAndStatus(wsId: string, successNotice?: string): Promise<void> {
    if (successNotice) {
        setNotice(successNotice);
    }
    const seq = ++detailsSeq;
    try {
        const [bindRes, statusRes] = await Promise.all([
            $fetch<{ bindings: LiveBinding[] }>(`/api/live/workspaces/${wsId}/bindings`),
            $fetch<LiveWorkspaceStatus>(`/api/live/workspaces/${wsId}/status`),
        ]);
        if (seq !== detailsSeq || activeWorkspaceId.value !== wsId) {
            return;
        }
        bindings.value = bindRes.bindings ?? [];
        liveStatus.value = statusRes;
    } catch (err) {
        if (extractHttpStatus(err) === 401) {
            await handleLiveApiError(
                err,
                t`セッションの有効期限が切れました。再度ログインしてください。`,
            );
            return;
        }
        errorMessage.value = t`変更は保存されましたが、最新状態の再取得に失敗しました。再読込をお試しください。`;
    }
}

async function refreshDictEntries(wsId: string, successNotice?: string): Promise<void> {
    if (successNotice) {
        setNotice(successNotice);
    }
    const seq = ++detailsSeq;
    try {
        const dictRes = await $fetch<{ entries: LiveDictEntry[] }>(
            `/api/live/workspaces/${wsId}/dict`,
        );
        if (seq !== detailsSeq || activeWorkspaceId.value !== wsId) {
            return;
        }
        dictEntries.value = dictRes.entries ?? [];
    } catch (err) {
        if (extractHttpStatus(err) === 401) {
            await handleLiveApiError(
                err,
                t`セッションの有効期限が切れました。再度ログインしてください。`,
            );
            return;
        }
        errorMessage.value = t`変更は保存されましたが、最新状態の再取得に失敗しました。再読込をお試しください。`;
    }
}

async function loadBootstrapClient(): Promise<void> {
    loading.value = true;
    errorMessage.value = null;
    bootstrapSuspended.value = false;
    try {
        const res = await $fetch<LiveBootstrapResponse>("/api/live/bootstrap");
        profile.value = res.profile;
        workspaces.value = res.workspaces ?? [];
        activeWorkspaceId.value = res.active_workspace_id ?? "";
        applyWorkspaceBundle(res.bundle);
        bootstrapLoaded.value = true;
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
        if (!bootstrapLoaded.value && !errorMessage.value && ssrBootstrap.value?.status !== 401) {
            await loadBootstrapClient();
        }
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
            await loadWorkspaceBundle(wsId);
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
            await loadWorkspaceBundle(wsId);
            setNotice(t`最新の状態を読み込みました。`);
        },
        t`最新状態の読み込みに失敗しました。`,
    );
}

async function completeOnboarding(payload: {
    name: string;
    default_provider: LiveProvider;
    default_voice_id: string;
    default_style_id: number;
    speed_scale: number;
    volume_percent: number;
    youtube_channel_id?: string;
}): Promise<void> {
    if (busy.value) {
        return;
    }
    onboardingError.value = null;
    inFlightCount.value++;
    try {
        const wsLocale: LiveLocale = locale.value.toLowerCase().startsWith("en") ? "en" : "ja";
        let created: LiveWorkspace;
        try {
            created = await $fetch<LiveWorkspace>("/api/live/workspaces", {
                method: "POST",
                body: {
                    name: payload.name,
                    default_provider: payload.default_provider,
                    default_voice_id: payload.default_voice_id,
                    default_style_id: payload.default_style_id,
                    speed_scale: payload.speed_scale,
                    volume_percent: payload.volume_percent,
                    locale: wsLocale,
                },
            });
        } catch (err) {
            const status = extractHttpStatus(err);
            if (status === 401 || status === 403) {
                await handleLiveApiError(err, t`ワークスペースを作成できませんでした。`);
                return;
            }
            onboardingError.value = t`ワークスペースを作成できませんでした。入力内容をご確認のうえもう一度お試しください。`;
            return;
        }

        // Commit the newly created workspace immediately so retries cannot create duplicates.
        workspaces.value = [created];
        activeWorkspaceId.value = created.workspace_id;
        clearWorkspaceDetails();
        onboardingError.value = null;

        const warnings: string[] = [];
        if (linkedTwitch.value) {
            try {
                await $fetch(`/api/live/workspaces/${created.workspace_id}/bindings`, {
                    method: "PUT",
                    body: {
                        platform: "twitch",
                        external_id: linkedTwitch.value.provider_account_id,
                        role: "source",
                        enabled: true,
                    },
                });
            } catch (err) {
                const status = extractHttpStatus(err);
                if (status === 401 || status === 403) {
                    await handleLiveApiError(
                        err,
                        t`ワークスペースと OBS URL を作成しましたが、Twitch 連携の自動設定に失敗しました。下のカードから有効化してください。`,
                    );
                    return;
                }
                warnings.push(
                    t`ワークスペースと OBS URL を作成しましたが、Twitch 連携の自動設定に失敗しました。下のカードから有効化してください。`,
                );
            }
        } else if (payload.youtube_channel_id) {
            try {
                await $fetch(`/api/live/workspaces/${created.workspace_id}/bindings`, {
                    method: "PUT",
                    body: {
                        platform: "youtube",
                        external_id: payload.youtube_channel_id,
                        role: "source",
                        enabled: true,
                        config_json: "{}",
                    },
                });
            } catch (err) {
                const status = extractHttpStatus(err);
                if (status === 401 || status === 403) {
                    await handleLiveApiError(
                        err,
                        t`ワークスペースと OBS URL を作成しましたが、YouTube チャンネルの登録に失敗しました。下のカードから再登録してください。`,
                    );
                    return;
                }
                warnings.push(
                    t`ワークスペースと OBS URL を作成しましたが、YouTube チャンネルの登録に失敗しました。下のカードから再登録してください。`,
                );
            }
        }

        let seededSession: LiveSession | null = null;
        try {
            const createdSession = await $fetch<LiveSession>(
                `/api/live/workspaces/${created.workspace_id}/sessions`,
                {
                    method: "POST",
                    body: { caption_enabled: false, credit_badge_enabled: false },
                },
            );
            if (createdSession.obs_token) {
                transientObsTokens.value = {
                    ...transientObsTokens.value,
                    [createdSession.session_id]: createdSession.obs_token,
                };
            }
            seededSession = stripSessionToken(createdSession);
            sessions.value = [seededSession];
        } catch (err) {
            const status = extractHttpStatus(err);
            if (status === 401 || status === 403) {
                await handleLiveApiError(err, t`OBS URL を発行できませんでした。`);
                return;
            }
            warnings.push(
                t`ワークスペースを作成しましたが、OBS URL の自動発行に失敗しました。下の「OBS URL を発行」から発行してください。`,
            );
        }

        try {
            await loadWorkspaceBundle(created.workspace_id);
        } catch (err) {
            const status = extractHttpStatus(err);
            if (status === 401 || status === 403) {
                await handleLiveApiError(
                    err,
                    t`変更は保存されましたが、最新状態の再取得に失敗しました。再読込をお試しください。`,
                );
                return;
            }
            if (seededSession && sessions.value.length === 0) {
                sessions.value = [seededSession];
            }
            warnings.push(
                t`変更は保存されましたが、最新状態の再取得に失敗しました。再読込をお試しください。`,
            );
        }

        if (warnings.length > 0) {
            setError(warnings.join(" "));
        } else {
            setNotice(t`ワークスペースを作成し、OBS URL を発行しました。`);
        }

        await nextTick();
        if (import.meta.client) {
            document.getElementById("live-obs-heading")?.focus();
        }
    } finally {
        inFlightCount.value = Math.max(0, inFlightCount.value - 1);
    }
}

async function createWorkspace(): Promise<void> {
    await runLiveMutation(
        async () => {
            confirmDeleteWorkspace.value = false;
            const nextIndex = workspaces.value.length + 1;
            const created = await $fetch<LiveWorkspace>("/api/live/workspaces", {
                method: "POST",
                body: {
                    name: `${t`配信ワークスペース`} ${nextIndex}`,
                    locale: locale.value.toLowerCase().startsWith("en") ? "en" : "ja",
                },
            });

            // Commit the newly created workspace immediately so downstream failures never orphan it.
            workspaces.value = [created, ...workspaces.value];
            activeWorkspaceId.value = created.workspace_id;
            clearWorkspaceDetails();

            let seededSession: LiveSession | null = null;
            let sessionWarning: string | null = null;
            try {
                const createdSession = await $fetch<LiveSession>(
                    `/api/live/workspaces/${created.workspace_id}/sessions`,
                    {
                        method: "POST",
                        body: { caption_enabled: false, credit_badge_enabled: false },
                    },
                );
                if (createdSession.obs_token) {
                    transientObsTokens.value = {
                        ...transientObsTokens.value,
                        [createdSession.session_id]: createdSession.obs_token,
                    };
                }
                seededSession = stripSessionToken(createdSession);
                sessions.value = [seededSession];
            } catch (err) {
                const status = extractHttpStatus(err);
                if (status === 401 || status === 403) {
                    throw err;
                }
                sessionWarning = t`ワークスペースを作成しましたが、OBS URL の自動発行に失敗しました。下の「OBS URL を発行」から発行してください。`;
            }

            let bundleWarning: string | null = null;
            try {
                await loadWorkspaceBundle(created.workspace_id);
            } catch (err) {
                const status = extractHttpStatus(err);
                if (status === 401 || status === 403) {
                    throw err;
                }
                if (seededSession && sessions.value.length === 0) {
                    sessions.value = [seededSession];
                }
                bundleWarning = t`変更は保存されましたが、最新状態の再取得に失敗しました。再読込をお試しください。`;
            }

            const warning = sessionWarning ?? bundleWarning;
            if (warning) {
                setError(warning);
            } else {
                setNotice(t`新しい配信ワークスペースを作成し、OBS URL を発行しました。`);
            }
        },
        t`ワークスペースを作成できませんでした。上限数または設定を確認してください。`,
    );
}

async function renameActiveWorkspace(nextName: string): Promise<void> {
    const wsId = activeWorkspaceId.value;
    if (!wsId || busy.value) {
        return;
    }
    renameError.value = null;
    inFlightCount.value++;
    try {
        const updated = await $fetch<LiveWorkspace>(`/api/live/workspaces/${wsId}`, {
            method: "PATCH",
            body: { name: nextName },
        });
        workspaces.value = workspaces.value.map((w) =>
            w.workspace_id === updated.workspace_id ? updated : w,
        );
        renameModalOpen.value = false;
        setNotice(t`ワークスペース名を更新しました。`);
    } catch (err) {
        const status = extractHttpStatus(err);
        if (status === 401 || status === 403) {
            renameModalOpen.value = false;
            await handleLiveApiError(
                err,
                t`ワークスペース名を更新できませんでした。入力内容を確認してください。`,
            );
            return;
        }
        renameError.value = t`ワークスペース名を更新できませんでした。入力内容を確認してください。`;
    } finally {
        inFlightCount.value = Math.max(0, inFlightCount.value - 1);
    }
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
            if (activeWorkspaceId.value) {
                await loadWorkspaceBundle(activeWorkspaceId.value);
                setNotice(t`ワークスペースを削除しました。`);
            } else {
                notice.value = null;
                errorMessage.value = null;
            }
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
                body: { caption_enabled: false, credit_badge_enabled: false },
            });
            if (created.obs_token) {
                transientObsTokens.value = {
                    ...transientObsTokens.value,
                    [created.session_id]: created.obs_token,
                };
            }
            await refreshSessionsAndStatus(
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
            await refreshSessionsAndStatus(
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
            await refreshSessionsAndStatus(wsId);
        },
        t`OBS 表示設定の更新に失敗しました。`,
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
            errorCallbackURL: "/live",
        });
        if (res?.error) {
            setError(t`外部アカウントの連携を開始できませんでした。設定をご確認ください。`);
        }
    } catch {
        setError(t`外部アカウントの連携画面を開けませんでした。`);
    } finally {
        inFlightCount.value = Math.max(0, inFlightCount.value - 1);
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
            await refreshBindingsAndStatus(wsId, t`配信チャット連携を保存しました。`);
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
            await refreshBindingsAndStatus(wsId, t`配信チャット連携を解除しました。`);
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
            await refreshDictEntries(wsId, t`読み上げ辞書へ登録しました。`);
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
            await refreshDictEntries(wsId, t`辞書項目を削除しました。`);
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
    clearNuxtData("live-bootstrap");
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
                <header class="flex flex-wrap items-baseline justify-between gap-4">
                    <h1
                        class="text-[clamp(1.625rem,4vw,2.25rem)] font-medium leading-[1.18] tracking-[-0.04em] text-(--pub-ink)"
                    >
                        {{ t`ライブコメント読上げ` }}
                    </h1>
                    <div class="flex flex-wrap items-center gap-3 text-[13px]">
                        <span v-if="displayUserName" class="text-(--pub-ink-muted)">
                            {{ displayUserName }}
                        </span>
                        <button
                            type="button"
                            :disabled="consentBusy"
                            class="h-8 cursor-pointer border border-(--pub-rule) px-3 text-[13px] text-(--pub-ink-muted) transition-colors duration-150 hover:border-(--pub-rule-strong) hover:text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                            @click="handleSignOut"
                        >
                            {{ t`ログアウト` }}
                        </button>
                    </div>
                </header>

                <div
                    v-if="notice"
                    role="status"
                    class="mt-6 border border-(--pub-ok) px-4 py-2.5 text-[14px] text-(--pub-ink)"
                >
                    {{ notice }}
                </div>
                <div
                    v-if="errorMessage || queryLinkError"
                    role="alert"
                    class="mt-6 border border-(--pub-err) px-4 py-2.5 text-[14px] text-(--pub-err-text)"
                >
                    {{ errorMessage ?? queryLinkError }}
                </div>

                <div v-if="loading" class="mt-10 text-[14px] text-(--pub-ink-muted)">
                    {{ t`設定を読み込み中…` }}
                </div>

                <div v-else-if="!bootstrapLoaded" class="mt-8 border-t border-(--pub-rule) pt-6">
                    <button
                        v-if="errorMessage && !bootstrapSuspended"
                        type="button"
                        :disabled="loading"
                        class="inline-flex h-9 cursor-pointer items-center border border-(--pub-rule-strong) px-3.5 text-[13px] font-medium text-(--pub-ink) transition-colors duration-150 hover:bg-(--pub-rule)/40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                        @click="loadBootstrapClient"
                    >
                        {{ t`再読み込み` }}
                    </button>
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
                                    class="h-9 border border-(--pub-rule) bg-(--pub-canvas) px-3 text-[14px] text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                                    @change="
                                        selectWorkspace(($event.target as HTMLSelectElement).value)
                                    "
                                >
                                    <option
                                        v-for="(ws, index) in workspaces"
                                        :key="ws.workspace_id"
                                        :value="ws.workspace_id"
                                    >
                                        {{ workspaceDisplayName(ws, index) }}
                                    </option>
                                </select>
                            </label>

                            <button
                                type="button"
                                :disabled="busy || workspaces.length >= 10"
                                class="inline-flex h-9 cursor-pointer items-center border border-(--pub-rule-strong) px-3.5 text-[13px] font-medium text-(--pub-ink) transition-colors duration-150 hover:bg-(--pub-rule)/40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                                @click="createWorkspace"
                            >
                                {{ t`新規ワークスペースを作成` }}
                            </button>

                            <button
                                v-if="activeWorkspace"
                                type="button"
                                :disabled="busy"
                                :aria-label="t`ワークスペース名を編集`"
                                :title="t`ワークスペース名を編集`"
                                class="inline-flex h-9 w-9 cursor-pointer items-center justify-center border border-(--pub-rule) text-(--pub-ink-muted) transition-colors duration-150 hover:border-(--pub-rule-strong) hover:text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                                @click="openRenameModal"
                            >
                                <UIcon
                                    name="i-ph-pencil-simple"
                                    class="size-4"
                                    aria-hidden="true"
                                />
                            </button>
                        </div>

                        <div v-if="activeWorkspace" class="flex flex-wrap items-center gap-2">
                            <button
                                type="button"
                                :disabled="busy"
                                :aria-label="t`状態を再読込`"
                                :title="t`状態を再読込`"
                                class="inline-flex h-9 w-9 cursor-pointer items-center justify-center border border-(--pub-rule) text-(--pub-ink-muted) transition-colors duration-150 hover:border-(--pub-rule-strong) hover:text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                                @click="reloadActiveWorkspace"
                            >
                                <UIcon
                                    name="i-ph-arrows-clockwise"
                                    class="size-4"
                                    aria-hidden="true"
                                />
                            </button>

                            <template v-if="confirmDeleteWorkspace">
                                <span class="text-[13px] text-(--pub-err-text)">
                                    {{ t`設定・OBS URL・辞書がすべて削除されます。` }}
                                </span>
                                <button
                                    type="button"
                                    :disabled="busy"
                                    class="h-9 cursor-pointer border border-(--pub-err) px-3 text-[13px] font-medium text-(--pub-err-text) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                                    @click="deleteActiveWorkspace"
                                >
                                    {{ t`削除を実行` }}
                                </button>
                                <button
                                    type="button"
                                    :disabled="busy"
                                    class="h-9 cursor-pointer border border-(--pub-rule) px-3 text-[13px] text-(--pub-ink-muted) transition-colors duration-150 hover:border-(--pub-rule-strong) hover:text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                                    @click="confirmDeleteWorkspace = false"
                                >
                                    {{ t`キャンセル` }}
                                </button>
                            </template>
                            <button
                                v-else
                                type="button"
                                :disabled="busy"
                                :aria-label="t`このワークスペースを削除`"
                                :title="t`このワークスペースを削除`"
                                class="inline-flex h-9 w-9 cursor-pointer items-center justify-center border border-(--pub-rule) text-(--pub-ink-muted) transition-colors duration-150 hover:border-(--pub-err) hover:text-(--pub-err-text) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                                @click="confirmDeleteWorkspace = true"
                            >
                                <UIcon name="i-ph-trash" class="size-4" aria-hidden="true" />
                            </button>
                        </div>
                    </section>

                    <div
                        v-if="!activeWorkspace"
                        class="mt-8 border-t border-(--pub-rule) pt-6 text-[14px] leading-[1.7] text-(--pub-ink-muted)"
                    >
                        {{ t`ワークスペースがありません。` }}
                    </div>

                    <div v-else :key="activeWorkspaceId" class="mt-8 space-y-10">
                        <PublicLiveObsPanel
                            :sessions="sessions"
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

            <PublicLiveOnboardingModal
                :open="showOnboardingModal"
                :linked-twitch="Boolean(linkedTwitch)"
                :busy="busy"
                :sign-out-busy="consentBusy"
                :error-message="onboardingError"
                @submit="completeOnboarding"
                @sign-out="handleSignOut"
            />

            <PublicLiveWorkspaceRenameModal
                v-if="activeWorkspace"
                :open="renameModalOpen"
                :current-name="activeWorkspaceLabel"
                :busy="busy"
                :error-message="renameError"
                @update:open="handleRenameModalOpen"
                @save="renameActiveWorkspace"
            />

            <PublicLiveLegalReconsentModal
                :open="requiresLegalReconsent"
                :locale="locale"
                :busy="consentBusy"
                :error-message="consentError"
                @accept="acceptLegalConsent"
                @sign-out="handleSignOut"
            />
        </div>
    </div>
</template>
