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
        const aParsed = a.created_at ? Date.parse(a.created_at) : 0;
        const bParsed = b.created_at ? Date.parse(b.created_at) : 0;
        const aTime = Number.isFinite(aParsed) ? aParsed : 0;
        const bTime = Number.isFinite(bParsed) ? bParsed : 0;
        return bTime - aTime;
    });
}

function repoScope(alert: SourceControlSecurityAlert): string {
    return (alert.repo ?? "").trim().toLowerCase();
}

/**
 * Merges GitHub security alerts with OSV.dev alerts, deduplicating overlapping advisories
 * within the same repository by GHSA / CVE / GO / RUSTSEC identifier (or same repo + ecosystem
 * + package + normalized title). Identical advisories in different repositories are preserved.
 */
export function mergeAndDeduplicateSecurityAlerts(
    githubAlerts: readonly SourceControlSecurityAlert[],
    osvAlerts: readonly SourceControlSecurityAlert[],
): SourceControlSecurityAlert[] {
    const merged: SourceControlSecurityAlert[] = [...githubAlerts];
    const seenAdvisoryIds = new Set<string>();
    const seenPkgTitles = new Set<string>();

    for (const alert of githubAlerts) {
        const scope = repoScope(alert);
        for (const id of alert.advisory_ids) {
            seenAdvisoryIds.add(`${scope}|${id.toUpperCase()}`);
        }
        if (alert.package_name) {
            seenPkgTitles.add(
                `${scope}|${(alert.ecosystem ?? "").toLowerCase()}:${alert.package_name.toLowerCase()}:${alert.title.trim().toLowerCase()}`,
            );
        }
    }

    for (const osv of osvAlerts) {
        const scope = repoScope(osv);
        const hasIdOverlap = osv.advisory_ids.some((id) =>
            seenAdvisoryIds.has(`${scope}|${id.toUpperCase()}`),
        );
        const pkgKey = osv.package_name
            ? `${scope}|${(osv.ecosystem ?? "").toLowerCase()}:${osv.package_name.toLowerCase()}:${osv.title.trim().toLowerCase()}`
            : "";
        if (hasIdOverlap || (pkgKey && seenPkgTitles.has(pkgKey))) {
            continue;
        }
        merged.push(osv);
        for (const id of osv.advisory_ids) {
            seenAdvisoryIds.add(`${scope}|${id.toUpperCase()}`);
        }
        if (pkgKey) {
            seenPkgTitles.add(pkgKey);
        }
    }

    return sortSecurityAlertsBySeverity(merged);
}
