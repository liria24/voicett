const numberFormatter = new Intl.NumberFormat("en-US");

const dateTimeFormatter = new Intl.DateTimeFormat("en-US", {
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
    hour12: false,
    timeZone: "UTC",
});

const clockTimeFormatter = new Intl.DateTimeFormat("en-US", {
    hour: "2-digit",
    minute: "2-digit",
    hour12: false,
    timeZone: "UTC",
});

const shortDateFormatter = new Intl.DateTimeFormat("en-US", {
    month: "short",
    day: "numeric",
    timeZone: "UTC",
});

const shortDateHourFormatter = new Intl.DateTimeFormat("en-US", {
    month: "short",
    day: "numeric",
    hour: "2-digit",
    hour12: false,
    timeZone: "UTC",
});

const calendarDateUtcFormatter = new Intl.DateTimeFormat("en-US", {
    month: "short",
    day: "numeric",
    year: "numeric",
    timeZone: "UTC",
});

const shortMonthUtcFormatter = new Intl.DateTimeFormat("en-US", {
    month: "short",
    timeZone: "UTC",
});

const cycleDateUtcFormatter = new Intl.DateTimeFormat("en-US", {
    month: "short",
    day: "numeric",
    timeZone: "UTC",
});

export function formatNumber(n: number): string {
    return numberFormatter.format(Math.round(n));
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

export function formatDurationMinutes(totalMinutes: number): string {
    const mins = Math.max(0, Math.round(totalMinutes));
    if (mins < 60) {
        return `${mins}m`;
    }
    const hours = Math.floor(mins / 60);
    const rem = mins % 60;
    return rem > 0 ? `${hours}h ${rem}m` : `${hours}h`;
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
    return `${dateTimeFormatter.format(d)} UTC`;
}

export function formatClockTime(iso: string | undefined): string {
    if (!iso) {
        return "";
    }
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) {
        return "";
    }
    return clockTimeFormatter.format(d);
}

export function formatShortTime(
    unixSeconds: number,
    range: "1h" | "6h" | "24h" | "3d" | "7d" | "30d",
): string {
    const d = new Date(unixSeconds * 1000);
    if (Number.isNaN(d.getTime())) {
        return "";
    }
    if (range === "1h" || range === "6h" || range === "24h") {
        return clockTimeFormatter.format(d);
    }
    if (range === "30d") {
        return shortDateFormatter.format(d);
    }
    return shortDateHourFormatter.format(d);
}

export function formatCalendarDayUtc(dayIso: string): string {
    const d = new Date(`${dayIso}T00:00:00Z`);
    if (Number.isNaN(d.getTime())) {
        return dayIso;
    }
    return calendarDateUtcFormatter.format(d);
}

export function formatShortMonthUtc(dayIso: string): string {
    const d = new Date(`${dayIso}T00:00:00Z`);
    if (Number.isNaN(d.getTime())) {
        return "";
    }
    return shortMonthUtcFormatter.format(d);
}

export function formatHourRange(startUnix: number, endUnix: number): string {
    const start = new Date(startUnix * 1000);
    const end = new Date(endUnix * 1000);
    if (Number.isNaN(start.getTime()) || Number.isNaN(end.getTime())) {
        return "";
    }
    return `${shortDateFormatter.format(start)}, ${clockTimeFormatter.format(start)}-${clockTimeFormatter.format(end)} UTC`;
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

export function formatFeedbackCategory(category: string): string {
    switch (category.toLowerCase()) {
        case "bug":
            return "Bug report";
        case "feature":
            return "Feature request";
        default:
            return "Other";
    }
}

export function formatRailwayPlan(plan: string | null | undefined): string | undefined {
    if (!plan) {
        return undefined;
    }
    switch (plan.trim().toUpperCase()) {
        case "FREE":
            return "Free";
        case "TRIAL":
            return "Trial";
        case "HOBBY":
            return "Hobby";
        case "PRO":
            return "Pro";
        case "ENTERPRISE":
            return "Enterprise";
        default: {
            const cleaned = plan.trim();
            return cleaned
                ? cleaned.charAt(0).toUpperCase() + cleaned.slice(1).toLowerCase()
                : undefined;
        }
    }
}

export function formatCycleRangeUtc(
    startIso: string | null | undefined,
    endIso: string | null | undefined,
): string | undefined {
    if (!startIso || !endIso) {
        return undefined;
    }
    const start = new Date(startIso);
    const end = new Date(endIso);
    if (Number.isNaN(start.getTime()) || Number.isNaN(end.getTime())) {
        return undefined;
    }
    return `${cycleDateUtcFormatter.format(start)} – ${cycleDateUtcFormatter.format(end)}`;
}

export function formatRunRateWindow(observedHours: number | undefined): string {
    if (!observedHours || !Number.isFinite(observedHours) || observedHours <= 0) {
        return "30d run-rate";
    }
    if (observedHours >= 24 * 6.5) {
        return "7d run-rate";
    }
    if (observedHours >= 24) {
        return `${Math.round(observedHours / 24)}d run-rate`;
    }
    return `${Math.max(1, Math.round(observedHours))}h run-rate`;
}

export function formatRelativeTime(iso: string | undefined, nowMs = Date.now()): string {
    if (!iso) {
        return "-";
    }
    const ts = Date.parse(iso);
    if (!Number.isFinite(ts)) {
        return iso;
    }
    const diffSec = Math.max(0, Math.floor((nowMs - ts) / 1000));
    if (diffSec < 60) {
        return "just now";
    }
    const diffMin = Math.floor(diffSec / 60);
    if (diffMin < 60) {
        return `${diffMin}m ago`;
    }
    const diffHrs = Math.floor(diffMin / 60);
    if (diffHrs < 24) {
        return `${diffHrs}h ago`;
    }
    const diffDays = Math.floor(diffHrs / 24);
    if (diffDays < 30) {
        return `${diffDays}d ago`;
    }
    return shortDateFormatter.format(new Date(ts));
}

export function formatSecuritySeverity(severity: string): string {
    switch (severity.toLowerCase()) {
        case "critical":
            return "Critical";
        case "high":
            return "High";
        case "medium":
            return "Medium";
        case "low":
            return "Low";
        default:
            return "Unknown";
    }
}

export function formatSecuritySource(source: string): string {
    switch (source) {
        case "github_dependabot":
            return "Dependabot";
        case "github_code_scanning":
            return "Code Scanning";
        case "github_secret_scanning":
            return "Secret Scanning";
        case "github_advisory":
            return "Advisory";
        case "osv":
            return "OSV.dev";
        default:
            return source;
    }
}

export function formatPackageUpdateKind(kind: string): string {
    switch (kind) {
        case "major":
            return "Major";
        case "minor":
            return "Minor";
        case "patch":
            return "Patch";
        case "prerelease":
            return "Prerelease";
        case "up_to_date":
            return "Up to date";
        default:
            return "Unknown";
    }
}

export function formatPackageEcosystem(ecosystem: string): string {
    switch (ecosystem.toLowerCase()) {
        case "go":
            return "Go";
        case "npm":
            return "npm";
        case "cargo":
        case "crates.io":
            return "Cargo";
        default:
            return ecosystem;
    }
}

export function formatRepoShortName(fullName: string): string {
    const slash = fullName.indexOf("/");
    return slash >= 0 ? fullName.slice(slash + 1) : fullName;
}

export function formatCompactNumber(n: number): string {
    if (!Number.isFinite(n)) {
        return "0";
    }
    const abs = Math.abs(n);
    if (abs >= 1_000_000_000) {
        return `${(n / 1_000_000_000).toFixed(abs >= 10_000_000_000 ? 1 : 2)}B`;
    }
    if (abs >= 1_000_000) {
        return `${(n / 1_000_000).toFixed(abs >= 10_000_000 ? 1 : 2)}M`;
    }
    if (abs >= 10_000) {
        return `${(n / 1_000).toFixed(1)}K`;
    }
    return formatNumber(n);
}
