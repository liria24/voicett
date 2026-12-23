import type { SecuritySeverity, SourceControlSecurityAlert } from "../types/source-control";

const SEVERITY_ORDER: Record<SecuritySeverity, number> = {
    critical: 0,
    high: 1,
    medium: 2,
    low: 3,
    unknown: 4,
};

export function sortSecurityAlertsBySeverity(
    alerts: readonly SourceControlSecurityAlert[],
): SourceControlSecurityAlert[] {
    return [...alerts].sort((a, b) => {
        const sevDiff = SEVERITY_ORDER[a.severity] - SEVERITY_ORDER[b.severity];
        if (sevDiff !== 0) {
            return sevDiff;
        }
        const aTime = a.created_at ? Date.parse(a.created_at) : 0;
        const bTime = b.created_at ? Date.parse(b.created_at) : 0;
        return bTime - aTime;
    });
}

/**
 * Merges GitHub security alerts with OSV.dev alerts, deduplicating overlapping advisories
 * by GHSA / CVE / GO identifier (or same ecosystem + package + normalized title).
 */
export function mergeAndDeduplicateSecurityAlerts(
    githubAlerts: readonly SourceControlSecurityAlert[],
    osvAlerts: readonly SourceControlSecurityAlert[],
): SourceControlSecurityAlert[] {
    const merged: SourceControlSecurityAlert[] = [...githubAlerts];
    const seenAdvisoryIds = new Set<string>();
    const seenPkgTitles = new Set<string>();

    for (const alert of githubAlerts) {
        for (const id of alert.advisory_ids) {
            seenAdvisoryIds.add(id.toUpperCase());
        }
        if (alert.package_name) {
            seenPkgTitles.add(
                `${(alert.ecosystem ?? "").toLowerCase()}:${alert.package_name.toLowerCase()}:${alert.title.trim().toLowerCase()}`,
            );
        }
    }

    for (const osv of osvAlerts) {
        const hasIdOverlap = osv.advisory_ids.some((id) => seenAdvisoryIds.has(id.toUpperCase()));
        const pkgKey = osv.package_name
            ? `${(osv.ecosystem ?? "").toLowerCase()}:${osv.package_name.toLowerCase()}:${osv.title.trim().toLowerCase()}`
            : "";
        if (hasIdOverlap || (pkgKey && seenPkgTitles.has(pkgKey))) {
            continue;
        }
        merged.push(osv);
        for (const id of osv.advisory_ids) {
            seenAdvisoryIds.add(id.toUpperCase());
        }
        if (pkgKey) {
            seenPkgTitles.add(pkgKey);
        }
    }

    return sortSecurityAlertsBySeverity(merged);
}
