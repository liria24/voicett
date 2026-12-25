const numberFormatter = new Intl.NumberFormat("en-US");

const MAX_FORMATTER_CACHE_ENTRIES = 64;
const formatterCache = new Map<string, Intl.DateTimeFormat>();

const KNOWN_TZ_SHORT_LABELS: Readonly<Record<string, string>> = {
    UTC: "UTC",
    "Etc/UTC": "UTC",
    "Etc/GMT": "UTC",
    "Asia/Tokyo": "JST",
    "Asia/Seoul": "KST",
    "Asia/Singapore": "SGT",
    "Asia/Shanghai": "CST",
    "Asia/Hong_Kong": "HKT",
    "Asia/Taipei": "CST",
};

function normalizeTimeZone(timeZone?: string): string {
    const trimmed = timeZone?.trim();
    return trimmed && trimmed.length > 0 ? trimmed : "UTC";
}

function getCachedFormatter(
    cacheKey: string,
    options: Intl.DateTimeFormatOptions,
): Intl.DateTimeFormat {
    const hit = formatterCache.get(cacheKey);
    if (hit) {
        return hit;
    }
    let fmt: Intl.DateTimeFormat;
    try {
        fmt = new Intl.DateTimeFormat("en-US", options);
    } catch {
        fmt = new Intl.DateTimeFormat("en-US", { ...options, timeZone: "UTC" });
    }
    if (formatterCache.size >= MAX_FORMATTER_CACHE_ENTRIES) {
        const firstKey = formatterCache.keys().next().value;
        if (firstKey !== undefined) {
            formatterCache.delete(firstKey);
        }
    }
    formatterCache.set(cacheKey, fmt);
    return fmt;
}

export function getTimeZoneShortLabel(timeZone?: string, refDate = new Date()): string {
    const tz = normalizeTimeZone(timeZone);
    const known = KNOWN_TZ_SHORT_LABELS[tz];
    if (known) {
        return known;
    }
    const fmt = getCachedFormatter(`tzName:${tz}`, {
        timeZone: tz,
        timeZoneName: "short",
    });
    const part = fmt.formatToParts(refDate).find((p) => p.type === "timeZoneName")?.value;
    return part && part.trim().length > 0 ? part.trim() : tz;
}

function getDateTimeFormatter(timeZone?: string): Intl.DateTimeFormat {
    const tz = normalizeTimeZone(timeZone);
    return getCachedFormatter(`dateTime:${tz}`, {
        month: "short",
        day: "numeric",
        hour: "2-digit",
        minute: "2-digit",
        hour12: false,
        timeZone: tz,
    });
}

function getClockTimeFormatter(timeZone?: string): Intl.DateTimeFormat {
    const tz = normalizeTimeZone(timeZone);
    return getCachedFormatter(`clockTime:${tz}`, {
        hour: "2-digit",
        minute: "2-digit",
        hour12: false,
        timeZone: tz,
    });
}

function getLogTimeMsFormatter(timeZone?: string): Intl.DateTimeFormat {
    const tz = normalizeTimeZone(timeZone);
    return getCachedFormatter(`logTimeMs:${tz}`, {
        hour: "2-digit",
        minute: "2-digit",
        second: "2-digit",
        fractionalSecondDigits: 3,
        hour12: false,
        timeZone: tz,
    });
}

function getShortDateFormatter(timeZone?: string): Intl.DateTimeFormat {
    const tz = normalizeTimeZone(timeZone);
    return getCachedFormatter(`shortDate:${tz}`, {
        month: "short",
        day: "numeric",
        timeZone: tz,
    });
}

function getShortDateHourFormatter(timeZone?: string): Intl.DateTimeFormat {
    const tz = normalizeTimeZone(timeZone);
    return getCachedFormatter(`shortDateHour:${tz}`, {
        month: "short",
        day: "numeric",
        hour: "2-digit",
        hour12: false,
        timeZone: tz,
    });
}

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

export function formatDateTime(iso: string | undefined, timeZone?: string): string {
    if (!iso) {
        return "-";
    }
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) {
        return iso;
    }
    const tz = normalizeTimeZone(timeZone);
    return `${getDateTimeFormatter(tz).format(d)} ${getTimeZoneShortLabel(tz, d)}`;
}

export function formatClockTime(iso: string | undefined, timeZone?: string): string {
    if (!iso) {
        return "";
    }
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) {
        return "";
    }
    return getClockTimeFormatter(timeZone).format(d);
}

export function formatLogTimeMs(iso: string | undefined, timeZone?: string): string {
    if (!iso) {
        return "-";
    }
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) {
        return iso;
    }
    return getLogTimeMsFormatter(timeZone).format(d);
}

export function formatShortTime(
    unixSeconds: number,
    range: "1h" | "6h" | "24h" | "3d" | "7d" | "30d",
    timeZone?: string,
): string {
    const d = new Date(unixSeconds * 1000);
    if (Number.isNaN(d.getTime())) {
        return "";
    }
    if (range === "1h" || range === "6h" || range === "24h") {
        return getClockTimeFormatter(timeZone).format(d);
    }
    if (range === "30d") {
        return getShortDateFormatter(timeZone).format(d);
    }
    return getShortDateHourFormatter(timeZone).format(d);
}

export function formatSlotRange(
    startUnix: number,
    stepSeconds: number,
    range: "24h" | "7d" | "30d",
    timeZone?: string,
): string {
    const tz = normalizeTimeZone(timeZone);
    const start = new Date(startUnix * 1000);
    if (Number.isNaN(start.getTime())) {
        return "";
    }
    if (range === "30d") {
        return `${getShortDateFormatter(tz).format(start)} (${getTimeZoneShortLabel(tz, start)})`;
    }
    const end = new Date((startUnix + Math.max(60, stepSeconds)) * 1000);
    const tzLabel = getTimeZoneShortLabel(tz, start);
    return `${getShortDateFormatter(tz).format(start)}, ${getClockTimeFormatter(tz).format(start)}–${getClockTimeFormatter(tz).format(end)} ${tzLabel}`;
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

export function formatHourRange(startUnix: number, endUnix: number, timeZone?: string): string {
    const start = new Date(startUnix * 1000);
    const end = new Date(endUnix * 1000);
    if (Number.isNaN(start.getTime()) || Number.isNaN(end.getTime())) {
        return "";
    }
    const tz = normalizeTimeZone(timeZone);
    return `${getShortDateFormatter(tz).format(start)}, ${getClockTimeFormatter(tz).format(start)}-${getClockTimeFormatter(tz).format(end)} ${getTimeZoneShortLabel(tz, start)}`;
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

export function formatCycleRange(
    startIso: string | null | undefined,
    endIso: string | null | undefined,
    timeZone?: string,
): string | undefined {
    if (!startIso || !endIso) {
        return undefined;
    }
    const start = new Date(startIso);
    const end = new Date(endIso);
    if (Number.isNaN(start.getTime()) || Number.isNaN(end.getTime())) {
        return undefined;
    }
    const fmt = getShortDateFormatter(timeZone);
    return `${fmt.format(start)} – ${fmt.format(end)}`;
}

export function formatCycleRangeUtc(
    startIso: string | null | undefined,
    endIso: string | null | undefined,
): string | undefined {
    return formatCycleRange(startIso, endIso, "UTC");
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

export function formatRelativeTime(
    iso: string | undefined,
    nowMs = Date.now(),
    timeZone?: string,
): string {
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
    return getShortDateFormatter(timeZone).format(new Date(ts));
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
