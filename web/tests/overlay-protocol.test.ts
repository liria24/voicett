import { describe, expect, test } from "vitest";

import {
    BINARY_KIND_OGG_OPUS_UTTERANCE,
    BINARY_KIND_RAW_OPUS_BATCH,
    buildOpusHeadMono24k,
    computeReconnectDelayMs,
    deriveObsWsUrl,
    OPUS_INPUT_SAMPLE_RATE,
    OPUS_PRE_SKIP_48K,
    parseBinaryFrame,
    parseOverlayHashToken,
    parseServerControlMessage,
    volumePercentToGain,
} from "../app/utils/overlay/protocol";

function makeRawBatchBuffer(seq: number, firstFrame: number, packets: Uint8Array[]): ArrayBuffer {
    const totalLen = 1 + 8 + 4 + packets.reduce((sum, pkt) => sum + 2 + pkt.byteLength, 0);
    const buf = new ArrayBuffer(totalLen);
    const view = new DataView(buf);
    const bytes = new Uint8Array(buf);
    view.setUint8(0, BINARY_KIND_RAW_OPUS_BATCH);
    view.setUint32(1, Math.floor(seq / 0x1_0000_0000), false);
    view.setUint32(5, seq >>> 0, false);
    view.setUint32(9, firstFrame, false);
    let off = 13;
    for (const pkt of packets) {
        view.setUint16(off, pkt.byteLength, false);
        off += 2;
        bytes.set(pkt, off);
        off += pkt.byteLength;
    }
    return buf;
}

function makeOggFrameBuffer(seq: number, totalFrames: number, ogg: Uint8Array): ArrayBuffer {
    const buf = new ArrayBuffer(1 + 8 + 4 + 4 + ogg.byteLength);
    const view = new DataView(buf);
    const bytes = new Uint8Array(buf);
    view.setUint8(0, BINARY_KIND_OGG_OPUS_UTTERANCE);
    view.setUint32(1, Math.floor(seq / 0x1_0000_0000), false);
    view.setUint32(5, seq >>> 0, false);
    view.setUint32(9, totalFrames, false);
    view.setUint32(13, ogg.byteLength, false);
    bytes.set(ogg, 17);
    return buf;
}

describe("OBS overlay protocol", () => {
    test("builds exact 19-byte RFC 7845 OpusHead matching Go obs.OpusHeadMono24k()", () => {
        const head = buildOpusHeadMono24k();
        expect(head.byteLength).toBe(19);
        const magic = new TextDecoder().decode(head.slice(0, 8));
        expect(magic).toBe("OpusHead");
        expect(head[8]).toBe(1);
        expect(head[9]).toBe(1);
        const view = new DataView(head.buffer);
        expect(view.getUint16(10, true)).toBe(OPUS_PRE_SKIP_48K);
        expect(view.getUint32(12, true)).toBe(OPUS_INPUT_SAMPLE_RATE);
        expect(view.getInt16(16, true)).toBe(0);
        expect(head[18]).toBe(0);
    });

    test("extracts token strictly from URL hash fragment and rejects malformed or short tokens", () => {
        expect(parseOverlayHashToken("#obs_token_0123456789abcdef")).toBe(
            "obs_token_0123456789abcdef",
        );
        expect(parseOverlayHashToken("#token=obs_token_0123456789abcdef&mode=1")).toBe(
            "obs_token_0123456789abcdef",
        );
        expect(parseOverlayHashToken("")).toBeNull();
        expect(parseOverlayHashToken("#short")).toBeNull();
        expect(parseOverlayHashToken("no-hash-prefix-0123456789")).toBeNull();
        expect(parseOverlayHashToken("#token with spaces 0123456789")).toBeNull();
    });

    test("derives wss URL from VOICETT_OBS_WS_URL or VOICETT_API_BASE_URL safely", () => {
        expect(
            deriveObsWsUrl(
                "wss://api.example.com/v1/obs/ws?token=leak#frag",
                "https://other.example.com",
            ),
        ).toBe("wss://api.example.com/v1/obs/ws");
        expect(deriveObsWsUrl(undefined, "https://api.voicett.example/")).toBe(
            "wss://api.voicett.example/v1/obs/ws",
        );
        expect(deriveObsWsUrl(undefined, "http://127.0.0.1:8080")).toBe(
            "ws://127.0.0.1:8080/v1/obs/ws",
        );
        // Reject non-loopback plaintext ws:// and internal-only hostnames.
        expect(deriveObsWsUrl("ws://public.example.com/v1/obs/ws")).toBe("");
        expect(deriveObsWsUrl(undefined, "http://public.example.com")).toBe("");
        expect(deriveObsWsUrl(undefined, "https://voicett.railway.internal")).toBe("");
        expect(deriveObsWsUrl("javascript:alert(1)", "ftp://invalid.example")).toBe("");
    });

    test("parses kind=0x01 raw Opus batches and rejects truncated frames", () => {
        const pkt1 = new Uint8Array([0xf8, 0xff, 0xfe]);
        const pkt2 = new Uint8Array([0x01, 0x02, 0x03, 0x04]);
        const buf = makeRawBatchBuffer(42, 8, [pkt1, pkt2]);
        const parsed = parseBinaryFrame(buf);
        expect(parsed).not.toBeNull();
        expect(parsed?.kind).toBe(BINARY_KIND_RAW_OPUS_BATCH);
        if (parsed?.kind === BINARY_KIND_RAW_OPUS_BATCH) {
            expect(parsed.utteranceSeq).toBe(42);
            expect(parsed.firstFrameSeq).toBe(8);
            expect(parsed.packets).toHaveLength(2);
            expect(Array.from(parsed.packets[0] ?? [])).toEqual([0xf8, 0xff, 0xfe]);
            expect(Array.from(parsed.packets[1] ?? [])).toEqual([0x01, 0x02, 0x03, 0x04]);
        }

        // Truncated buffer returns null safely.
        expect(parseBinaryFrame(buf.slice(0, buf.byteLength - 1))).toBeNull();
        expect(parseBinaryFrame(new ArrayBuffer(8))).toBeNull();
    });

    test("parses kind=0x02 whole-utterance Ogg Opus frames and rejects length mismatch", () => {
        const ogg = new Uint8Array([0x4f, 0x67, 0x67, 0x53, 0x00, 0x02]);
        const buf = makeOggFrameBuffer(99, 5, ogg);
        const parsed = parseBinaryFrame(buf);
        expect(parsed).not.toBeNull();
        expect(parsed?.kind).toBe(BINARY_KIND_OGG_OPUS_UTTERANCE);
        if (parsed?.kind === BINARY_KIND_OGG_OPUS_UTTERANCE) {
            expect(parsed.utteranceSeq).toBe(99);
            expect(parsed.totalFrames).toBe(5);
            expect(Array.from(parsed.oggBytes)).toEqual(Array.from(ogg));
        }

        expect(parseBinaryFrame(buf.slice(0, buf.byteLength - 2))).toBeNull();
    });

    test("validates JSON server control frames strictly", () => {
        expect(
            parseServerControlMessage(
                JSON.stringify({
                    type: "ready",
                    session_id: "sess_1",
                    resumed: true,
                    audible_leader: true,
                    next_seq: 10,
                }),
            ),
        ).toEqual({
            type: "ready",
            session_id: "sess_1",
            resumed: true,
            audible_leader: true,
            next_seq: 10,
        });

        expect(
            parseServerControlMessage(
                JSON.stringify({
                    type: "utterance_start",
                    seq: 11,
                    volume_pct: 80,
                    codec: "opus",
                    sample_rate: 48000,
                    input_sample_rate: 24000,
                    caption: "<script>alert(1)</script>",
                    credit_label: "VOICEVOX:ずんだもん",
                }),
            ),
        ).toMatchObject({
            type: "utterance_start",
            seq: 11,
            volume_pct: 80,
            codec: "opus",
            caption: "<script>alert(1)</script>",
            credit_label: "VOICEVOX:ずんだもん",
        });

        expect(
            parseServerControlMessage(
                JSON.stringify({ type: "drain_notice", reconnect_after_ms: 1500 }),
            ),
        ).toEqual({
            type: "drain_notice",
            reconnect_after_ms: 1500,
        });
        expect(parseServerControlMessage("not json")).toBeNull();
        expect(parseServerControlMessage(JSON.stringify({ type: "unknown" }))).toBeNull();
        expect(
            parseServerControlMessage(
                JSON.stringify({ type: "utterance_end", seq: -1, total_frames: 5 }),
            ),
        ).toBeNull();
        expect(
            parseServerControlMessage(
                JSON.stringify({ type: "utterance_end", seq: 1.5, total_frames: 5 }),
            ),
        ).toBeNull();
        const capped = parseServerControlMessage(
            JSON.stringify({
                type: "utterance_start",
                seq: 12,
                volume_pct: 100,
                codec: "caption_only",
                sample_rate: 48000,
                caption: "a".repeat(900),
            }),
        );
        expect(capped?.type).toBe("utterance_start");
        if (capped?.type === "utterance_start") {
            expect(capped.caption?.length).toBe(500);
        }
    });

    test("computes jittered handoff reconnect delay and clamps volume gain", () => {
        expect(computeReconnectDelayMs({ handoffBaseMs: 1500, attempt: 0 }, () => 0)).toBe(1500);
        expect(computeReconnectDelayMs({ handoffBaseMs: 1500, attempt: 0 }, () => 0.5)).toBe(2500);
        expect(computeReconnectDelayMs({ attempt: 0 }, () => 0.25)).toBe(1250);
        expect(computeReconnectDelayMs({ attempt: 6 }, () => 0)).toBe(30_000);

        expect(volumePercentToGain(75)).toBe(0.75);
        expect(volumePercentToGain(-10)).toBe(0);
        expect(volumePercentToGain(500)).toBe(2);
        expect(volumePercentToGain(Number.NaN)).toBe(1);
    });
});
