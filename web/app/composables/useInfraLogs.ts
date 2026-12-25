import type { SegmentedOption } from "~~/shared/types/dashboard";
import type {
    InfraHttpLogEntry,
    InfraHttpStatusClass,
    InfraLogEntry,
    InfraLogLevel,
    InfraLogsResponse,
    InfraLogSseErrorPayload,
    InfraLogSseLogsPayload,
    InfraLogSseReconnectPayload,
    InfraLogStreamMode,
    InfraLogType,
    RailwayDeploymentDetail,
} from "~~/shared/types/infra";
import { dedupAndSortLogs, isNewerTimestamp } from "~~/shared/utils/infra-logs";

import { isDeploymentActiveOrPending } from "~/utils/infra-styles";

const MAX_BUFFERED_ENTRIES = 1_000;
const FLUSH_THROTTLE_MS = 150;
const POLL_INTERVAL_MS = 5_000;
const METRICS_SYNC_INTERVAL_MS = 60_000;
const VISIBILITY_PAUSE_DELAY_MS = 30_000;
const SSE_STABILITY_RESET_MS = 10_000;
const RECONNECT_BACKOFF_MS = [1_000, 2_000, 5_000] as const;

export const LOG_TYPE_OPTIONS: readonly SegmentedOption<InfraLogType>[] = [
    { value: "runtime", label: "Runtime" },
    { value: "build", label: "Build" },
    { value: "http", label: "HTTP" },
];

export const LOG_LEVEL_OPTIONS: readonly SegmentedOption<"all" | InfraLogLevel>[] = [
    { value: "all", label: "All" },
    { value: "error", label: "Error" },
    { value: "warn", label: "Warn" },
    { value: "info", label: "Info" },
    { value: "debug", label: "Debug" },
];

export const HTTP_STATUS_OPTIONS: readonly SegmentedOption<InfraHttpStatusClass>[] = [
    { value: "all", label: "All" },
    { value: "2xx", label: "2xx" },
    { value: "3xx", label: "3xx" },
    { value: "4xx", label: "4xx" },
    { value: "5xx", label: "5xx" },
];

interface UseInfraLogsOptions {
    deployments: Ref<readonly RailwayDeploymentDetail[]>;
    latestDeployment: Ref<RailwayDeploymentDetail | null>;
    isLogsTabActive: Ref<boolean>;
    onLiveMetricsTick?: () => void;
}

export function useInfraLogs(options: UseInfraLogsOptions) {
    const selectedDeploymentId = ref<string>("");
    const logType = ref<InfraLogType>("runtime");
    const levelFilter = ref<"all" | InfraLogLevel>("all");
    const httpStatusFilter = ref<InfraHttpStatusClass>("all");
    const searchQuery = ref<string>("");
    const serverFilter = ref<string>("");

    const entries = shallowRef<readonly InfraLogEntry[]>([]);
    const httpEntries = shallowRef<readonly InfraHttpLogEntry[]>([]);
    const truncated = ref<boolean>(false);
    const snapshotLoaded = ref<boolean>(false);
    const errorMessage = ref<string | null>(null);
    const streamNotice = ref<string | null>(null);

    const liveEnabled = ref<boolean>(false);
    const streamMode = ref<InfraLogStreamMode>("idle");

    const { handleAuthFailure } = useAdminAuth();
    const snapshotTask = useAbortableTask();

    let lastCursor: string | null = null;
    let streamAbort: AbortController | null = null;
    let streamGeneration = 0;
    let consecutiveSseFailures = 0;
    let reconnectTimer: ReturnType<typeof setTimeout> | null = null;
    let pollTimer: ReturnType<typeof setInterval> | null = null;
    let metricsTimer: ReturnType<typeof setInterval> | null = null;
    let visibilityTimer: ReturnType<typeof setTimeout> | null = null;
    let stabilityTimer: ReturnType<typeof setTimeout> | null = null;
    let flushTimer: ReturnType<typeof setTimeout> | null = null;
    let pausedByVisibility = false;
    let inFlightPoll = false;

    let pendingEntries: InfraLogEntry[] = [];
    let pendingHttpEntries: InfraHttpLogEntry[] = [];

    const selectedDeployment = computed<RailwayDeploymentDetail | null>(() => {
        const id = selectedDeploymentId.value;
        if (!id) {
            return options.latestDeployment.value ?? options.deployments.value[0] ?? null;
        }
        return (
            options.deployments.value.find((d) => d.id === id) ??
            (options.latestDeployment.value?.id === id ? options.latestDeployment.value : null)
        );
    });

    const canLiveStream = computed<boolean>(() => {
        const dep = selectedDeployment.value;
        return Boolean(dep && isDeploymentActiveOrPending(dep.status));
    });

    function clearTimers(): void {
        if (reconnectTimer !== null) {
            clearTimeout(reconnectTimer);
            reconnectTimer = null;
        }
        if (pollTimer !== null) {
            clearInterval(pollTimer);
            pollTimer = null;
        }
        if (metricsTimer !== null) {
            clearInterval(metricsTimer);
            metricsTimer = null;
        }
        if (visibilityTimer !== null) {
            clearTimeout(visibilityTimer);
            visibilityTimer = null;
        }
        if (stabilityTimer !== null) {
            clearTimeout(stabilityTimer);
            stabilityTimer = null;
        }
        if (flushTimer !== null) {
            clearTimeout(flushTimer);
            flushTimer = null;
        }
    }

    function freezeEntry<T extends object>(item: T): T {
        return Object.freeze(item);
    }

    function flushPendingBuffers(): void {
        if (flushTimer !== null) {
            clearTimeout(flushTimer);
            flushTimer = null;
        }
        if (pendingEntries.length > 0) {
            const batch = pendingEntries;
            pendingEntries = [];
            const prevCount = entries.value.length;
            const merged = dedupAndSortLogs(
                entries.value,
                batch.map((item) => freezeEntry(item)),
                MAX_BUFFERED_ENTRIES,
            );
            if (prevCount + batch.length > MAX_BUFFERED_ENTRIES) {
                truncated.value = true;
            }
            entries.value = merged;
        }
        if (pendingHttpEntries.length > 0) {
            const batch = pendingHttpEntries;
            pendingHttpEntries = [];
            const prevCount = httpEntries.value.length;
            const merged = dedupAndSortLogs(
                httpEntries.value,
                batch.map((item) => freezeEntry(item)),
                MAX_BUFFERED_ENTRIES,
            );
            if (prevCount + batch.length > MAX_BUFFERED_ENTRIES) {
                truncated.value = true;
            }
            httpEntries.value = merged;
        }
    }

    function scheduleFlush(): void {
        if (flushTimer !== null) {
            return;
        }
        flushTimer = setTimeout(() => {
            flushTimer = null;
            flushPendingBuffers();
        }, FLUSH_THROTTLE_MS);
    }

    function stopLiveInternal(
        keepEnabledFlag = false,
        stopOptions?: { discardPending?: boolean },
    ): void {
        streamGeneration++;
        streamAbort?.abort();
        streamAbort = null;
        inFlightPoll = false;
        clearTimers();
        if (stopOptions?.discardPending) {
            pendingEntries = [];
            pendingHttpEntries = [];
        } else {
            flushPendingBuffers();
        }
        if (!keepEnabledFlag) {
            liveEnabled.value = false;
            pausedByVisibility = false;
            streamNotice.value = null;
        }
        streamMode.value = "idle";
    }

    function startMetricsSyncTimer(): void {
        if (metricsTimer !== null || !options.onLiveMetricsTick) {
            return;
        }
        metricsTimer = setInterval(() => {
            if (
                liveEnabled.value &&
                options.isLogsTabActive.value &&
                typeof document !== "undefined" &&
                !document.hidden
            ) {
                options.onLiveMetricsTick?.();
            }
        }, METRICS_SYNC_INTERVAL_MS);
    }

    function isDocumentVisible(): boolean {
        return typeof document === "undefined" || !document.hidden;
    }

    async function loadSnapshot(params?: { append?: boolean; silent?: boolean }): Promise<boolean> {
        const deploymentId = selectedDeployment.value?.id;
        if (!deploymentId) {
            return false;
        }
        const activeType = logType.value;
        const activeFilter = serverFilter.value.trim();

        const runFetch = async (signal?: AbortSignal): Promise<InfraLogsResponse | null> => {
            const qs = new URLSearchParams({
                deploymentId,
                type: activeType,
                limit: params?.append ? "100" : "200",
            });
            if (activeFilter) {
                qs.set("filter", activeFilter);
            }
            if (params?.append && lastCursor) {
                if (activeType === "http") {
                    qs.set("afterDate", lastCursor);
                } else {
                    qs.set("startDate", lastCursor);
                }
            }
            const res = await fetch(`/api/admin/infra/logs?${qs.toString()}`, { signal });
            if (handleAuthFailure(res)) {
                stopLiveInternal(false, { discardPending: true });
                return null;
            }
            if (!res.ok) {
                const errJson = (await res.json().catch(() => null)) as { message?: string } | null;
                throw new Error(errJson?.message ?? `Failed to load logs (HTTP ${res.status}).`);
            }
            return (await res.json()) as InfraLogsResponse;
        };

        if (params?.append) {
            if (inFlightPoll) {
                return false;
            }
            inFlightPoll = true;
            try {
                const data = await runFetch(streamAbort?.signal);
                if (
                    !data ||
                    data.deployment_id !== selectedDeployment.value?.id ||
                    data.type !== logType.value
                ) {
                    return false;
                }
                if (data.cursor && isNewerTimestamp(data.cursor, lastCursor)) {
                    lastCursor = data.cursor;
                }
                if (data.entries.length > 0) {
                    pendingEntries.push(...data.entries);
                }
                if (data.http_entries.length > 0) {
                    pendingHttpEntries.push(...data.http_entries);
                }
                flushPendingBuffers();
                return true;
            } catch (err) {
                if (!params.silent) {
                    errorMessage.value =
                        err instanceof Error ? err.message : "Failed to poll logs.";
                }
                return false;
            } finally {
                inFlightPoll = false;
            }
        }

        errorMessage.value = null;
        let completedCurrent = false;
        await snapshotTask.run(async ({ signal, isCurrent }) => {
            try {
                const data = await runFetch(signal);
                if (!data || !isCurrent() || signal.aborted) {
                    return;
                }
                entries.value = data.entries.map((item) => freezeEntry(item));
                httpEntries.value = data.http_entries.map((item) => freezeEntry(item));
                truncated.value = false;
                lastCursor = data.cursor;
                snapshotLoaded.value = true;
                if (data.error) {
                    errorMessage.value = data.error;
                }
                completedCurrent = true;
            } catch (err) {
                if (isCurrent() && !signal.aborted) {
                    errorMessage.value =
                        err instanceof Error ? err.message : "Failed to load Railway logs.";
                    snapshotLoaded.value = true;
                }
            }
        });
        return completedCurrent;
    }

    function startPollingFallback(gen: number, notice: string): void {
        if (gen !== streamGeneration || !liveEnabled.value) {
            return;
        }
        streamAbort?.abort();
        streamAbort = new AbortController();
        if (reconnectTimer !== null) {
            clearTimeout(reconnectTimer);
            reconnectTimer = null;
        }
        if (stabilityTimer !== null) {
            clearTimeout(stabilityTimer);
            stabilityTimer = null;
        }
        if (pollTimer !== null) {
            clearInterval(pollTimer);
        }
        streamMode.value = "polling";
        streamNotice.value = notice;
        startMetricsSyncTimer();
        pollTimer = setInterval(() => {
            if (gen !== streamGeneration || !liveEnabled.value || !options.isLogsTabActive.value) {
                return;
            }
            if (!isDocumentVisible()) {
                return;
            }
            void loadSnapshot({ append: true, silent: true });
        }, POLL_INTERVAL_MS);
    }

    function scheduleSseReconnect(gen: number, immediate = false): void {
        if (gen !== streamGeneration || !liveEnabled.value || !options.isLogsTabActive.value) {
            return;
        }
        if (consecutiveSseFailures >= RECONNECT_BACKOFF_MS.length) {
            startPollingFallback(gen, "Live stream unavailable. Using 5s polling fallback.");
            return;
        }
        const baseDelay = immediate ? 250 : (RECONNECT_BACKOFF_MS[consecutiveSseFailures] ?? 5_000);
        const jitter = Math.floor(Math.random() * 250);
        streamMode.value = "connecting";
        reconnectTimer = setTimeout(() => {
            reconnectTimer = null;
            void openSseStream(gen);
        }, baseDelay + jitter);
    }

    async function openSseStream(gen: number): Promise<void> {
        const deploymentId = selectedDeployment.value?.id;
        if (
            !deploymentId ||
            gen !== streamGeneration ||
            !liveEnabled.value ||
            !options.isLogsTabActive.value ||
            !isDocumentVisible()
        ) {
            return;
        }
        streamAbort?.abort();
        const controller = new AbortController();
        streamAbort = controller;
        streamMode.value = "connecting";

        const qs = new URLSearchParams({
            deploymentId,
            type: logType.value,
        });
        if (serverFilter.value.trim()) {
            qs.set("filter", serverFilter.value.trim());
        }
        if (lastCursor) {
            qs.set("since", lastCursor);
        }

        let cleanRotationRequested = false;
        let streamCompleted = false;
        let explicitErrorFallbackMessage: string | null = null;
        let reader: ReadableStreamDefaultReader<Uint8Array> | null = null;

        try {
            const res = await fetch(`/api/admin/infra/logs/stream?${qs.toString()}`, {
                method: "GET",
                headers: { Accept: "text/event-stream" },
                signal: controller.signal,
            });
            if (gen !== streamGeneration || controller.signal.aborted) {
                return;
            }
            // Never retry 401/403 (prevents triggering admin-api 401 burst security alerts).
            if (handleAuthFailure(res)) {
                stopLiveInternal(false, { discardPending: true });
                return;
            }
            if (res.status === 404) {
                stopLiveInternal(false);
                errorMessage.value = "Deployment was not found for the configured Railway service.";
                return;
            }
            if (res.status === 502) {
                const payload = (await res.json().catch(() => null)) as
                    | (InfraLogSseErrorPayload & { error?: string })
                    | null;
                startPollingFallback(
                    gen,
                    payload?.message ?? "Live stream unavailable. Using 5s polling fallback.",
                );
                return;
            }
            if (!res.ok || !res.body) {
                consecutiveSseFailures++;
                scheduleSseReconnect(gen);
                return;
            }

            reader = res.body.getReader();
            const decoder = new TextDecoder();
            let buffer = "";
            let currentEvent = "message";
            let currentDataLines: string[] = [];

            const dispatchSseEvent = (): void => {
                if (currentDataLines.length === 0) {
                    currentEvent = "message";
                    return;
                }
                const rawData = currentDataLines.join("\n");
                const eventName = currentEvent;
                currentEvent = "message";
                currentDataLines = [];

                let parsed: unknown;
                try {
                    parsed = JSON.parse(rawData);
                } catch {
                    return;
                }

                if (eventName === "ready") {
                    streamMode.value = "sse";
                    streamNotice.value = null;
                    startMetricsSyncTimer();
                    // Only reset consecutive failure counter once the stream proves stable.
                    if (stabilityTimer !== null) {
                        clearTimeout(stabilityTimer);
                    }
                    stabilityTimer = setTimeout(() => {
                        stabilityTimer = null;
                        if (gen === streamGeneration && streamMode.value === "sse") {
                            consecutiveSseFailures = 0;
                        }
                    }, SSE_STABILITY_RESET_MS);
                    return;
                }

                if (eventName === "logs" && parsed && typeof parsed === "object") {
                    consecutiveSseFailures = 0;
                    const payload = parsed as InfraLogSseLogsPayload;
                    if (payload.cursor && isNewerTimestamp(payload.cursor, lastCursor)) {
                        lastCursor = payload.cursor;
                    }
                    if (Array.isArray(payload.entries) && payload.entries.length > 0) {
                        pendingEntries.push(...payload.entries);
                        scheduleFlush();
                    }
                    if (Array.isArray(payload.http_entries) && payload.http_entries.length > 0) {
                        pendingHttpEntries.push(...payload.http_entries);
                        scheduleFlush();
                    }
                    return;
                }

                if (eventName === "error" && parsed && typeof parsed === "object") {
                    const payload = parsed as InfraLogSseErrorPayload;
                    explicitErrorFallbackMessage =
                        payload.message || "Live stream error. Switched to polling.";
                    return;
                }

                if (eventName === "reconnect" && parsed && typeof parsed === "object") {
                    const payload = parsed as InfraLogSseReconnectPayload;
                    if (payload.cursor && isNewerTimestamp(payload.cursor, lastCursor)) {
                        lastCursor = payload.cursor;
                    }
                    if (payload.reason === "max_duration" || payload.reason === "event_limit") {
                        cleanRotationRequested = true;
                    } else if (payload.reason === "upstream_complete") {
                        streamCompleted = true;
                    }
                }
            };

            while (gen === streamGeneration && liveEnabled.value) {
                const { done, value } = await reader.read();
                if (done) {
                    break;
                }
                buffer += decoder.decode(value, { stream: true });
                let newlineIdx = buffer.indexOf("\n");
                while (newlineIdx >= 0) {
                    const rawLine = buffer.slice(0, newlineIdx);
                    buffer = buffer.slice(newlineIdx + 1);
                    const line = rawLine.endsWith("\r") ? rawLine.slice(0, -1) : rawLine;
                    if (line.length === 0) {
                        dispatchSseEvent();
                    } else if (line.startsWith(":")) {
                        // Heartbeat comment; keep connection alive.
                    } else if (line.startsWith("event:")) {
                        currentEvent = line.slice(6).trim() || "message";
                    } else if (line.startsWith("data:")) {
                        currentDataLines.push(line.slice(5).trimStart());
                    }
                    newlineIdx = buffer.indexOf("\n");
                }
            }
            flushPendingBuffers();

            if (gen !== streamGeneration || !liveEnabled.value || controller.signal.aborted) {
                return;
            }
            if (streamCompleted) {
                stopLiveInternal(false);
                streamNotice.value = "Deployment log stream ended.";
                return;
            }
            if (explicitErrorFallbackMessage) {
                consecutiveSseFailures++;
                if (consecutiveSseFailures >= RECONNECT_BACKOFF_MS.length) {
                    startPollingFallback(gen, explicitErrorFallbackMessage);
                } else {
                    scheduleSseReconnect(gen);
                }
                return;
            }
            if (cleanRotationRequested) {
                consecutiveSseFailures = 0;
                scheduleSseReconnect(gen, true);
            } else {
                consecutiveSseFailures++;
                scheduleSseReconnect(gen);
            }
        } catch {
            if (gen !== streamGeneration || !liveEnabled.value || controller.signal.aborted) {
                return;
            }
            consecutiveSseFailures++;
            scheduleSseReconnect(gen);
        } finally {
            if (stabilityTimer !== null) {
                clearTimeout(stabilityTimer);
                stabilityTimer = null;
            }
            if (reader) {
                await reader.cancel().catch(() => undefined);
            }
        }
    }

    async function setLiveEnabled(next: boolean): Promise<void> {
        if (!next) {
            stopLiveInternal(false);
            return;
        }
        if (!canLiveStream.value) {
            return;
        }
        liveEnabled.value = true;
        pausedByVisibility = false;
        consecutiveSseFailures = 0;
        streamNotice.value = null;
        const gen = ++streamGeneration;
        if (!snapshotLoaded.value) {
            const loaded = await loadSnapshot();
            if (!loaded) {
                return;
            }
        }
        if (
            gen !== streamGeneration ||
            !liveEnabled.value ||
            !options.isLogsTabActive.value ||
            !isDocumentVisible()
        ) {
            return;
        }
        void openSseStream(gen);
    }

    function retryLiveStream(): void {
        if (!canLiveStream.value || !options.isLogsTabActive.value) {
            return;
        }
        stopLiveInternal(true);
        pausedByVisibility = false;
        consecutiveSseFailures = 0;
        streamNotice.value = null;
        const gen = ++streamGeneration;
        void openSseStream(gen);
    }

    function reloadAndMaybeResumeLive(wasLive: boolean): void {
        const myGen = streamGeneration;
        void loadSnapshot().then((ok) => {
            if (
                ok &&
                myGen === streamGeneration &&
                wasLive &&
                liveEnabled.value &&
                options.isLogsTabActive.value &&
                !pausedByVisibility &&
                canLiveStream.value &&
                isDocumentVisible()
            ) {
                const nextGen = ++streamGeneration;
                void openSseStream(nextGen);
            }
        });
    }

    function applyServerFilter(): void {
        const next = searchQuery.value.trim();
        if (next === serverFilter.value) {
            return;
        }
        serverFilter.value = next;
        const wasLive = liveEnabled.value && canLiveStream.value;
        stopLiveInternal(wasLive, { discardPending: true });
        entries.value = [];
        httpEntries.value = [];
        lastCursor = null;
        snapshotLoaded.value = false;
        reloadAndMaybeResumeLive(wasLive);
    }

    function selectDeployment(deploymentId: string, nextType?: InfraLogType): void {
        const typeChanged = nextType !== undefined && nextType !== logType.value;
        const depChanged = deploymentId !== selectedDeploymentId.value;
        if (nextType) {
            logType.value = nextType;
        }
        selectedDeploymentId.value = deploymentId;
        if (!depChanged && !typeChanged && snapshotLoaded.value) {
            return;
        }
        stopLiveInternal(false, { discardPending: true });
        entries.value = [];
        httpEntries.value = [];
        lastCursor = null;
        snapshotLoaded.value = false;
        void loadSnapshot();
    }

    function selectLogType(nextType: InfraLogType): void {
        if (nextType === logType.value) {
            return;
        }
        logType.value = nextType;
        const wasLive = liveEnabled.value && canLiveStream.value;
        stopLiveInternal(wasLive, { discardPending: true });
        entries.value = [];
        httpEntries.value = [];
        lastCursor = null;
        snapshotLoaded.value = false;
        reloadAndMaybeResumeLive(wasLive);
    }

    function handleVisibilityChange(): void {
        if (!liveEnabled.value) {
            return;
        }
        if (document.hidden) {
            if (!options.isLogsTabActive.value || streamMode.value === "idle") {
                return;
            }
            if (visibilityTimer !== null) {
                clearTimeout(visibilityTimer);
            }
            visibilityTimer = setTimeout(() => {
                visibilityTimer = null;
                if (document.hidden && liveEnabled.value && options.isLogsTabActive.value) {
                    pausedByVisibility = true;
                    stopLiveInternal(true);
                    streamNotice.value = "Paused while tab is in background.";
                }
            }, VISIBILITY_PAUSE_DELAY_MS);
        } else {
            if (visibilityTimer !== null) {
                clearTimeout(visibilityTimer);
                visibilityTimer = null;
            }
            if (pausedByVisibility && liveEnabled.value && options.isLogsTabActive.value) {
                pausedByVisibility = false;
                consecutiveSseFailures = 0;
                streamNotice.value = null;
                const gen = ++streamGeneration;
                void openSseStream(gen);
            }
        }
    }

    // Default deployment selection once infra snapshot arrives.
    watch(
        [options.latestDeployment, options.deployments],
        ([latest, list]) => {
            if (!selectedDeploymentId.value) {
                const initialId = latest?.id ?? list[0]?.id ?? "";
                if (initialId) {
                    selectedDeploymentId.value = initialId;
                    if (
                        options.isLogsTabActive.value &&
                        !snapshotLoaded.value &&
                        !snapshotTask.loading.value
                    ) {
                        void loadSnapshot();
                    }
                }
            }
        },
        { immediate: true },
    );

    // Lazy-load logs on first Logs tab visit; pause active streams if user switches away.
    watch(options.isLogsTabActive, (active) => {
        if (active) {
            if (!snapshotLoaded.value && !snapshotTask.loading.value && selectedDeployment.value) {
                void loadSnapshot();
            } else if (
                liveEnabled.value &&
                streamMode.value === "idle" &&
                canLiveStream.value &&
                isDocumentVisible()
            ) {
                pausedByVisibility = false;
                consecutiveSseFailures = 0;
                streamNotice.value = null;
                const gen = ++streamGeneration;
                void openSseStream(gen);
            }
        } else if (liveEnabled.value) {
            stopLiveInternal(true);
        }
    });

    onMounted(() => {
        if (typeof document !== "undefined") {
            document.addEventListener("visibilitychange", handleVisibilityChange);
        }
    });

    onBeforeUnmount(() => {
        if (typeof document !== "undefined") {
            document.removeEventListener("visibilitychange", handleVisibilityChange);
        }
        stopLiveInternal(false, { discardPending: true });
    });

    // Bypass local literal substring filtering when the input matches the active Railway
    // server-side `$filter` (so Railway filter syntax such as `@level:error` or `-"health"`
    // displays all server-matched entries instead of being wiped out by `.includes()`).
    const activeLocalSearch = computed(() => {
        const trimmed = searchQuery.value.trim();
        if (!trimmed || trimmed === serverFilter.value) {
            return "";
        }
        return trimmed.toLowerCase();
    });

    const filteredEntries = computed<readonly InfraLogEntry[]>(() => {
        const list = entries.value;
        const level = levelFilter.value;
        const q = activeLocalSearch.value;
        if ((logType.value !== "runtime" || level === "all") && !q) {
            return list;
        }
        return list.filter((entry) => {
            if (logType.value === "runtime" && level !== "all" && entry.level !== level) {
                return false;
            }
            if (!q) {
                return true;
            }
            if (entry.message.toLowerCase().includes(q)) {
                return true;
            }
            return entry.attributes.some(
                (a) => a.key.toLowerCase().includes(q) || a.value.toLowerCase().includes(q),
            );
        });
    });

    const filteredHttpEntries = computed<readonly InfraHttpLogEntry[]>(() => {
        const list = httpEntries.value;
        const statusClass = httpStatusFilter.value;
        const q = activeLocalSearch.value;
        if (statusClass === "all" && !q) {
            return list;
        }
        return list.filter((entry) => {
            if (statusClass !== "all" && entry.status_class !== statusClass) {
                return false;
            }
            if (!q) {
                return true;
            }
            return (
                entry.path.toLowerCase().includes(q) ||
                entry.method.toLowerCase().includes(q) ||
                String(entry.http_status).includes(q) ||
                (entry.edge_region?.toLowerCase().includes(q) ?? false) ||
                (entry.request_id.toLowerCase().includes(q) ?? false)
            );
        });
    });

    const totalVisibleCount = computed(() =>
        logType.value === "http" ? filteredHttpEntries.value.length : filteredEntries.value.length,
    );

    return {
        selectedDeploymentId,
        selectedDeployment,
        logType,
        levelFilter,
        httpStatusFilter,
        searchQuery,
        serverFilter,
        entries,
        httpEntries,
        filteredEntries,
        filteredHttpEntries,
        totalVisibleCount,
        truncated,
        snapshotLoaded,
        loading: snapshotTask.loading,
        errorMessage,
        streamNotice,
        liveEnabled,
        streamMode,
        canLiveStream,
        loadSnapshot,
        setLiveEnabled,
        retryLiveStream,
        applyServerFilter,
        selectDeployment,
        selectLogType,
    };
}
