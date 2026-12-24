import type {
    SecurityEventSeverity,
    SecurityIncidentCategory,
    SecurityIncidentSeverity,
    SecurityIncidentStatus,
} from "~~/shared/types/security";

export function severityBadgeColor(
    sev: SecurityIncidentSeverity | SecurityEventSeverity,
): "error" | "warning" | "info" | "neutral" {
    if (sev === "critical" || sev === "high") {
        return "error";
    }
    if (sev === "medium") {
        return "warning";
    }
    if (sev === "low") {
        return "info";
    }
    return "neutral";
}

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
        default:
            return category.replaceAll("_", " ");
    }
}

export function formatIncidentStatus(status: SecurityIncidentStatus | string): string {
    switch (status) {
        case "open":
            return "Open";
        case "acknowledged":
            return "Acknowledged";
        case "resolved":
            return "Resolved";
        case "false_positive":
            return "False positive";
        default:
            return status.replaceAll("_", " ");
    }
}
