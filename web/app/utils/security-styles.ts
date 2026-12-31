import type {
    SecurityEventSeverity,
    SecurityIncidentCategory,
    SecurityIncidentItem,
    SecurityIncidentSeverity,
    SecurityIncidentStatus,
} from "~~/shared/types/security";
import { formatRepoShortName, formatSecuritySource, formatUsd } from "~~/shared/utils/format";

export interface IncidentEvidenceEntry {
    key: string;
    label: string;
    value: string;
    mono: boolean;
    href?: string;
    linkLabel?: string;
}

const EVIDENCE_LABELS: Readonly<Record<string, string>> = {
    repo: "Repository",
    package: "Package",
    fixed_version: "Fixed in",
    source: "Scanner",
    advisory_ids: "Advisories",
    url: "Reference",
    ip: "IP address",
    country: "Country",
    asn: "ASN",
    path: "Path",
    user_agent: "User agent",
    hits_5m: "Hits (5m)",
    user_id: "User ID",
    discord_id: "Discord ID",
    client_id: "OAuth client",
    metered_monthly_usd: "Metered / mo",
    estimated_monthly_usd: "Billed / mo",
    metered_cycle_usd: "Cycle metered",
    threshold_usd: "Threshold",
    consecutive_minutes: "Consecutive minutes",
    status: "Status",
    reason: "Reason",
    route_kind: "Route boundary",
};

const MONO_EVIDENCE_KEYS = new Set([
    "repo",
    "package",
    "fixed_version",
    "advisory_ids",
    "ip",
    "asn",
    "path",
    "user_id",
    "discord_id",
    "client_id",
    "hits_5m",
    "metered_monthly_usd",
    "estimated_monthly_usd",
    "metered_cycle_usd",
    "threshold_usd",
    "consecutive_minutes",
    "route_kind",
]);

const SEVERITY_PREFIX_RE = /^\[(?:CRITICAL|HIGH|MEDIUM|LOW)\]\s*/i;

export function securitySeverityDotClass(
    sev: SecurityIncidentSeverity | SecurityEventSeverity,
): string {
    switch (sev) {
        case "critical":
            return "bg-rose-600";
        case "high":
            return "bg-rose-500";
        case "medium":
            return "bg-amber-500";
        case "low":
            return "bg-neutral-500 dark:bg-neutral-400";
        default:
            return "bg-neutral-400 dark:bg-neutral-600";
    }
}

export function securitySeverityTextClass(
    sev: SecurityIncidentSeverity | SecurityEventSeverity,
): string {
    switch (sev) {
        case "critical":
            return "font-semibold text-rose-700 dark:text-rose-400";
        case "high":
            return "font-medium text-rose-600 dark:text-rose-400";
        case "medium":
            return "font-medium text-amber-700 dark:text-amber-400";
        case "low":
            return "text-neutral-700 dark:text-neutral-300";
        default:
            return "text-neutral-500 dark:text-neutral-400";
    }
}

export function securitySeverityBadgeClass(
    sev: SecurityIncidentSeverity | SecurityEventSeverity,
): string {
    switch (sev) {
        case "critical":
            return "border-rose-500/30 bg-rose-500/12 text-rose-700 dark:border-rose-500/35 dark:bg-rose-500/15 dark:text-rose-300";
        case "high":
            return "border-rose-400/25 bg-rose-500/8 text-rose-600 dark:border-rose-400/30 dark:bg-rose-500/12 dark:text-rose-400";
        case "medium":
            return "border-amber-500/30 bg-amber-500/10 text-amber-700 dark:border-amber-400/30 dark:bg-amber-400/12 dark:text-amber-300";
        case "low":
            return "border-neutral-300 bg-neutral-100 text-neutral-700 dark:border-neutral-700 dark:bg-neutral-800/80 dark:text-neutral-300";
        default:
            return "border-neutral-200 bg-neutral-50 text-neutral-500 dark:border-neutral-800 dark:bg-neutral-900 dark:text-neutral-400";
    }
}

export function formatSecurityEventSeverity(
    sev: SecurityIncidentSeverity | SecurityEventSeverity,
): string {
    switch (sev) {
        case "critical":
            return "Critical";
        case "high":
            return "High";
        case "medium":
            return "Medium";
        case "low":
            return "Low";
        case "info":
            return "Info";
        default:
            return sev;
    }
}

export function formatSecurityCategory(category: SecurityIncidentCategory | string): string {
    switch (category) {
        case "unauthorized_access":
            return "Unauthorized access";
        case "account_takeover":
            return "Account takeover";
        case "prompt_injection":
            return "Prompt injection";
        case "mcp_abuse":
            return "MCP abuse";
        case "bot_abuse":
            return "Bot abuse";
        case "infra_anomaly":
            return "Infra anomaly";
        case "supply_chain":
            return "Supply chain";
        default: {
            const clean = category.replaceAll("_", " ").trim();
            return clean ? clean.charAt(0).toUpperCase() + clean.slice(1) : category;
        }
    }
}

export function formatIncidentStatus(status: SecurityIncidentStatus | string): string {
    switch (status) {
        case "open":
            return "Open";
        case "resolved":
            return "Resolved";
        case "dismissed":
            return "Dismissed";
        default:
            return status.replaceAll("_", " ");
    }
}

export function incidentStatusIcon(status: SecurityIncidentStatus | string): string {
    switch (status) {
        case "resolved":
            return "i-ph-check-circle";
        case "dismissed":
            return "i-ph-prohibit";
        default:
            return "i-ph-record";
    }
}

export function incidentStatusIconClass(
    status: SecurityIncidentStatus | string,
    severity: SecurityIncidentSeverity,
): string {
    if (status === "resolved") {
        return "text-emerald-600 dark:text-emerald-400";
    }
    if (status === "dismissed") {
        return "text-neutral-400 dark:text-neutral-500";
    }
    switch (severity) {
        case "critical":
            return "text-rose-600 dark:text-rose-500";
        case "high":
            return "text-rose-500 dark:text-rose-400";
        case "medium":
            return "text-amber-500 dark:text-amber-400";
        default:
            return "text-neutral-500 dark:text-neutral-400";
    }
}

export function incidentStatusAriaLabel(
    status: SecurityIncidentStatus,
    severity: SecurityIncidentSeverity,
): string {
    if (status === "open") {
        return `Open (${formatSecurityEventSeverity(severity)})`;
    }
    return formatIncidentStatus(status);
}

function readEvidenceString(
    evidence: Record<string, unknown> | undefined,
    key: string,
): string | null {
    const val = evidence?.[key];
    if (typeof val === "string") {
        const trimmed = val.trim();
        return trimmed.length > 0 ? trimmed : null;
    }
    if (typeof val === "number" && Number.isFinite(val)) {
        return String(val);
    }
    return null;
}

function readEvidenceNumber(
    evidence: Record<string, unknown> | undefined,
    key: string,
): number | null {
    const val = evidence?.[key];
    return typeof val === "number" && Number.isFinite(val) ? val : null;
}

/**
 * Removes redundant severity tags, parenthesized repo labels, and duplicated package prefixes
 * so legacy and newly generated incident titles scan cleanly in lists and slideovers.
 */
export function normalizeIncidentTitle(
    item: Pick<SecurityIncidentItem, "title" | "evidence">,
): string {
    let text = item.title.trim().replace(SEVERITY_PREFIX_RE, "");

    const repo = readEvidenceString(item.evidence, "repo");
    const pkg = readEvidenceString(item.evidence, "package");

    if (repo) {
        const repoParen = ` (${repo})`;
        if (text.includes(repoParen)) {
            text = text.replace(repoParen, "");
        }
    }

    if (pkg) {
        const escaped = pkg.replaceAll(/[.*+?^${}()|[\]\\]/g, String.raw`\$&`);
        const duplicatePrefixRe = new RegExp(`^(${escaped}):\\s*${escaped}:\\s*`, "i");
        text = text.replace(duplicatePrefixRe, "$1: ");
    }

    const ip = readEvidenceString(item.evidence, "ip");
    if (ip) {
        const trailingIp = ` (${ip})`;
        if (text.endsWith(trailingIp)) {
            text = text.slice(0, -trailingIp.length);
        }
    }

    return text.trim() || item.title;
}

/**
 * Extracts up to 2 concise contextual facts for an incident list row so the operator can
 * identify scope and impact at a glance without reading raw JSON evidence.
 */
export function extractIncidentHighlights(
    item: Pick<SecurityIncidentItem, "category" | "evidence">,
): string[] {
    const ev = item.evidence;
    if (!ev) {
        return [];
    }
    const out: string[] = [];

    if (item.category === "supply_chain") {
        const repo = readEvidenceString(ev, "repo");
        const pkg = readEvidenceString(ev, "package");
        const fixed = readEvidenceString(ev, "fixed_version");
        const source = readEvidenceString(ev, "source");
        if (repo) {
            out.push(formatRepoShortName(repo));
        }
        if (pkg && fixed) {
            out.push(`${pkg} -> ${fixed}`);
        } else if (pkg) {
            out.push(pkg);
        } else if (source) {
            out.push(formatSecuritySource(source));
        }
        return out.slice(0, 2);
    }

    const ip = readEvidenceString(ev, "ip");
    const country = readEvidenceString(ev, "country");
    if (ip) {
        out.push(country ? `${ip} (${country})` : ip);
    } else if (country) {
        out.push(country);
    }

    const hits5m = readEvidenceNumber(ev, "hits_5m");
    if (hits5m !== null && hits5m > 0) {
        out.push(`${hits5m} hits / 5m`);
    }

    const meteredUsd = readEvidenceNumber(ev, "metered_monthly_usd");
    const thresholdUsd = readEvidenceNumber(ev, "threshold_usd");
    if (meteredUsd !== null && thresholdUsd !== null && out.length < 2) {
        out.push(`${formatUsd(meteredUsd)} / ${formatUsd(thresholdUsd)}`);
    }

    const path = readEvidenceString(ev, "path");
    if (path && out.length < 2) {
        out.push(path);
    }

    return out.slice(0, 2);
}

const LINKABLE_EVIDENCE_KEYS = new Set(["url"]);

function formatSafeExternalHref(raw: string): { href: string; label: string } | null {
    try {
        const parsed = new URL(raw);
        if (parsed.protocol !== "https:" || parsed.username || parsed.password) {
            return null;
        }
        const shortPath = parsed.pathname.replace(/^\/+/, "");
        const trimmedPath = shortPath.length > 36 ? `${shortPath.slice(0, 33)}...` : shortPath;
        const label = trimmedPath ? `${parsed.hostname}/${trimmedPath}` : parsed.hostname;
        return { href: parsed.toString(), label };
    } catch {
        return null;
    }
}

function humanizeEvidenceKey(key: string): string {
    const known = EVIDENCE_LABELS[key];
    if (known) {
        return known;
    }
    const cleaned = key.replaceAll("_", " ").trim();
    return cleaned ? cleaned.charAt(0).toUpperCase() + cleaned.slice(1) : key;
}

export function formatIncidentEvidenceEntries(
    evidence: Record<string, unknown> | undefined,
): IncidentEvidenceEntry[] {
    if (!evidence) {
        return [];
    }
    const entries: IncidentEvidenceEntry[] = [];
    for (const [key, raw] of Object.entries(evidence)) {
        if (raw === undefined || raw === null || raw === "") {
            continue;
        }

        let value: string;
        if (typeof raw === "number" && Number.isFinite(raw) && key.endsWith("_usd")) {
            value = formatUsd(raw);
        } else if (typeof raw === "string") {
            value = key === "source" ? formatSecuritySource(raw) : raw.trim();
        } else if (typeof raw === "number" || typeof raw === "boolean") {
            value = String(raw);
        } else {
            value = JSON.stringify(raw);
        }

        if (!value) {
            continue;
        }

        const link =
            typeof raw === "string" && LINKABLE_EVIDENCE_KEYS.has(key)
                ? formatSafeExternalHref(value)
                : null;
        entries.push({
            key,
            label: humanizeEvidenceKey(key),
            value,
            mono: MONO_EVIDENCE_KEYS.has(key),
            ...(link ? { href: link.href, linkLabel: link.label } : {}),
        });
    }
    return entries;
}
