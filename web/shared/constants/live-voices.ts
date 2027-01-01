import type { LiveProvider } from "../types/live";

export const DEFAULT_LIVE_VOICE_KEY = "voicevox:3";

export const LIVE_VOICEVOX_CREDITS: Readonly<Record<number, string>> = {
    3: "VOICEVOX:ずんだもん",
    1: "VOICEVOX:ずんだもん",
    7: "VOICEVOX:ずんだもん",
    5: "VOICEVOX:ずんだもん",
    2: "VOICEVOX:四国めたん",
    0: "VOICEVOX:四国めたん",
    6: "VOICEVOX:四国めたん",
    4: "VOICEVOX:四国めたん",
    8: "VOICEVOX:春日部つむぎ",
    10: "VOICEVOX:雨晴はう",
};

export interface DecodedLiveVoice {
    default_provider: LiveProvider;
    default_voice_id: string;
    default_style_id: number;
}

export function defaultVoiceIdForLiveProvider(provider: LiveProvider): string {
    return provider === "chibi" ? "mio" : "mei_normal";
}

export function encodeLiveVoiceKey(
    provider: LiveProvider,
    voiceId: string,
    styleId: number,
): string {
    if (provider === "voicevox") {
        const normalizedStyle = Number.isFinite(styleId) ? Math.max(0, Math.trunc(styleId)) : 3;
        return `voicevox:${normalizedStyle}`;
    }
    const cleanId = voiceId.trim() || defaultVoiceIdForLiveProvider(provider);
    return `${provider}:${cleanId}`;
}

export function decodeLiveVoiceKey(key: string): DecodedLiveVoice {
    const idx = key.indexOf(":");
    const rawProvider = idx >= 0 ? key.slice(0, idx).trim().toLowerCase() : "";
    const rawValue = idx >= 0 ? key.slice(idx + 1).trim() : "";

    if (rawProvider === "chibi") {
        return {
            default_provider: "chibi",
            default_voice_id: rawValue || "mio",
            default_style_id: 3,
        };
    }
    if (rawProvider === "openjtalk") {
        return {
            default_provider: "openjtalk",
            default_voice_id: rawValue || "mei_normal",
            default_style_id: 3,
        };
    }

    const parsedStyle = Number.parseInt(rawValue, 10);
    return {
        default_provider: "voicevox",
        default_voice_id: "mei_normal",
        default_style_id: Number.isFinite(parsedStyle) && parsedStyle >= 0 ? parsedStyle : 3,
    };
}

export function creditAttributionForLiveVoiceKey(key: string): string {
    const decoded = decodeLiveVoiceKey(key);
    if (decoded.default_provider !== "voicevox") {
        return "";
    }
    return LIVE_VOICEVOX_CREDITS[decoded.default_style_id] ?? "";
}
