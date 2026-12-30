import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";

import { OverlayAudioEngine } from "../app/utils/overlay/audio-engine.client";
import { OverlayClient } from "../app/utils/overlay/client.client";
import type { OverlayViewState } from "../app/utils/overlay/client.client";
import {
    CLOSE_CODE_HANDOFF,
    CLOSE_CODE_SESSION_CLOSED,
    CLOSE_CODE_TOO_MANY_CONNECTIONS,
    CLOSE_CODE_UNAUTHORIZED,
} from "../app/utils/overlay/protocol";

interface FakeGainNode {
    gain: { value: number };
    connect: ReturnType<typeof vi.fn>;
    disconnect: ReturnType<typeof vi.fn>;
}

interface FakeSourceNode {
    buffer: FakeAudioBuffer | null;
    onended: (() => void) | null;
    connect: ReturnType<typeof vi.fn>;
    disconnect: ReturnType<typeof vi.fn>;
    start: ReturnType<typeof vi.fn>;
    stop: ReturnType<typeof vi.fn>;
    startedAt: number | null;
}

interface FakeAudioBuffer {
    duration: number;
    sampleRate: number;
    copyToChannel: ReturnType<typeof vi.fn>;
}

class FakeAudioContext {
    state: "suspended" | "running" | "closed" = "running";
    currentTime = 1.0;
    destination = {};
    listeners = new Map<string, Set<() => void>>();
    sources: FakeSourceNode[] = [];
    gains: FakeGainNode[] = [];
    resumeCalls = 0;
    decodeDeferred: Array<{
        resolve: (buf: FakeAudioBuffer) => void;
        reject: (err: Error) => void;
    }> = [];

    createGain(): FakeGainNode {
        const gain: FakeGainNode = {
            gain: { value: 1 },
            connect: vi.fn(),
            disconnect: vi.fn(),
        };
        this.gains.push(gain);
        return gain;
    }

    createBuffer(_channels: number, frames: number, sampleRate: number): FakeAudioBuffer {
        return {
            duration: frames / sampleRate,
            sampleRate,
            copyToChannel: vi.fn(),
        };
    }

    createBufferSource(): FakeSourceNode {
        const node: FakeSourceNode = {
            buffer: null,
            onended: null,
            connect: vi.fn(),
            disconnect: vi.fn(),
            startedAt: null,
            start: vi.fn((when?: number) => {
                node.startedAt = when ?? 0;
            }),
            stop: vi.fn(),
        };
        this.sources.push(node);
        return node;
    }

    decodeAudioData(_data: ArrayBuffer): Promise<FakeAudioBuffer> {
        return new Promise((resolve, reject) => {
            this.decodeDeferred.push({ resolve, reject });
        });
    }

    resume(): Promise<void> {
        this.resumeCalls++;
        this.state = "running";
        return Promise.resolve();
    }

    close(): Promise<void> {
        this.state = "closed";
        this.emit("statechange");
        return Promise.resolve();
    }

    addEventListener(type: string, fn: () => void): void {
        let set = this.listeners.get(type);
        if (!set) {
            set = new Set();
            this.listeners.set(type, set);
        }
        set.add(fn);
    }

    removeEventListener(type: string, fn: () => void): void {
        this.listeners.get(type)?.delete(fn);
    }

    emit(type: string): void {
        for (const fn of this.listeners.get(type) ?? []) {
            fn();
        }
    }
}

class FakeAudioDecoder {
    static supported = true;
    static supportDeferred: Promise<{ supported: boolean }> | null = null;
    static instances: FakeAudioDecoder[] = [];

    state: "unconfigured" | "configured" | "closed" = "unconfigured";
    output: (data: {
        numberOfFrames: number;
        sampleRate: number;
        numberOfChannels: number;
        format: string | null;
        copyTo: (dest: ArrayBufferView, opts: { planeIndex: number; format?: string }) => void;
        close: () => void;
    }) => void;
    error: (err: DOMException) => void;
    decodedCount = 0;
    flushDeferred: Array<{ resolve: () => void; reject: (err: Error) => void }> = [];

    constructor(init: { output: FakeAudioDecoder["output"]; error: FakeAudioDecoder["error"] }) {
        this.output = init.output;
        this.error = init.error;
        FakeAudioDecoder.instances.push(this);
    }

    static isConfigSupported(): Promise<{ supported: boolean }> {
        if (FakeAudioDecoder.supportDeferred) {
            return FakeAudioDecoder.supportDeferred;
        }
        return Promise.resolve({ supported: FakeAudioDecoder.supported });
    }

    configure(): void {
        this.state = "configured";
    }

    decode(): void {
        this.decodedCount++;
    }

    flush(): Promise<void> {
        return new Promise((resolve, reject) => {
            this.flushDeferred.push({ resolve, reject });
        });
    }

    reset(): void {
        this.state = "unconfigured";
    }

    close(): void {
        this.state = "closed";
    }
}

class FakeEncodedAudioChunk {
    readonly init: unknown;
    constructor(init: unknown) {
        this.init = init;
    }
}

class FakeWebSocket {
    static readonly OPEN = 1;
    static readonly CLOSED = 3;
    static instances: FakeWebSocket[] = [];

    readonly url: string;
    binaryType = "blob";
    readyState = FakeWebSocket.OPEN;
    sent: string[] = [];
    closed = false;
    listeners = new Map<string, Set<(ev: unknown) => void>>();

    constructor(url: string) {
        this.url = url;
        FakeWebSocket.instances.push(this);
    }

    addEventListener(type: string, fn: (ev: unknown) => void): void {
        let set = this.listeners.get(type);
        if (!set) {
            set = new Set();
            this.listeners.set(type, set);
        }
        set.add(fn);
    }

    send(payload: string): void {
        this.sent.push(payload);
    }

    close(): void {
        this.closed = true;
        this.readyState = FakeWebSocket.CLOSED;
    }

    emit(type: string, ev: unknown = {}): void {
        for (const fn of this.listeners.get(type) ?? []) {
            fn(ev);
        }
    }
}

interface FakeWindowEnv {
    AudioContext: new () => FakeAudioContext;
    location: { hash: string };
    listeners: Map<string, Set<() => void>>;
    addEventListener: (type: string, fn: () => void) => void;
    removeEventListener: (type: string, fn: () => void) => void;
    dispatch: (type: string) => void;
    obsstudio?: {
        onActiveChange?: (active: boolean) => void;
        onVisibilityChange?: (visible: boolean) => void;
    };
}

interface FakeDocumentEnv {
    visibilityState: "visible" | "hidden";
    listeners: Map<string, Set<() => void>>;
    addEventListener: (type: string, fn: () => void) => void;
    removeEventListener: (type: string, fn: () => void) => void;
}

describe("OverlayAudioEngine & OverlayClient runtime invariants", () => {
    let lastAudioCtx: FakeAudioContext | null = null;
    let fakeWindow: FakeWindowEnv;
    let fakeDocument: FakeDocumentEnv;

    const origWindow = Reflect.get(globalThis, "window");
    const origDocument = Reflect.get(globalThis, "document");
    const origWebSocket = Reflect.get(globalThis, "WebSocket");
    const origAudioDecoder = Reflect.get(globalThis, "AudioDecoder");
    const origEncodedAudioChunk = Reflect.get(globalThis, "EncodedAudioChunk");

    beforeEach(() => {
        vi.useFakeTimers();
        lastAudioCtx = null;
        FakeAudioDecoder.supported = true;
        FakeAudioDecoder.supportDeferred = null;
        FakeAudioDecoder.instances = [];
        FakeWebSocket.instances = [];

        const winListeners = new Map<string, Set<() => void>>();
        fakeWindow = {
            AudioContext: class extends FakeAudioContext {
                constructor() {
                    super();
                    lastAudioCtx = this;
                }
            },
            location: { hash: "#obs_token_0123456789abcdef" },
            listeners: winListeners,
            addEventListener(type, fn) {
                let set = winListeners.get(type);
                if (!set) {
                    set = new Set();
                    winListeners.set(type, set);
                }
                set.add(fn);
            },
            removeEventListener(type, fn) {
                winListeners.get(type)?.delete(fn);
            },
            dispatch(type) {
                for (const fn of winListeners.get(type) ?? []) {
                    fn();
                }
            },
            obsstudio: {},
        };

        const docListeners = new Map<string, Set<() => void>>();
        fakeDocument = {
            visibilityState: "visible",
            listeners: docListeners,
            addEventListener(type, fn) {
                let set = docListeners.get(type);
                if (!set) {
                    set = new Set();
                    docListeners.set(type, set);
                }
                set.add(fn);
            },
            removeEventListener(type, fn) {
                docListeners.get(type)?.delete(fn);
            },
        };

        Reflect.set(globalThis, "window", fakeWindow);
        Reflect.set(globalThis, "document", fakeDocument);
        Reflect.set(globalThis, "WebSocket", FakeWebSocket);
        Reflect.set(globalThis, "AudioDecoder", FakeAudioDecoder);
        Reflect.set(globalThis, "EncodedAudioChunk", FakeEncodedAudioChunk);
    });

    afterEach(() => {
        vi.useRealTimers();
        Reflect.set(globalThis, "window", origWindow);
        Reflect.set(globalThis, "document", origDocument);
        Reflect.set(globalThis, "WebSocket", origWebSocket);
        Reflect.set(globalThis, "AudioDecoder", origAudioDecoder);
        Reflect.set(globalThis, "EncodedAudioChunk", origEncodedAudioChunk);
    });

    test("H1: suspended AudioContext drops audio immediately without hanging await ctx.resume()", async () => {
        const autoplayEvents: boolean[] = [];
        const engine = new OverlayAudioEngine({
            onAutoplayStateChange: (blocked) => autoplayEvents.push(blocked),
        });
        await engine.init();
        expect(lastAudioCtx).not.toBeNull();
        lastAudioCtx!.state = "suspended";

        // Ogg path must return immediately without awaiting resume() or queuing sources.
        const ogg = new Uint8Array(new ArrayBuffer(8));
        ogg.set([0x4f, 0x67, 0x67, 0x53, 0, 2, 0, 0]);
        await engine.playOggOpusUtterance(1, ogg);

        expect(lastAudioCtx!.resumeCalls).toBe(0);
        expect(lastAudioCtx!.decodeDeferred).toHaveLength(0);
        expect(lastAudioCtx!.sources).toHaveLength(0);
        expect(autoplayEvents.at(-1)).toBe(true);

        // Clicking unlock resumes cleanly and clears autoplay banner.
        const unlocked = await engine.unlockAudio();
        expect(unlocked).toBe(true);
        expect(lastAudioCtx!.resumeCalls).toBe(1);
        expect(autoplayEvents.at(-1)).toBe(false);
        engine.dispose();
    });

    test("H2 & M4: isolates per-utterance WebCodecs decoders, closes AudioData on throw, and downgrades on runtime error", async () => {
        const runtimeErrors = vi.fn();
        const engine = new OverlayAudioEngine({
            onWebCodecsRuntimeError: runtimeErrors,
        });
        await engine.init();

        const pkt = new Uint8Array(new ArrayBuffer(3));
        pkt.set([0xf8, 0xff, 0xfe]);

        engine.startUtterance(1, 100, "opus");
        engine.feedRawOpusBatch(1, 0, [pkt]);
        engine.finishUtterance(1);

        engine.startUtterance(2, 50, "opus");
        engine.feedRawOpusBatch(2, 0, [pkt]);

        expect(FakeAudioDecoder.instances).toHaveLength(2);
        const dec1 = FakeAudioDecoder.instances[0]!;
        const dec2 = FakeAudioDecoder.instances[1]!;

        // Cancelling utterance 1 closes ONLY dec1 and leaves dec2 configured.
        engine.cancelUtterance(1);
        expect(dec1.state).toBe("closed");
        expect(dec2.state).toBe("configured");

        // Rejecting dec1's pending flush must NOT disturb dec2.
        dec1.flushDeferred[0]?.reject(new Error("AbortError"));
        await Promise.resolve();
        await Promise.resolve();
        expect(dec2.state).toBe("configured");

        // If copyTo throws on dec2, AudioData.close() MUST still run and runtime error callback fires.
        const closeSpy = vi.fn();
        dec2.output({
            numberOfFrames: 960,
            sampleRate: 48_000,
            numberOfChannels: 1,
            format: "unknown-format",
            copyTo() {
                throw new Error("NotSupportedError");
            },
            close: closeSpy,
        });
        expect(closeSpy).toHaveBeenCalledTimes(1);
        expect(runtimeErrors).toHaveBeenCalledTimes(1);
        engine.dispose();
    });

    test("M1 & H4: global cancelUtterance aborts in-flight decodeAudioData and dispose removes statechange listener", async () => {
        const autoplayEvents: boolean[] = [];
        const engine = new OverlayAudioEngine({
            onAutoplayStateChange: (blocked) => autoplayEvents.push(blocked),
        });
        await engine.init();
        const ogg = new Uint8Array(new ArrayBuffer(4));
        ogg.set([1, 2, 3, 4]);

        const decodePromise = engine.playOggOpusUtterance(5, ogg);
        expect(lastAudioCtx!.decodeDeferred).toHaveLength(1);

        // Global cancel (e.g. leader_state: false) increments epoch before decode finishes.
        engine.cancelUtterance();
        lastAudioCtx!.decodeDeferred[0]?.resolve({
            duration: 1.2,
            sampleRate: 48_000,
            copyToChannel: vi.fn(),
        });
        await decodePromise;
        expect(lastAudioCtx!.sources).toHaveLength(0);

        const countBeforeDispose = autoplayEvents.length;
        engine.dispose();
        expect(autoplayEvents.length).toBe(countBeforeDispose);
        expect(lastAudioCtx!.listeners.get("statechange")?.size ?? 0).toBe(0);
    });

    test("H4: OverlayClient start() vs dispose() race registers no listeners or sockets", async () => {
        let resolveSupport!: (v: { supported: boolean }) => void;
        FakeAudioDecoder.supportDeferred = new Promise((r) => {
            resolveSupport = r;
        });

        const states: OverlayViewState[] = [];
        const client = new OverlayClient("wss://api.example.com/v1/obs/ws", (s) => states.push(s));
        const startPromise = client.start();
        client.dispose();

        resolveSupport({ supported: true });
        await startPromise;

        expect(FakeWebSocket.instances).toHaveLength(0);
        expect(fakeWindow.listeners.get("hashchange")?.size ?? 0).toBe(0);
        expect(fakeDocument.listeners.get("visibilitychange")?.size ?? 0).toBe(0);
        expect(states).toHaveLength(0);
    });

    test("M2, M3 & M6: hashchange resets session state, terminal close codes stop reconnecting, and ack waits for playback end", async () => {
        const states: OverlayViewState[] = [];
        const client = new OverlayClient("wss://api.example.com/v1/obs/ws", (s) => states.push(s));
        await client.start();

        expect(FakeWebSocket.instances).toHaveLength(1);
        const ws1 = FakeWebSocket.instances[0]!;
        ws1.emit("open");
        expect(JSON.parse(ws1.sent[0]!)).toMatchObject({
            type: "auth",
            token: "obs_token_0123456789abcdef",
            last_ack_seq: 0,
        });

        // Ready with next_seq=1 must NOT block ACK for seq=1 (M6).
        ws1.emit("message", {
            data: JSON.stringify({
                type: "ready",
                session_id: "sess_1",
                resumed: false,
                audible_leader: true,
                next_seq: 1,
            }),
        });
        ws1.emit("message", {
            data: JSON.stringify({
                type: "utterance_start",
                seq: 1,
                volume_pct: 100,
                codec: "ogg_opus",
                sample_rate: 48000,
                caption: "テスト発話",
                credit_label: "VOICEVOX:ずんだもん",
            }),
        });

        // Feed Ogg binary frame (kind=0x02) + utterance_end; ACK must wait until playback finishes.
        const oggFrame = new ArrayBuffer(17 + 4);
        const dv = new DataView(oggFrame);
        dv.setUint8(0, 0x02);
        dv.setUint32(5, 1, false);
        dv.setUint32(9, 10, false);
        dv.setUint32(13, 4, false);
        ws1.emit("message", { data: oggFrame });
        ws1.emit("message", {
            data: JSON.stringify({ type: "utterance_end", seq: 1, total_frames: 10 }),
        });

        // Before decode+playback finishes, no ack sent yet.
        expect(ws1.sent.filter((s) => s.includes('"type":"ack"'))).toHaveLength(0);

        lastAudioCtx!.decodeDeferred[0]?.resolve({
            duration: 0.5,
            sampleRate: 48_000,
            copyToChannel: vi.fn(),
        });
        await Promise.resolve();
        await Promise.resolve();
        expect(lastAudioCtx!.sources).toHaveLength(1);
        lastAudioCtx!.sources[0]?.onended?.();
        expect(ws1.sent.filter((s) => s.includes('"type":"ack"'))).toHaveLength(1);

        // Handoff close 4000 schedules reconnect, then hashchange clears stale reconnect timer & state (M2).
        ws1.emit("close", { code: CLOSE_CODE_HANDOFF });
        fakeWindow.location.hash = "#obs_token_fedcba9876543210";
        fakeWindow.dispatch("hashchange");

        expect(FakeWebSocket.instances).toHaveLength(2);
        const ws2 = FakeWebSocket.instances[1]!;
        ws2.emit("open");
        expect(JSON.parse(ws2.sent[0]!)).toMatchObject({
            type: "auth",
            token: "obs_token_fedcba9876543210",
            last_ack_seq: 0,
        });
        expect(states.at(-1)?.captionText).toBe("");

        // Terminal close codes 4008 / 4010 / 4001 stop reconnecting (M3).
        ws2.emit("close", { code: CLOSE_CODE_TOO_MANY_CONNECTIONS });
        expect(states.at(-1)?.status).toBe("too_many_connections");
        vi.advanceTimersByTime(60_000);
        expect(FakeWebSocket.instances).toHaveLength(2);

        // Switch token again and verify 4010 & 4001.
        fakeWindow.location.hash = "#obs_token_1111222233334444";
        fakeWindow.dispatch("hashchange");
        FakeWebSocket.instances[2]!.emit("close", { code: CLOSE_CODE_SESSION_CLOSED });
        expect(states.at(-1)?.status).toBe("session_closed");
        vi.advanceTimersByTime(60_000);
        expect(FakeWebSocket.instances).toHaveLength(3);

        fakeWindow.location.hash = "#obs_token_5555666677778888";
        fakeWindow.dispatch("hashchange");
        FakeWebSocket.instances[3]!.emit("close", { code: CLOSE_CODE_UNAUTHORIZED });
        expect(states.at(-1)?.status).toBe("unauthorized");
        vi.advanceTimersByTime(60_000);
        expect(FakeWebSocket.instances).toHaveLength(4);

        client.dispose();
    });

    test("FE-01 & F-PERF-3: WebCodecs holds ACK until decoder.flush() settles, reuses one GainNode per utterance, and schedules gaplessly", async () => {
        const finishedSeqs: number[] = [];
        const engine = new OverlayAudioEngine({
            onUtteranceFinished: (seq) => finishedSeqs.push(seq),
        });
        await engine.init();

        const pkt = new Uint8Array(new ArrayBuffer(3));
        pkt.set([0xf8, 0xff, 0xfe]);

        engine.startUtterance(10, 80, "opus");
        engine.feedRawOpusBatch(10, 0, [pkt, pkt]);
        const dec = FakeAudioDecoder.instances[0]!;

        const emitFrame = () => {
            dec.output({
                numberOfFrames: 960,
                sampleRate: 48_000,
                numberOfChannels: 1,
                format: "f32-planar",
                copyTo(dest) {
                    if (dest instanceof Float32Array) {
                        dest.fill(0.1);
                    }
                },
                close: vi.fn(),
            });
        };

        // Decode frame 1 (20ms at 48kHz -> 0.02s duration), start flushing, and finish frame 1 BEFORE flush settles.
        lastAudioCtx!.currentTime = 2.0;
        emitFrame();
        expect(lastAudioCtx!.sources).toHaveLength(1);
        expect(lastAudioCtx!.sources[0]!.startedAt).toBeCloseTo(2.02, 5);

        engine.finishUtterance(10);
        // Frame 1 ends while decoder.flush() is still pending — MUST NOT fire onUtteranceFinished yet!
        lastAudioCtx!.sources[0]!.onended?.();
        expect(finishedSeqs).toEqual([]);

        // Flush yields trailing frame 2, reusing the SAME per-utterance GainNode and scheduling gaplessly.
        lastAudioCtx!.currentTime = 2.035; // Slight clock drift behind nextPlayTime=2.04
        emitFrame();
        expect(lastAudioCtx!.sources).toHaveLength(2);
        // Gapless: nextPlayTime was 2.04 (> now 2.035), so frame 2 starts at 2.04 (NOT now + 0.02 = 2.055!).
        expect(lastAudioCtx!.sources[1]!.startedAt).toBeCloseTo(2.04, 5);
        // Only ONE GainNode was created for the entire utterance (F-PERF-3).
        expect(lastAudioCtx!.gains).toHaveLength(1);
        expect(lastAudioCtx!.gains[0]!.gain.value).toBeCloseTo(0.8, 5);

        // Flush settles while frame 2 is still playing -> still waiting on frame 2.
        dec.flushDeferred[0]?.resolve();
        await Promise.resolve();
        await Promise.resolve();
        expect(finishedSeqs).toEqual([]);

        // Once trailing frame 2 ends, utterance finishes and disconnects its GainNode.
        lastAudioCtx!.sources[1]!.onended?.();
        expect(finishedSeqs).toEqual([10]);
        expect(lastAudioCtx!.gains[0]!.disconnect).toHaveBeenCalledTimes(1);
        engine.dispose();
    });

    test("FE-02 & BLK-03: Ogg mid-decode suspend, decode error, and source.start() throw notify onUtteranceFinished strictly once", async () => {
        const finishedSeqs: number[] = [];
        const engine = new OverlayAudioEngine({
            onUtteranceFinished: (seq) => finishedSeqs.push(seq),
        });
        await engine.init();

        const ogg = new Uint8Array(new ArrayBuffer(8));
        ogg.set([0x4f, 0x67, 0x67, 0x53, 0, 2, 0, 0]);

        // Case 1: AudioContext becomes suspended mid-decode; finishUtterance arrives AFTER settle -> fires once.
        const p1 = engine.playOggOpusUtterance(21, ogg);
        lastAudioCtx!.state = "suspended";
        lastAudioCtx!.decodeDeferred[0]?.resolve({
            duration: 0.4,
            sampleRate: 48_000,
            copyToChannel: vi.fn(),
        });
        await p1;
        engine.finishUtterance(21);
        expect(finishedSeqs).toEqual([21]);

        // Case 2: decodeAudioData rejects; finishUtterance arrives BEFORE settle -> fires once and cleans state.
        lastAudioCtx!.state = "running";
        const p2 = engine.playOggOpusUtterance(22, ogg);
        engine.finishUtterance(22);
        lastAudioCtx!.decodeDeferred[1]?.reject(new Error("EncodingError"));
        await p2;
        engine.finishUtterance(22);
        expect(finishedSeqs).toEqual([21, 22]);

        // Case 3: AudioContext running, source.start() throws; finishUtterance arrives AFTER -> fires once.
        const origCreateBufferSource = lastAudioCtx!.createBufferSource.bind(lastAudioCtx!);
        lastAudioCtx!.createBufferSource = () => {
            const node = origCreateBufferSource();
            node.start = vi.fn(() => {
                throw new Error("InvalidStateError");
            });
            return node;
        };
        const p3 = engine.playOggOpusUtterance(23, ogg);
        lastAudioCtx!.decodeDeferred[2]?.resolve({
            duration: 0.4,
            sampleRate: 48_000,
            copyToChannel: vi.fn(),
        });
        await p3;
        engine.finishUtterance(23);
        expect(finishedSeqs).toEqual([21, 22, 23]);
        engine.dispose();
    });
});
