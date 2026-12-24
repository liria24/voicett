import type { SecurityEventSeverity, SecurityIncidentSeverity } from "~~/shared/types/security";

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
