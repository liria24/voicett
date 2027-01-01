import { t } from "vite-hub/i18n";
import type { LiveProvider } from "~~/shared/types/live";

export interface LiveVoiceOptionItem {
    key: string;
    label: string;
}

export interface LiveVoiceGroupItem {
    provider: LiveProvider;
    label: string;
    options: readonly LiveVoiceOptionItem[];
}

/**
 * Returns all bundled speech presets grouped by engine for unified `<optgroup>` selects.
 * Synced with Go bundled 0.vvm fallbackStyles in `internal/speech/catalog.go`.
 */
export function useLiveVoiceGroups() {
    return computed<readonly LiveVoiceGroupItem[]>(() => [
        {
            provider: "voicevox",
            label: "VOICEVOX",
            options: [
                { key: "voicevox:3", label: t`ずんだもん（ノーマル）` },
                { key: "voicevox:1", label: t`ずんだもん（あまあま）` },
                { key: "voicevox:7", label: t`ずんだもん（ツンツン）` },
                { key: "voicevox:5", label: t`ずんだもん（セクシー）` },
                { key: "voicevox:2", label: t`四国めたん（ノーマル）` },
                { key: "voicevox:0", label: t`四国めたん（あまあま）` },
                { key: "voicevox:6", label: t`四国めたん（ツンツン）` },
                { key: "voicevox:4", label: t`四国めたん（セクシー）` },
                { key: "voicevox:8", label: t`春日部つむぎ（ノーマル）` },
                { key: "voicevox:10", label: t`雨晴はう（ノーマル）` },
            ],
        },
        {
            provider: "chibi",
            label: "Chibi-TTS",
            options: [
                { key: "chibi:mio", label: t`ミオ（女性・標準）` },
                { key: "chibi:yamato", label: t`ヤマト（男性・標準）` },
            ],
        },
        {
            provider: "openjtalk",
            label: "Open JTalk",
            options: [
                { key: "openjtalk:mei_normal", label: t`メイ（ノーマル）` },
                { key: "openjtalk:mei_happy", label: t`メイ（ハッピー）` },
                { key: "openjtalk:mei_angry", label: t`メイ（怒り）` },
                { key: "openjtalk:mei_sad", label: t`メイ（悲しみ）` },
                { key: "openjtalk:mei_bashful", label: t`メイ（照れ）` },
                { key: "openjtalk:takumi_normal", label: t`タクミ（ノーマル）` },
                { key: "openjtalk:takumi_happy", label: t`タクミ（ハッピー）` },
                { key: "openjtalk:takumi_angry", label: t`タクミ（怒り）` },
                { key: "openjtalk:takumi_sad", label: t`タクミ（悲しみ）` },
                { key: "openjtalk:nitech_jp_atr503_m001", label: t`ATR503（男性・標準）` },
            ],
        },
    ]);
}
