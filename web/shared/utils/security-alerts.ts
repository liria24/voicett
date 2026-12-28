import type { SecuritySeverity, SourceControlSecurityAlert } from "../types/source-control";
import { orderCanonicalAdvisoryIds } from "./security-suppression";

export const SECURITY_SEVERITY_ORDER: Readonly<Record<SecuritySeverity, number>> = {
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
        const sevDiff = SECURITY_SEVERITY_ORDER[a.severity] - SECURITY_SEVERITY_ORDER[b.severity];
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

function packageTitleKey(scope: string, alert: SourceControlSecurityAlert): string {
    if (!alert.package_name) {
        return "";
    }
    return `${scope}|${(alert.ecosystem ?? "").toLowerCase()}:${alert.package_name.toLowerCase()}:${alert.title.trim().toLowerCase()}`;
}

function mergeAlertIntoPrimary(
    primary: SourceControlSecurityAlert,
    incoming: SourceControlSecurityAlert,
    promoteSeverity: boolean,
): void {
    primary.advisory_ids = orderCanonicalAdvisoryIds([
        ...primary.advisory_ids,
        ...incoming.advisory_ids,
    ]);
    if (
        promoteSeverity &&
        SECURITY_SEVERITY_ORDER[incoming.severity] < SECURITY_SEVERITY_ORDER[primary.severity]
    ) {
        primary.severity = incoming.severity;
    }
    if (!primary.fixed_version && incoming.fixed_version) {
        primary.fixed_version = incoming.fixed_version;
    }
}

export interface DeduplicateSecurityAlertsOptions {
    scopeKey: (alert: SourceControlSecurityAlert) => string;
    includePkgTitle: boolean;
    promoteIncomingSeverity: boolean;
}

/**
 * Deduplicates an ordered list of security alerts by shared advisory IDs (alias-graph merge),
 * optionally also matching by package+title within the same scope. Preserves the earliest matching
 * alert in input order as primary, merges transitive overlaps, promotes higher severities among
 * redundant entries (and optionally incoming entries), and backfills missing fixed versions.
 */
export function deduplicateSecurityAlerts(
    alerts: readonly SourceControlSecurityAlert[],
    options: DeduplicateSecurityAlertsOptions,
): SourceControlSecurityAlert[] {
    const merged: SourceControlSecurityAlert[] = [];
    const byAdvisoryId = new Map<string, SourceControlSecurityAlert>();
    const byPkgTitle = new Map<string, SourceControlSecurityAlert>();

    const indexAlert = (scope: string, alert: SourceControlSecurityAlert): void => {
        for (const id of alert.advisory_ids) {
            byAdvisoryId.set(`${scope}|${id}`, alert);
        }
        if (options.includePkgTitle) {
            const pkgKey = packageTitleKey(scope, alert);
            if (pkgKey) {
                byPkgTitle.set(pkgKey, alert);
            }
        }
    };

    for (const raw of alerts) {
        const scope = options.scopeKey(raw);
        const clone: SourceControlSecurityAlert = {
            ...raw,
            advisory_ids: orderCanonicalAdvisoryIds(raw.advisory_ids),
        };
        const matches = new Set<SourceControlSecurityAlert>();
        for (const id of clone.advisory_ids) {
            const hit = byAdvisoryId.get(`${scope}|${id}`);
            if (hit) {
                matches.add(hit);
            }
        }
        if (options.includePkgTitle) {
            const pkgKey = packageTitleKey(scope, clone);
            if (pkgKey) {
                const pkgHit = byPkgTitle.get(pkgKey);
                if (pkgHit) {
                    matches.add(pkgHit);
                }
            }
        }

        if (matches.size === 0) {
            merged.push(clone);
            indexAlert(scope, clone);
            continue;
        }

        const matchedList = Array.from(matches).sort(
            (a, b) => merged.indexOf(a) - merged.indexOf(b),
        );
        const primary = matchedList[0]!;
        mergeAlertIntoPrimary(primary, clone, options.promoteIncomingSeverity);
        for (let i = 1; i < matchedList.length; i++) {
            const redundant = matchedList[i]!;
            mergeAlertIntoPrimary(primary, redundant, true);
            const idx = merged.indexOf(redundant);
            if (idx >= 0) {
                merged.splice(idx, 1);
            }
            if (options.includePkgTitle) {
                const redundantPkgKey = packageTitleKey(scope, redundant);
                if (redundantPkgKey) {
                    byPkgTitle.set(redundantPkgKey, primary);
                }
            }
        }
        indexAlert(scope, primary);
    }

    return sortSecurityAlertsBySeverity(merged);
}

/**
 * Merges GitHub security alerts with OSV.dev alerts, deduplicating overlapping advisories
 * within the same repository by GHSA / CVE / GO / RUSTSEC identifier (or same repo + ecosystem
 * + package + normalized title). On overlap, merges all alias identifiers canonically, promotes
 * the higher severity, and backfills missing fixed versions. Identical advisories in different
 * repositories are preserved.
 */
export function mergeAndDeduplicateSecurityAlerts(
    githubAlerts: readonly SourceControlSecurityAlert[],
    osvAlerts: readonly SourceControlSecurityAlert[],
): SourceControlSecurityAlert[] {
    return deduplicateSecurityAlerts([...githubAlerts, ...osvAlerts], {
        scopeKey: repoScope,
        includePkgTitle: true,
        promoteIncomingSeverity: true,
    });
}
