export function formatNumber(n: number): string {
    return new Intl.NumberFormat("ja-JP").format(Math.round(n));
}

export function formatPercent(ratio: number, digits = 1): string {
    const pct = Number.isFinite(ratio) ? ratio * 100 : 0;
    return `${pct.toFixed(digits)}%`;
}

export function formatUsd(amount: number): string {
    if (!Number.isFinite(amount)) {
        return "$0.00";
    }
    if (amount > 0 && amount < 0.01) {
        return `$${amount.toFixed(4)}`;
    }
    return `$${amount.toFixed(2)}`;
}

export function formatBytes(bytes: number): string {
    if (!Number.isFinite(bytes) || bytes <= 0) {
        return "0 B";
    }
    const units = ["B", "KB", "MB", "GB"];
    let val = bytes;
    let idx = 0;
    while (val >= 1024 && idx < units.length - 1) {
        val /= 1024;
        idx++;
    }
    return `${val.toFixed(idx === 0 ? 0 : 1)} ${units[idx]}`;
}

export function formatDurationSeconds(totalSeconds: number): string {
    const sec = Math.max(0, Math.floor(totalSeconds));
    const days = Math.floor(sec / 86400);
    const hours = Math.floor((sec % 86400) / 3600);
    const mins = Math.floor((sec % 3600) / 60);
    const rem = sec % 60;
    if (days > 0) {
        return `${days}日 ${hours}時間`;
    }
    if (hours > 0) {
        return `${hours}時間 ${mins}分`;
    }
    if (mins > 0) {
        return `${mins}分 ${rem}秒`;
    }
    return `${rem}秒`;
}

export function formatAudioMs(ms: number): string {
    return formatDurationSeconds(Math.round(ms / 1000));
}

export function formatDateTime(iso: string | undefined): string {
    if (!iso) {
        return "-";
    }
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) {
        return iso;
    }
    return new Intl.DateTimeFormat("ja-JP", {
        month: "2-digit",
        day: "2-digit",
        hour: "2-digit",
        minute: "2-digit",
        second: "2-digit",
        hour12: false,
    }).format(d);
}

export function formatShortTime(unixSeconds: number, range: "24h" | "7d" | "30d"): string {
    const d = new Date(unixSeconds * 1000);
    if (Number.isNaN(d.getTime())) {
        return "";
    }
    if (range === "24h") {
        return new Intl.DateTimeFormat("ja-JP", {
            hour: "2-digit",
            minute: "2-digit",
            hour12: false,
        }).format(d);
    }
    return new Intl.DateTimeFormat("ja-JP", {
        month: "2-digit",
        day: "2-digit",
        hour: "2-digit",
        hour12: false,
    }).format(d);
}

export function formatProviderName(provider: string): string {
    switch (provider.toLowerCase()) {
        case "voicevox":
            return "VOICEVOX";
        case "chibi":
            return "Chibi-TTS";
        case "openjtalk":
            return "Open JTalk";
        default:
            return provider;
    }
}

export function formatTierLabel(tier: string): {
    label: string;
    color: "neutral" | "info" | "success" | "warning";
} {
    switch (tier.toLowerCase()) {
        case "sleep":
            return { label: "スリープ (sleep)", color: "neutral" };
        case "eco":
            return { label: "省電力 (eco)", color: "info" };
        case "warm":
            return { label: "通常稼働 (warm)", color: "success" };
        case "scale":
            return { label: "高負荷 (scale)", color: "warning" };
        default:
            return { label: tier || "不明", color: "neutral" };
    }
}
