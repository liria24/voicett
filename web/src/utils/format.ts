export function formatNumber(n: number): string {
    return new Intl.NumberFormat("en-US").format(Math.round(n));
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
        return `${days}d ${hours}h`;
    }
    if (hours > 0) {
        return `${hours}h ${mins}m`;
    }
    if (mins > 0) {
        return `${mins}m ${rem}s`;
    }
    return `${rem}s`;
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
    return new Intl.DateTimeFormat("en-US", {
        month: "short",
        day: "numeric",
        hour: "2-digit",
        minute: "2-digit",
        hour12: false,
    }).format(d);
}

export function formatClockTime(iso: string | undefined): string {
    if (!iso) {
        return "";
    }
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) {
        return "";
    }
    return new Intl.DateTimeFormat("en-US", {
        hour: "2-digit",
        minute: "2-digit",
        hour12: false,
    }).format(d);
}

export function formatShortTime(unixSeconds: number, range: "24h" | "7d" | "30d"): string {
    const d = new Date(unixSeconds * 1000);
    if (Number.isNaN(d.getTime())) {
        return "";
    }
    if (range === "24h") {
        return new Intl.DateTimeFormat("en-US", {
            hour: "2-digit",
            minute: "2-digit",
            hour12: false,
        }).format(d);
    }
    if (range === "30d") {
        return new Intl.DateTimeFormat("en-US", {
            month: "short",
            day: "numeric",
        }).format(d);
    }
    return new Intl.DateTimeFormat("en-US", {
        month: "short",
        day: "numeric",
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

export function formatTierLabel(tier: string): string {
    switch (tier.toLowerCase()) {
        case "sleep":
            return "Sleep";
        case "eco":
            return "Eco";
        case "warm":
            return "Warm";
        case "scale":
            return "Scale";
        default:
            return tier || "Unknown";
    }
}

export function formatDeploymentStatus(status: string | undefined): string {
    if (!status) {
        return "Unknown";
    }
    const upper = status.toUpperCase();
    switch (upper) {
        case "SUCCESS":
            return "Success";
        case "DEPLOYING":
            return "Deploying";
        case "BUILDING":
            return "Building";
        case "INITIALIZING":
            return "Initializing";
        case "FAILED":
            return "Failed";
        case "CRASHED":
            return "Crashed";
        case "REMOVED":
            return "Removed";
        case "SLEEPING":
            return "Sleeping";
        default:
            return upper.charAt(0) + upper.slice(1).toLowerCase();
    }
}
