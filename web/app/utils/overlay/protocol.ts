export { deriveObsWsUrl } from "../../../shared/utils/overlay-url";

export const OPUS_OUTPUT_SAMPLE_RATE = 48_000;
export const OPUS_INPUT_SAMPLE_RATE = 24_000;
export const OPUS_PRE_SKIP_48K = 312;
export const OPUS_FRAME_DURATION_US = 20_000;

export const BINARY_KIND_RAW_OPUS_BATCH = 0x01;
export const BINARY_KIND_OGG_OPUS_UTTERANCE = 0x02;

export const CLOSE_CODE_HANDOFF = 4000;
export const CLOSE_CODE_UNAUTHORIZED = 4001;
export const CLOSE_CODE_TOO_MANY_CONNECTIONS = 4008;
export const CLOSE_CODE_SESSION_CLOSED = 4010;

const SAFE_TOKEN_RE = /^[A-Za-z0-9._~-]{16,256}$/;
const MAX_CAPTION_LEN = 500;
const MAX_META_TEXT_LEN = 128;

export interface OverlayReadyMessage {
    type: "ready";
    session_id: string;
    resumed: boolean;
    audible_leader: boolean;
    next_seq: number;
}

export interface OverlayLeaderStateMessage {
    type: "leader_state";
    audible_leader: boolean;
}

export interface OverlayUtteranceStartMessage {
    type: "utterance_start";
    seq: number;
    source_msg_id?: string;
    volume_pct: number;
    codec: "opus" | "ogg_opus" | "caption_only";
    sample_rate: number;
    input_sample_rate: number;
    caption?: string;
    author?: string;
    credit_label?: string;
}

export interface OverlayUtteranceEndMessage {
    type: "utterance_end";
    seq: number;
    total_frames: number;
}

export interface OverlayCancelUtteranceMessage {
    type: "cancel_utterance";
    seq?: number;
    source_msg_id?: string;
}

export interface OverlayDrainNoticeMessage {
    type: "drain_notice";
    reconnect_after_ms: number;
}

export type ServerControlMessage =
    | OverlayReadyMessage
    | OverlayLeaderStateMessage
    | OverlayUtteranceStartMessage
    | OverlayUtteranceEndMessage
    | OverlayCancelUtteranceMessage
    | OverlayDrainNoticeMessage;

export interface RawOpusBatchFrame {
    kind: typeof BINARY_KIND_RAW_OPUS_BATCH;
    utteranceSeq: number;
    firstFrameSeq: number;
    packets: Uint8Array<ArrayBuffer>[];
}

export interface OggOpusUtteranceFrame {
    kind: typeof BINARY_KIND_OGG_OPUS_UTTERANCE;
    utteranceSeq: number;
    totalFrames: number;
    oggBytes: Uint8Array<ArrayBuffer>;
}

export type OverlayBinaryFrame = RawOpusBatchFrame | OggOpusUtteranceFrame;

function isRecord(value: unknown): value is Record<string, unknown> {
    return typeof value === "object" && value !== null && !Array.isArray(value);
}

function isNonNegativeSafeInt(value: unknown): value is number {
    return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

function isFinitePositiveNumber(value: unknown): value is number {
    return typeof value === "number" && Number.isFinite(value) && value > 0;
}

function clampOptionalString(value: unknown, maxLen: number): string | undefined {
    if (typeof value !== "string") {
        return undefined;
    }
    return value.length > maxLen ? value.slice(0, maxLen) : value;
}

/**
 * Builds the exact 19-byte RFC 7845 OpusHead identification header matching Go's `obs.OpusHeadMono24k()`
 * for WebCodecs `AudioDecoder.isConfigSupported` and `AudioDecoder.configure({ description })`.
 */
export function buildOpusHeadMono24k(): Uint8Array<ArrayBuffer> {
    const buf = new ArrayBuffer(19);
    const bytes = new Uint8Array(buf);
    const view = new DataView(buf);
    const magic = "OpusHead";
    for (let i = 0; i < magic.length; i++) {
        bytes[i] = magic.charCodeAt(i);
    }
    bytes[8] = 1; // RFC 7845 version 1
    bytes[9] = 1; // Mono (1 channel)
    view.setUint16(10, OPUS_PRE_SKIP_48K, true); // pre_skip = 312 @ 48 kHz
    view.setUint32(12, OPUS_INPUT_SAMPLE_RATE, true); // input_sample_rate = 24000 Hz
    view.setInt16(16, 0, true); // output_gain = 0 dB
    bytes[18] = 0; // Channel mapping family 0
    return bytes;
}

/**
 * Extracts the high-entropy OBS session token strictly from `window.location.hash`
 * (`#<token>` or `#token=<token>`). Never reads query strings so tokens are never logged by proxies.
 */
export function parseOverlayHashToken(rawHash: string): string | null {
    const trimmed = rawHash.trim();
    if (!trimmed.startsWith("#") || trimmed.length < 2) {
        return null;
    }
    const body = trimmed.slice(1).trim();
    if (!body) {
        return null;
    }
    let candidate = body;
    if (body.startsWith("token=") || body.includes("&token=")) {
        const params = new URLSearchParams(body);
        candidate = params.get("token")?.trim() ?? "";
    }
    return SAFE_TOKEN_RE.test(candidate) ? candidate : null;
}

/**
 * Clamps client volume percentage to [0, 200] and converts it to a linear Web Audio gain factor.
 */
export function volumePercentToGain(volumePct: number): number {
    if (!Number.isFinite(volumePct)) {
        return 1;
    }
    const clamped = Math.min(200, Math.max(0, Math.round(volumePct)));
    return clamped / 100;
}

/**
 * Computes jittered reconnect delay in ms:
 * - Graceful deploy handoff (`drain_notice` / Close 4000): `baseMs + rand(0..2000ms)` (C6)
 * - Unexpected disconnect: exponential backoff capped at 30s + `rand(0..1000ms)`
 */
export function computeReconnectDelayMs(
    options: {
        handoffBaseMs?: number;
        attempt: number;
    },
    rand01: () => number = Math.random,
): number {
    const r = Math.min(0.999999, Math.max(0, rand01()));
    if (options.handoffBaseMs !== undefined && options.handoffBaseMs >= 0) {
        return Math.round(options.handoffBaseMs) + Math.floor(r * 2000);
    }
    const exp = Math.min(5, Math.max(0, Math.floor(options.attempt)));
    const base = Math.min(30_000, 1000 * 2 ** exp);
    return base + Math.floor(r * 1000);
}

/**
 * Parses a binary OBS WebSocket frame matching Go `internal/obs/protocol.go` byte-for-byte.
 * Returns null on malformed or truncated frames without throwing.
 */
export function parseBinaryFrame(buffer: ArrayBuffer): OverlayBinaryFrame | null {
    if (buffer.byteLength < 15) {
        return null;
    }
    const view = new DataView(buffer);
    const kind = view.getUint8(0);

    // Read uint64 BE utterance_seq safely as JS safe integer (2^53 > 9e15 utterances).
    const seqHigh = view.getUint32(1, false);
    const seqLow = view.getUint32(5, false);
    const utteranceSeq = seqHigh * 0x1_0000_0000 + seqLow;
    if (!Number.isSafeInteger(utteranceSeq)) {
        return null;
    }

    if (kind === BINARY_KIND_RAW_OPUS_BATCH) {
        const firstFrameSeq = view.getUint32(9, false);
        let offset = 13;
        const packets: Uint8Array<ArrayBuffer>[] = [];
        while (offset < buffer.byteLength) {
            if (offset + 2 > buffer.byteLength) {
                return null;
            }
            const pktLen = view.getUint16(offset, false);
            offset += 2;
            if (pktLen === 0 || offset + pktLen > buffer.byteLength) {
                return null;
            }
            packets.push(new Uint8Array(buffer.slice(offset, offset + pktLen)));
            offset += pktLen;
        }
        if (packets.length === 0) {
            return null;
        }
        return {
            kind: BINARY_KIND_RAW_OPUS_BATCH,
            utteranceSeq,
            firstFrameSeq,
            packets,
        };
    }

    if (kind === BINARY_KIND_OGG_OPUS_UTTERANCE) {
        if (buffer.byteLength < 18) {
            return null;
        }
        const totalFrames = view.getUint32(9, false);
        const oggLen = view.getUint32(13, false);
        if (oggLen === 0 || 17 + oggLen !== buffer.byteLength) {
            return null;
        }
        return {
            kind: BINARY_KIND_OGG_OPUS_UTTERANCE,
            utteranceSeq,
            totalFrames,
            oggBytes: new Uint8Array(buffer.slice(17, 17 + oggLen)),
        };
    }

    return null;
}

/**
 * Parses and validates an inbound JSON text control frame from the Go OBSHub.
 */
export function parseServerControlMessage(raw: string): ServerControlMessage | null {
    let parsed: unknown;
    try {
        parsed = JSON.parse(raw);
    } catch {
        return null;
    }
    if (!isRecord(parsed) || typeof parsed.type !== "string") {
        return null;
    }

    switch (parsed.type) {
        case "ready": {
            const sessionId = clampOptionalString(parsed.session_id, MAX_META_TEXT_LEN);
            if (
                sessionId === undefined ||
                typeof parsed.resumed !== "boolean" ||
                typeof parsed.audible_leader !== "boolean" ||
                !isNonNegativeSafeInt(parsed.next_seq)
            ) {
                return null;
            }
            return {
                type: "ready",
                session_id: sessionId,
                resumed: parsed.resumed,
                audible_leader: parsed.audible_leader,
                next_seq: parsed.next_seq,
            };
        }
        case "leader_state": {
            if (typeof parsed.audible_leader !== "boolean") {
                return null;
            }
            return {
                type: "leader_state",
                audible_leader: parsed.audible_leader,
            };
        }
        case "utterance_start": {
            if (
                !isNonNegativeSafeInt(parsed.seq) ||
                typeof parsed.volume_pct !== "number" ||
                !Number.isFinite(parsed.volume_pct) ||
                (parsed.codec !== "opus" &&
                    parsed.codec !== "ogg_opus" &&
                    parsed.codec !== "caption_only") ||
                !isFinitePositiveNumber(parsed.sample_rate)
            ) {
                return null;
            }
            return {
                type: "utterance_start",
                seq: parsed.seq,
                source_msg_id: clampOptionalString(parsed.source_msg_id, MAX_META_TEXT_LEN),
                volume_pct: parsed.volume_pct,
                codec: parsed.codec,
                sample_rate: parsed.sample_rate,
                input_sample_rate: isFinitePositiveNumber(parsed.input_sample_rate)
                    ? parsed.input_sample_rate
                    : OPUS_INPUT_SAMPLE_RATE,
                caption: clampOptionalString(parsed.caption, MAX_CAPTION_LEN),
                author: clampOptionalString(parsed.author, MAX_META_TEXT_LEN),
                credit_label: clampOptionalString(parsed.credit_label, MAX_META_TEXT_LEN),
            };
        }
        case "utterance_end": {
            if (!isNonNegativeSafeInt(parsed.seq) || !isNonNegativeSafeInt(parsed.total_frames)) {
                return null;
            }
            return {
                type: "utterance_end",
                seq: parsed.seq,
                total_frames: parsed.total_frames,
            };
        }
        case "cancel_utterance": {
            if (parsed.seq !== undefined && !isNonNegativeSafeInt(parsed.seq)) {
                return null;
            }
            return {
                type: "cancel_utterance",
                seq: parsed.seq,
                source_msg_id: clampOptionalString(parsed.source_msg_id, MAX_META_TEXT_LEN),
            };
        }
        case "drain_notice": {
            const reconnectMs =
                typeof parsed.reconnect_after_ms === "number" &&
                Number.isFinite(parsed.reconnect_after_ms) &&
                parsed.reconnect_after_ms >= 0
                    ? Math.min(60_000, parsed.reconnect_after_ms)
                    : 1500;
            return {
                type: "drain_notice",
                reconnect_after_ms: reconnectMs,
            };
        }
        default:
            return null;
    }
}
