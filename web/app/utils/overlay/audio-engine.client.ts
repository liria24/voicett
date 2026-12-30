import {
    buildOpusHeadMono24k,
    OPUS_FRAME_DURATION_US,
    OPUS_OUTPUT_SAMPLE_RATE,
    volumePercentToGain,
} from "./protocol";

interface WebCodecsAudioDataLike {
    readonly numberOfFrames: number;
    readonly sampleRate: number;
    readonly numberOfChannels: number;
    readonly format: string | null;
    copyTo(destination: ArrayBufferView, options: { planeIndex: number; format?: string }): void;
    close(): void;
}

interface WebCodecsEncodedChunkCtor {
    new (init: {
        type: "key" | "delta";
        timestamp: number;
        duration?: number;
        data: BufferSource;
    }): unknown;
}

interface WebCodecsAudioDecoderLike {
    readonly state: "unconfigured" | "configured" | "closed";
    configure(config: {
        codec: string;
        sampleRate: number;
        numberOfChannels: number;
        description: BufferSource;
    }): void;
    decode(chunk: unknown): void;
    flush(): Promise<void>;
    reset(): void;
    close(): void;
}

interface WebCodecsAudioDecoderCtor {
    new (init: {
        output: (data: WebCodecsAudioDataLike) => void;
        error: (err: DOMException) => void;
    }): WebCodecsAudioDecoderLike;
    isConfigSupported(config: {
        codec: string;
        sampleRate: number;
        numberOfChannels: number;
        description: BufferSource;
    }): Promise<{ supported?: boolean }>;
}

const MAX_CONCURRENT_DECODERS = 4;
const MAX_TRACKED_SEQS = 64;

function getWebCodecsConstructors(): {
    AudioDecoderCtor: WebCodecsAudioDecoderCtor;
    EncodedAudioChunkCtor: WebCodecsEncodedChunkCtor;
} | null {
    if (typeof globalThis === "undefined") {
        return null;
    }
    const g = globalThis as {
        AudioDecoder?: WebCodecsAudioDecoderCtor;
        EncodedAudioChunk?: WebCodecsEncodedChunkCtor;
    };
    if (typeof g.AudioDecoder !== "function" || typeof g.EncodedAudioChunk !== "function") {
        return null;
    }
    return {
        AudioDecoderCtor: g.AudioDecoder,
        EncodedAudioChunkCtor: g.EncodedAudioChunk,
    };
}

/**
 * Verifies WebCodecs Opus support with the exact 19-byte RFC 7845 OpusHead (`pre_skip=312`,
 * `input_sample_rate=24000`, `sampleRate=48000`, mono) before selecting the Primary path (C7).
 */
export async function detectWebCodecsOpusSupport(): Promise<boolean> {
    const ctors = getWebCodecsConstructors();
    if (!ctors) {
        return false;
    }
    try {
        const res = await ctors.AudioDecoderCtor.isConfigSupported({
            codec: "opus",
            sampleRate: OPUS_OUTPUT_SAMPLE_RATE,
            numberOfChannels: 1,
            description: buildOpusHeadMono24k(),
        });
        return res.supported === true;
    } catch {
        return false;
    }
}

/**
 * Extracts channel 0 float32 PCM from WebCodecs `AudioData`, supporting `f32-planar` as well as
 * native `f32`, `s16-planar`, `s16`, `u8-planar`, and `u8` layouts for older CEF builds.
 */
function extractMonoFloat32(audioData: WebCodecsAudioDataLike): Float32Array<ArrayBuffer> | null {
    const frames = audioData.numberOfFrames;
    if (frames <= 0) {
        return null;
    }
    const channels = Math.max(1, audioData.numberOfChannels || 1);
    const format = audioData.format ?? "f32-planar";

    // Fast path: request f32-planar directly when supported.
    if (format === "f32-planar") {
        const pcm = new Float32Array(new ArrayBuffer(frames * 4));
        audioData.copyTo(pcm, { planeIndex: 0, format: "f32-planar" });
        return pcm;
    }

    try {
        const pcm = new Float32Array(new ArrayBuffer(frames * 4));
        audioData.copyTo(pcm, { planeIndex: 0, format: "f32-planar" });
        return pcm;
    } catch {
        // Format conversion is optional in W3C WebCodecs; read native sample layout.
    }

    const out = new Float32Array(new ArrayBuffer(frames * 4));
    if (format === "f32") {
        const interleaved = new Float32Array(new ArrayBuffer(frames * channels * 4));
        audioData.copyTo(interleaved, { planeIndex: 0 });
        for (let i = 0; i < frames; i++) {
            out[i] = interleaved[i * channels] ?? 0;
        }
        return out;
    }
    if (format === "s16-planar") {
        const src = new Int16Array(new ArrayBuffer(frames * 2));
        audioData.copyTo(src, { planeIndex: 0 });
        for (let i = 0; i < frames; i++) {
            out[i] = (src[i] ?? 0) / 32768;
        }
        return out;
    }
    if (format === "s16") {
        const src = new Int16Array(new ArrayBuffer(frames * channels * 2));
        audioData.copyTo(src, { planeIndex: 0 });
        for (let i = 0; i < frames; i++) {
            out[i] = (src[i * channels] ?? 0) / 32768;
        }
        return out;
    }
    if (format === "u8-planar" || format === "u8") {
        const stride = format === "u8" ? channels : 1;
        const src = new Uint8Array(new ArrayBuffer(frames * stride));
        audioData.copyTo(src, { planeIndex: 0 });
        for (let i = 0; i < frames; i++) {
            out[i] = ((src[i * stride] ?? 128) - 128) / 128;
        }
        return out;
    }
    return null;
}

interface ScheduledSource {
    seq: number;
    node: AudioBufferSourceNode;
    gain: GainNode;
    endAt: number;
    cancelled: boolean;
}

export interface OverlayAudioEngineCallbacks {
    onAutoplayStateChange?: (blocked: boolean) => void;
    onUtteranceFinished?: (seq: number) => void;
    onWebCodecsRuntimeError?: () => void;
}

/**
 * Browser-only Web Audio + WebCodecs playback engine for OBS Browser Source overlays.
 * - Primary: isolated per-utterance WebCodecs `AudioDecoder` with RFC 7845 `OpusHead`
 * - Fallback: whole-utterance RFC 7845 Ogg Opus via `AudioContext.decodeAudioData()` (0 click noise)
 * - Volume: per-utterance `GainNode` (0 server rescale CPU, 0 cross-utterance gain click)
 */
export class OverlayAudioEngine {
    private audioCtx: AudioContext | null = null;
    private webCodecsEnabled = false;
    private nextPlayTime = 0;
    private cancelAllEpoch = 0;
    private decoders = new Map<number, WebCodecsAudioDecoderLike>();
    private utteranceGains = new Map<number, number>();
    private utteranceDecodeEnded = new Set<number>();
    private pendingOggDecodes = new Set<number>();
    private cancelledSeqs = new Set<number>();
    private finishedSeqs = new Set<number>();
    private utteranceGainNodes = new Map<number, GainNode>();
    private activeSources: ScheduledSource[] = [];
    private disposed = false;
    private readonly callbacks: OverlayAudioEngineCallbacks;

    private readonly handleAudioStateChange = (): void => {
        if (this.disposed) {
            return;
        }
        this.callbacks.onAutoplayStateChange?.(this.isAutoplayBlocked());
    };

    constructor(callbacks: OverlayAudioEngineCallbacks = {}) {
        this.callbacks = callbacks;
    }

    async init(): Promise<{ webcodecs: boolean; autoplayBlocked: boolean }> {
        const supported = await detectWebCodecsOpusSupport();
        if (this.disposed) {
            return { webcodecs: false, autoplayBlocked: false };
        }
        this.webCodecsEnabled = supported;
        this.ensureAudioContext();
        const blocked = this.isAutoplayBlocked();
        if (!this.disposed) {
            this.callbacks.onAutoplayStateChange?.(blocked);
        }
        return { webcodecs: this.webCodecsEnabled, autoplayBlocked: blocked };
    }

    isAutoplayBlocked(): boolean {
        return this.audioCtx !== null && this.audioCtx.state === "suspended";
    }

    async unlockAudio(): Promise<boolean> {
        if (this.disposed) {
            return false;
        }
        const ctx = this.ensureAudioContext();
        if (!ctx) {
            return false;
        }
        try {
            if (ctx.state === "suspended") {
                await ctx.resume();
            }
        } catch {
            // Browser blocked resume outside user gesture.
        }
        if (this.disposed) {
            return false;
        }
        if (ctx.state === "running") {
            this.nextPlayTime = Math.max(this.nextPlayTime, ctx.currentTime);
        }
        const blocked = this.isAutoplayBlocked();
        this.callbacks.onAutoplayStateChange?.(blocked);
        return !blocked;
    }

    startUtterance(
        seq: number,
        volumePct: number,
        codec: "opus" | "ogg_opus" | "caption_only",
    ): void {
        if (this.disposed || codec === "caption_only") {
            return;
        }
        this.cancelledSeqs.delete(seq);
        this.finishedSeqs.delete(seq);
        this.utteranceDecodeEnded.delete(seq);
        this.recordUtteranceGain(seq, volumePercentToGain(volumePct));

        const ctx = this.ensureAudioContext();
        const blocked = ctx !== null && ctx.state === "suspended";
        this.callbacks.onAutoplayStateChange?.(blocked);
        if (blocked) {
            return;
        }

        if (codec === "opus" && this.webCodecsEnabled) {
            this.getOrCreateDecoder(seq);
        }
    }

    feedRawOpusBatch(
        utteranceSeq: number,
        firstFrameSeq: number,
        packets: Uint8Array<ArrayBuffer>[],
    ): void {
        if (this.disposed || !this.webCodecsEnabled || this.cancelledSeqs.has(utteranceSeq)) {
            return;
        }
        const ctx = this.ensureAudioContext();
        if (!ctx) {
            return;
        }
        if (ctx.state === "suspended") {
            // Never queue or decode stale audio while AudioContext is suspended (H1).
            this.callbacks.onAutoplayStateChange?.(true);
            return;
        }
        const ctors = getWebCodecsConstructors();
        if (!ctors) {
            return;
        }
        const decoder = this.getOrCreateDecoder(utteranceSeq);
        if (!decoder) {
            return;
        }
        for (let i = 0; i < packets.length; i++) {
            const pkt = packets[i];
            if (!pkt || pkt.byteLength === 0) {
                continue;
            }
            try {
                const chunk = new ctors.EncodedAudioChunkCtor({
                    type: "key",
                    timestamp: (firstFrameSeq + i) * OPUS_FRAME_DURATION_US,
                    duration: OPUS_FRAME_DURATION_US,
                    data: pkt,
                });
                decoder.decode(chunk);
            } catch {
                this.closeAndDeleteDecoder(utteranceSeq, decoder);
                this.handleWebCodecsFailure();
                return;
            }
        }
    }

    async playOggOpusUtterance(
        utteranceSeq: number,
        oggBytes: Uint8Array<ArrayBuffer>,
    ): Promise<void> {
        if (this.disposed || this.cancelledSeqs.has(utteranceSeq) || oggBytes.byteLength === 0) {
            return;
        }
        const ctx = this.ensureAudioContext();
        if (!ctx) {
            return;
        }
        if (ctx.state === "suspended") {
            // Never await ctx.resume() without a user gesture — Chromium/CEF leaves it pending forever.
            this.callbacks.onAutoplayStateChange?.(true);
            return;
        }
        const epoch = this.cancelAllEpoch;
        this.pendingOggDecodes.add(utteranceSeq);
        try {
            const copy = new ArrayBuffer(oggBytes.byteLength);
            new Uint8Array(copy).set(oggBytes);
            const audioBuffer = await ctx.decodeAudioData(copy);
            if (
                this.disposed ||
                epoch !== this.cancelAllEpoch ||
                this.cancelledSeqs.has(utteranceSeq)
            ) {
                return;
            }
            if (this.isAutoplayBlocked()) {
                this.emitUtteranceFinished(utteranceSeq);
                return;
            }
            this.scheduleAudioBuffer(utteranceSeq, audioBuffer, true);
        } catch {
            // Drop undecodable blob without crashing the overlay.
            if (
                !this.disposed &&
                epoch === this.cancelAllEpoch &&
                !this.cancelledSeqs.has(utteranceSeq)
            ) {
                this.emitUtteranceFinished(utteranceSeq);
            }
        } finally {
            this.pendingOggDecodes.delete(utteranceSeq);
        }
    }

    finishUtterance(seq: number): void {
        if (this.disposed || this.cancelledSeqs.has(seq) || this.finishedSeqs.has(seq)) {
            return;
        }
        const decoder = this.decoders.get(seq);
        if (decoder && decoder.state === "configured") {
            const epoch = this.cancelAllEpoch;
            void decoder
                .flush()
                .catch(() => {
                    // Expected AbortError when cancelled mid-flush; handled by epoch/identity guard.
                })
                .finally(() => {
                    this.closeAndDeleteDecoder(seq, decoder);
                    if (
                        this.disposed ||
                        epoch !== this.cancelAllEpoch ||
                        this.cancelledSeqs.has(seq)
                    ) {
                        this.cleanupUtteranceGainNode(seq);
                        return;
                    }
                    // Mark decode ended ONLY after flush() resolves so earlier frames' onended
                    // callbacks cannot prematurely fire onUtteranceFinished / ACK before trailing
                    // flushed frames are decoded and scheduled (FE-01).
                    this.utteranceDecodeEnded.add(seq);
                    if (!this.hasActiveSourcesFor(seq)) {
                        this.emitUtteranceFinished(seq);
                    }
                });
            return;
        }

        this.utteranceDecodeEnded.add(seq);
        if (!this.pendingOggDecodes.has(seq) && !this.hasActiveSourcesFor(seq)) {
            this.emitUtteranceFinished(seq);
        }
    }

    cancelUtterance(seq?: number): void {
        if (seq === undefined) {
            this.cancelAllEpoch++;
            this.utteranceDecodeEnded.clear();
            this.finishedSeqs.clear();
            for (const [key, dec] of this.decoders.entries()) {
                this.closeAndDeleteDecoder(key, dec);
            }
            for (const key of Array.from(this.utteranceGainNodes.keys())) {
                this.cleanupUtteranceGainNode(key);
            }
        } else {
            this.cancelledSeqs.add(seq);
            if (this.cancelledSeqs.size > MAX_TRACKED_SEQS) {
                const oldest = this.cancelledSeqs.values().next().value;
                if (oldest !== undefined) {
                    this.cancelledSeqs.delete(oldest);
                }
            }
            this.finishedSeqs.delete(seq);
            this.utteranceDecodeEnded.delete(seq);
            const dec = this.decoders.get(seq);
            if (dec) {
                this.closeAndDeleteDecoder(seq, dec);
            }
            this.cleanupUtteranceGainNode(seq);
        }

        const remaining: ScheduledSource[] = [];
        for (const item of this.activeSources) {
            if (seq === undefined || item.seq === seq) {
                item.cancelled = true;
                try {
                    item.node.stop();
                    item.node.disconnect();
                } catch {
                    // Already stopped.
                }
            } else {
                remaining.push(item);
            }
        }
        this.activeSources = remaining;

        if (this.audioCtx) {
            let maxEnd = this.audioCtx.currentTime;
            for (const item of remaining) {
                if (item.endAt > maxEnd) {
                    maxEnd = item.endAt;
                }
            }
            this.nextPlayTime = maxEnd;
        }
    }

    dispose(): void {
        this.disposed = true;
        this.cancelUtterance();
        if (this.audioCtx) {
            this.audioCtx.removeEventListener("statechange", this.handleAudioStateChange);
            void this.audioCtx.close().catch(() => undefined);
            this.audioCtx = null;
        }
        this.utteranceGains.clear();
        this.utteranceGainNodes.clear();
        this.pendingOggDecodes.clear();
        this.finishedSeqs.clear();
    }

    private emitUtteranceFinished(seq: number): void {
        this.utteranceDecodeEnded.delete(seq);
        this.cleanupUtteranceGainNode(seq);
        if (this.disposed || this.cancelledSeqs.has(seq) || this.finishedSeqs.has(seq)) {
            return;
        }
        this.finishedSeqs.add(seq);
        if (this.finishedSeqs.size > MAX_TRACKED_SEQS) {
            const oldest = this.finishedSeqs.values().next().value;
            if (oldest !== undefined) {
                this.finishedSeqs.delete(oldest);
            }
        }
        this.callbacks.onUtteranceFinished?.(seq);
    }

    private hasActiveSourcesFor(seq: number): boolean {
        return this.activeSources.some((item) => item.seq === seq && !item.cancelled);
    }

    private getOrCreateUtteranceGainNode(seq: number, ctx: AudioContext): GainNode {
        const existing = this.utteranceGainNodes.get(seq);
        if (existing) {
            return existing;
        }
        const gainNode = ctx.createGain();
        gainNode.gain.value = this.utteranceGains.get(seq) ?? 1;
        gainNode.connect(ctx.destination);
        this.utteranceGainNodes.set(seq, gainNode);
        return gainNode;
    }

    private cleanupUtteranceGainNode(seq: number): void {
        const gainNode = this.utteranceGainNodes.get(seq);
        if (!gainNode) {
            return;
        }
        this.utteranceGainNodes.delete(seq);
        try {
            gainNode.disconnect();
        } catch {
            // Already disconnected.
        }
    }

    private recordUtteranceGain(seq: number, gain: number): void {
        this.utteranceGains.set(seq, gain);
        if (this.utteranceGains.size > MAX_TRACKED_SEQS) {
            const oldest = this.utteranceGains.keys().next().value;
            if (oldest !== undefined) {
                this.utteranceGains.delete(oldest);
            }
        }
    }

    private ensureAudioContext(): AudioContext | null {
        if (this.disposed || typeof window === "undefined") {
            return null;
        }
        if (this.audioCtx) {
            return this.audioCtx;
        }
        const AudioContextCtor = window.AudioContext;
        if (typeof AudioContextCtor !== "function") {
            return null;
        }
        let ctx: AudioContext;
        try {
            ctx = new AudioContextCtor({ sampleRate: OPUS_OUTPUT_SAMPLE_RATE });
        } catch {
            try {
                ctx = new AudioContextCtor();
            } catch {
                return null;
            }
        }
        ctx.addEventListener("statechange", this.handleAudioStateChange);
        this.audioCtx = ctx;
        return ctx;
    }

    private getOrCreateDecoder(seq: number): WebCodecsAudioDecoderLike | null {
        if (this.disposed || !this.webCodecsEnabled) {
            return null;
        }
        const existing = this.decoders.get(seq);
        if (existing && existing.state !== "closed") {
            return existing;
        }
        const ctors = getWebCodecsConstructors();
        if (!ctors) {
            return null;
        }

        // Bound concurrent per-utterance decoders so stale flushers cannot accumulate.
        while (this.decoders.size >= MAX_CONCURRENT_DECODERS) {
            const oldestEntry = this.decoders.entries().next().value;
            if (!oldestEntry) {
                break;
            }
            this.closeAndDeleteDecoder(oldestEntry[0], oldestEntry[1]);
        }

        const epoch = this.cancelAllEpoch;
        try {
            const decoder = new ctors.AudioDecoderCtor({
                output: (audioData) => this.handleDecodedAudioData(seq, epoch, audioData),
                error: () => {
                    this.closeAndDeleteDecoder(seq, decoder);
                    this.handleWebCodecsFailure();
                },
            });
            decoder.configure({
                codec: "opus",
                sampleRate: OPUS_OUTPUT_SAMPLE_RATE,
                numberOfChannels: 1,
                description: buildOpusHeadMono24k(),
            });
            this.decoders.set(seq, decoder);
            return decoder;
        } catch {
            this.handleWebCodecsFailure();
            return null;
        }
    }

    private closeAndDeleteDecoder(seq: number, target: WebCodecsAudioDecoderLike): void {
        if (this.decoders.get(seq) === target) {
            this.decoders.delete(seq);
        }
        try {
            if (target.state !== "closed") {
                target.close();
            }
        } catch {
            // Ignore close errors on teardown/abort.
        }
    }

    private handleWebCodecsFailure(): void {
        if (this.disposed || !this.webCodecsEnabled) {
            return;
        }
        this.webCodecsEnabled = false;
        for (const [key, dec] of this.decoders.entries()) {
            this.closeAndDeleteDecoder(key, dec);
        }
        this.callbacks.onWebCodecsRuntimeError?.();
    }

    private handleDecodedAudioData(
        seq: number,
        epoch: number,
        audioData: WebCodecsAudioDataLike,
    ): void {
        try {
            if (this.disposed || epoch !== this.cancelAllEpoch || this.cancelledSeqs.has(seq)) {
                return;
            }
            const ctx = this.ensureAudioContext();
            if (!ctx || audioData.numberOfFrames <= 0) {
                return;
            }
            if (ctx.state === "suspended") {
                this.callbacks.onAutoplayStateChange?.(true);
                return;
            }
            const pcm = extractMonoFloat32(audioData);
            if (!pcm) {
                this.handleWebCodecsFailure();
                return;
            }
            const buffer = ctx.createBuffer(
                1,
                pcm.length,
                audioData.sampleRate || OPUS_OUTPUT_SAMPLE_RATE,
            );
            buffer.copyToChannel(pcm, 0);
            this.scheduleAudioBuffer(seq, buffer, false);
        } catch {
            this.handleWebCodecsFailure();
        } finally {
            audioData.close();
        }
    }

    private scheduleAudioBuffer(
        seq: number,
        buffer: AudioBuffer,
        isSingleUtteranceBuffer: boolean,
    ): void {
        if (this.disposed || !this.audioCtx || this.audioCtx.state === "suspended") {
            return;
        }
        const now = this.audioCtx.currentTime;
        // Apply 20ms lead-in ONLY when starting from idle/underrun so contiguous 20ms frames
        // chain seamlessly without injecting 20ms silence gaps on minor scheduling jitter.
        const startAt = this.nextPlayTime > now ? this.nextPlayTime : now + 0.02;
        const endAt = startAt + buffer.duration;
        this.nextPlayTime = endAt;

        const gainNode = this.getOrCreateUtteranceGainNode(seq, this.audioCtx);

        const source = this.audioCtx.createBufferSource();
        source.buffer = buffer;
        source.connect(gainNode);

        const entry: ScheduledSource = {
            seq,
            node: source,
            gain: gainNode,
            endAt,
            cancelled: false,
        };
        this.activeSources.push(entry);
        source.onended = () => {
            const idx = this.activeSources.indexOf(entry);
            if (idx >= 0) {
                this.activeSources.splice(idx, 1);
            }
            try {
                source.disconnect();
            } catch {
                // Already disconnected.
            }
            if (entry.cancelled || this.disposed || this.cancelledSeqs.has(seq)) {
                if (!this.hasActiveSourcesFor(seq)) {
                    this.cleanupUtteranceGainNode(seq);
                }
                return;
            }
            const done =
                isSingleUtteranceBuffer ||
                (this.utteranceDecodeEnded.has(seq) && !this.hasActiveSourcesFor(seq));
            if (done) {
                this.emitUtteranceFinished(seq);
            }
        };

        try {
            source.start(startAt);
        } catch {
            entry.cancelled = true;
            const idx = this.activeSources.indexOf(entry);
            if (idx >= 0) {
                this.activeSources.splice(idx, 1);
            }
            try {
                source.disconnect();
            } catch {
                // Ignore cleanup error.
            }
            const done =
                isSingleUtteranceBuffer ||
                (this.utteranceDecodeEnded.has(seq) && !this.hasActiveSourcesFor(seq));
            if (done) {
                this.emitUtteranceFinished(seq);
            }
        }
    }
}
