import { OverlayAudioEngine } from "./audio-engine.client";
import {
    BINARY_KIND_OGG_OPUS_UTTERANCE,
    BINARY_KIND_RAW_OPUS_BATCH,
    CLOSE_CODE_HANDOFF,
    CLOSE_CODE_SESSION_CLOSED,
    CLOSE_CODE_TOO_MANY_CONNECTIONS,
    CLOSE_CODE_UNAUTHORIZED,
    computeReconnectDelayMs,
    parseBinaryFrame,
    parseOverlayHashToken,
    parseServerControlMessage,
} from "./protocol";

export type OverlayConnectionStatus =
    | "idle"
    | "connecting"
    | "connected"
    | "reconnecting"
    | "unauthorized"
    | "too_many_connections"
    | "session_closed"
    | "missing_token"
    | "missing_endpoint";

export interface OverlayViewState {
    status: OverlayConnectionStatus;
    audibleLeader: boolean;
    autoplayBlocked: boolean;
    webcodecs: boolean;
    captionText: string;
    captionAuthor: string;
    creditLabel: string;
    activeSeq: number;
}

interface ObsStudioGlobal {
    onActiveChange?: (active: boolean) => void;
    onVisibilityChange?: (visible: boolean) => void;
}

interface WindowWithObsStudio extends Window {
    obsstudio?: ObsStudioGlobal;
}

export class OverlayClient {
    private readonly wsUrl: string;
    private readonly onState: (state: OverlayViewState) => void;
    private readonly audio: OverlayAudioEngine;

    private token: string | null = null;
    private ws: WebSocket | null = null;
    private reconnectTimer: ReturnType<typeof setTimeout> | null = null;
    private captionClearTimer: ReturnType<typeof setTimeout> | null = null;
    private reconnectAttempt = 0;
    private pendingHandoffMs: number | undefined;
    private lastAckSeq = 0;
    private activeCodecs = new Map<number, "opus" | "ogg_opus" | "caption_only">();
    private visible = true;
    private disposed = false;

    private state: OverlayViewState = {
        status: "idle",
        audibleLeader: false,
        autoplayBlocked: false,
        webcodecs: false,
        captionText: "",
        captionAuthor: "",
        creditLabel: "",
        activeSeq: 0,
    };

    private readonly handleVisibilityChange = (): void => {
        if (this.disposed || typeof document === "undefined") {
            return;
        }
        this.setVisible(document.visibilityState !== "hidden");
    };

    private readonly handleHashChange = (): void => {
        if (this.disposed || typeof window === "undefined") {
            return;
        }
        const nextToken = parseOverlayHashToken(window.location.hash);
        if (nextToken === this.token) {
            return;
        }
        this.token = nextToken;
        this.closeSocketOnly();
        this.resetSessionState();
        if (!this.token) {
            this.updateState({ status: "missing_token", audibleLeader: false });
            return;
        }
        this.reconnectAttempt = 0;
        this.connect();
    };

    constructor(wsUrl: string, onState: (state: OverlayViewState) => void) {
        this.wsUrl = wsUrl.trim();
        this.onState = onState;
        this.audio = new OverlayAudioEngine({
            onAutoplayStateChange: (blocked) => {
                if (!this.disposed) {
                    this.updateState({ autoplayBlocked: blocked });
                }
            },
            onUtteranceFinished: (seq) => {
                if (this.disposed) {
                    return;
                }
                this.activeCodecs.delete(seq);
                this.sendAck(seq);
                if (this.state.activeSeq === seq) {
                    this.scheduleCaptionClear(seq, 3500);
                }
            },
            onWebCodecsRuntimeError: () => {
                if (this.disposed || !this.state.webcodecs) {
                    return;
                }
                this.updateState({ webcodecs: false });
                // Reconnect immediately so Go OBSHub switches this tab to whole-utterance Ogg Opus.
                if (this.ws && this.token && this.wsUrl) {
                    this.reconnectAttempt = 0;
                    this.closeSocketOnly();
                    this.connect();
                }
            },
        });
    }

    async start(): Promise<void> {
        if (this.disposed || typeof window === "undefined") {
            return;
        }

        const { webcodecs, autoplayBlocked } = await this.audio.init();
        if (this.disposed) {
            return;
        }
        this.updateState({ webcodecs, autoplayBlocked });

        this.visible =
            typeof document === "undefined" ? true : document.visibilityState !== "hidden";

        document.addEventListener("visibilitychange", this.handleVisibilityChange);
        window.addEventListener("hashchange", this.handleHashChange);

        const obsWin = window as WindowWithObsStudio;
        if (obsWin.obsstudio) {
            obsWin.obsstudio.onActiveChange = (active: boolean) => {
                if (!this.disposed) {
                    this.setVisible(Boolean(active));
                }
            };
            obsWin.obsstudio.onVisibilityChange = (visible: boolean) => {
                if (!this.disposed) {
                    this.setVisible(Boolean(visible));
                }
            };
        }

        if (!this.wsUrl) {
            this.updateState({ status: "missing_endpoint" });
            return;
        }

        this.token = parseOverlayHashToken(window.location.hash);
        if (!this.token) {
            this.updateState({ status: "missing_token" });
            return;
        }

        this.connect();
    }

    async unlockAudio(): Promise<boolean> {
        return this.audio.unlockAudio();
    }

    dispose(): void {
        this.disposed = true;
        this.clearReconnectTimer();
        this.clearCaptionTimer();
        if (typeof document !== "undefined") {
            document.removeEventListener("visibilitychange", this.handleVisibilityChange);
        }
        if (typeof window !== "undefined") {
            window.removeEventListener("hashchange", this.handleHashChange);
            const obsWin = window as WindowWithObsStudio;
            if (obsWin.obsstudio?.onActiveChange) {
                obsWin.obsstudio.onActiveChange = undefined;
            }
            if (obsWin.obsstudio?.onVisibilityChange) {
                obsWin.obsstudio.onVisibilityChange = undefined;
            }
        }
        this.closeSocketOnly();
        this.activeCodecs.clear();
        this.audio.dispose();
    }

    private resetSessionState(): void {
        this.clearReconnectTimer();
        this.clearCaptionTimer();
        this.pendingHandoffMs = undefined;
        this.lastAckSeq = 0;
        this.activeCodecs.clear();
        this.audio.cancelUtterance();
        this.updateState({
            captionText: "",
            captionAuthor: "",
            creditLabel: "",
            activeSeq: 0,
        });
    }

    private updateState(patch: Partial<OverlayViewState>): void {
        if (this.disposed) {
            return;
        }
        this.state = { ...this.state, ...patch };
        this.onState(this.state);
    }

    private setVisible(next: boolean): void {
        if (this.visible === next) {
            return;
        }
        this.visible = next;
        this.sendJson({
            type: "client_state",
            visible: this.visible,
        });
    }

    private connect(): void {
        if (this.disposed || !this.token || !this.wsUrl) {
            return;
        }
        this.clearReconnectTimer();
        this.closeSocketOnly();
        this.updateState({
            status: this.reconnectAttempt > 0 ? "reconnecting" : "connecting",
        });

        let socket: WebSocket;
        try {
            socket = new WebSocket(this.wsUrl);
        } catch {
            this.scheduleReconnect();
            return;
        }
        socket.binaryType = "arraybuffer";
        this.ws = socket;

        socket.addEventListener("open", () => {
            if (this.ws !== socket || this.disposed || !this.token) {
                return;
            }
            // First-frame token authentication only (never in query string or console logs).
            this.sendJson({
                type: "auth",
                token: this.token,
                last_ack_seq: this.lastAckSeq,
                caps: { webcodecs: this.state.webcodecs },
                visible: this.visible,
            });
        });

        socket.addEventListener("message", (event: MessageEvent<unknown>) => {
            if (this.ws !== socket || this.disposed) {
                return;
            }
            if (typeof event.data === "string") {
                this.handleControlFrame(event.data);
            } else if (event.data instanceof ArrayBuffer) {
                this.handleBinaryFrame(event.data);
            }
        });

        socket.addEventListener("close", (event: CloseEvent) => {
            if (this.ws !== socket || this.disposed) {
                return;
            }
            this.ws = null;
            this.updateState({ audibleLeader: false });
            if (event.code === CLOSE_CODE_UNAUTHORIZED) {
                this.resetSessionState();
                this.updateState({ status: "unauthorized" });
                return;
            }
            if (event.code === CLOSE_CODE_SESSION_CLOSED) {
                this.resetSessionState();
                this.updateState({ status: "session_closed" });
                return;
            }
            if (event.code === CLOSE_CODE_TOO_MANY_CONNECTIONS) {
                this.audio.cancelUtterance();
                this.updateState({ status: "too_many_connections" });
                return;
            }
            if (event.code === CLOSE_CODE_HANDOFF && this.pendingHandoffMs === undefined) {
                this.pendingHandoffMs = 1500;
            }
            this.scheduleReconnect();
        });

        socket.addEventListener("error", () => {
            // Browser always follows error with close; keep token out of console output.
        });
    }

    private handleControlFrame(raw: string): void {
        const msg = parseServerControlMessage(raw);
        if (!msg) {
            return;
        }
        switch (msg.type) {
            case "ready": {
                this.reconnectAttempt = 0;
                this.pendingHandoffMs = undefined;
                this.updateState({
                    status: "connected",
                    audibleLeader: msg.audible_leader,
                });
                break;
            }
            case "leader_state": {
                this.updateState({ audibleLeader: msg.audible_leader });
                if (!msg.audible_leader) {
                    this.audio.cancelUtterance();
                }
                break;
            }
            case "utterance_start": {
                this.clearCaptionTimer();
                this.activeCodecs.set(msg.seq, msg.codec);
                if (this.activeCodecs.size > 64) {
                    const oldest = this.activeCodecs.keys().next().value;
                    if (oldest !== undefined) {
                        this.activeCodecs.delete(oldest);
                    }
                }
                this.updateState({
                    activeSeq: msg.seq,
                    captionText: msg.caption ?? "",
                    captionAuthor: msg.author ?? "",
                    creditLabel: msg.credit_label ?? this.state.creditLabel,
                });
                this.audio.startUtterance(msg.seq, msg.volume_pct, msg.codec);
                break;
            }
            case "utterance_end": {
                const codec = this.activeCodecs.get(msg.seq);
                if (
                    codec === "caption_only" ||
                    !this.state.audibleLeader ||
                    this.state.autoplayBlocked
                ) {
                    this.activeCodecs.delete(msg.seq);
                    this.sendAck(msg.seq);
                    if (this.state.activeSeq === msg.seq) {
                        this.scheduleCaptionClear(msg.seq, 6000);
                    }
                    return;
                }
                this.audio.finishUtterance(msg.seq);
                break;
            }
            case "cancel_utterance": {
                this.audio.cancelUtterance(msg.seq);
                if (msg.seq !== undefined) {
                    this.activeCodecs.delete(msg.seq);
                } else {
                    this.activeCodecs.clear();
                }
                if (msg.seq === undefined || msg.seq === this.state.activeSeq) {
                    this.clearCaptionTimer();
                    this.updateState({
                        captionText: "",
                        captionAuthor: "",
                        activeSeq: 0,
                    });
                }
                break;
            }
            case "drain_notice": {
                this.pendingHandoffMs = msg.reconnect_after_ms;
                break;
            }
        }
    }

    private handleBinaryFrame(buffer: ArrayBuffer): void {
        const frame = parseBinaryFrame(buffer);
        if (!frame) {
            return;
        }
        if (frame.kind === BINARY_KIND_RAW_OPUS_BATCH) {
            this.audio.feedRawOpusBatch(frame.utteranceSeq, frame.firstFrameSeq, frame.packets);
            return;
        }
        if (frame.kind === BINARY_KIND_OGG_OPUS_UTTERANCE) {
            void this.audio.playOggOpusUtterance(frame.utteranceSeq, frame.oggBytes);
        }
    }

    private sendAck(seq: number): void {
        if (seq > this.lastAckSeq) {
            this.lastAckSeq = seq;
            this.sendJson({ type: "ack", last_played_seq: seq });
        }
    }

    private sendJson(payload: Record<string, unknown>): void {
        if (!this.ws || this.ws.readyState !== WebSocket.OPEN) {
            return;
        }
        try {
            this.ws.send(JSON.stringify(payload));
        } catch {
            // Socket closing; close listener handles reconnect.
        }
    }

    private scheduleReconnect(): void {
        if (this.disposed || this.reconnectTimer !== null) {
            return;
        }
        const handoffMs = this.pendingHandoffMs;
        this.pendingHandoffMs = undefined;
        const delayMs = computeReconnectDelayMs({
            handoffBaseMs: handoffMs,
            attempt: this.reconnectAttempt,
        });
        this.reconnectAttempt = Math.min(this.reconnectAttempt + 1, 8);
        this.updateState({ status: "reconnecting" });
        this.reconnectTimer = setTimeout(() => {
            this.reconnectTimer = null;
            this.connect();
        }, delayMs);
    }

    private clearReconnectTimer(): void {
        if (this.reconnectTimer !== null) {
            clearTimeout(this.reconnectTimer);
            this.reconnectTimer = null;
        }
    }

    private scheduleCaptionClear(seq: number, delayMs: number): void {
        this.clearCaptionTimer();
        this.captionClearTimer = setTimeout(() => {
            this.captionClearTimer = null;
            if (this.state.activeSeq === seq) {
                this.updateState({ captionText: "", captionAuthor: "" });
            }
        }, delayMs);
    }

    private clearCaptionTimer(): void {
        if (this.captionClearTimer !== null) {
            clearTimeout(this.captionClearTimer);
            this.captionClearTimer = null;
        }
    }

    private closeSocketOnly(): void {
        if (!this.ws) {
            return;
        }
        const sock = this.ws;
        this.ws = null;
        try {
            sock.close(1000, "overlay shutdown");
        } catch {
            // Ignore close errors.
        }
    }
}
