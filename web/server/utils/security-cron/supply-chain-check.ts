import { and, eq, inArray } from "drizzle-orm";

import type { SecurityIncidentSeverity } from "../../../shared/types/security";
import type {
    SourceControlPackagesSnapshot,
    SourceControlSnapshot,
} from "../../../shared/types/source-control";
import { formatSecuritySource } from "../../../shared/utils/format";
import { mergeAndDeduplicateSecurityAlerts } from "../../../shared/utils/security-alerts";
import {
    orderCanonicalAdvisoryIds,
    selectCanonicalAdvisoryId,
} from "../../../shared/utils/security-suppression";
import { securityIncidents } from "../../databases/default";
import type { VoicettDatabase } from "../d1";
import type { EnvRecord } from "../env";
import {
    fetchSourceControlPackagesSnapshot,
    readCachedSourceControlPackagesSnapshot,
} from "../package-audit";
import { resolveOpenIncidentsByFingerprint } from "../security-store";
import {
    fetchSourceControlSnapshot,
    readCachedSourceControlSnapshot,
} from "../source-control-client";
import type { FetchLike } from "../voicett/transport";
import type { TriggerFn } from "./types";

export async function checkSupplyChainAlerts(params: {
    db: VoicettDatabase;
    env: EnvRecord;
    nowMs: number;
    nowSec: number;
    fetchImpl?: FetchLike;
    waitUntil?: (promise: Promise<unknown>) => void;
    sourceControlSnapshot?: SourceControlSnapshot;
    packagesSnapshot?: SourceControlPackagesSnapshot;
    trigger: TriggerFn;
}): Promise<number> {
    const {
        db,
        env,
        nowMs,
        nowSec,
        fetchImpl,
        waitUntil,
        sourceControlSnapshot,
        packagesSnapshot,
        trigger,
    } = params;
    let resolved = 0;

    try {
        // Use same-tick warmed snapshots when provided (avoiding read-your-writes race against
        // waitUntil D1 persistence); otherwise read directly from global D1 (bypassing PoP-local
        // Edge Cache and isolate memory) so every Cron PoP evaluates the exact same snapshot.
        const [cachedSc, cachedPkg] = await Promise.all([
            sourceControlSnapshot
                ? Promise.resolve(sourceControlSnapshot)
                : readCachedSourceControlSnapshot(env, {
                      state: "open",
                      nowMs,
                      useMemoryCache: false,
                      useEdgeCache: false,
                  }).catch(() => null),
            packagesSnapshot
                ? Promise.resolve(packagesSnapshot)
                : readCachedSourceControlPackagesSnapshot(env, {
                      nowMs,
                      useMemoryCache: false,
                      useEdgeCache: false,
                  }).catch(() => null),
        ]);

        // On cold D1 miss, force refresh: true so fallback fetches live data instead of
        // re-reading stale PoP-local Edge/Memory cache (0 registry lookups for packages).
        const [scSnap, pkgSnap] = await Promise.all([
            cachedSc
                ? Promise.resolve(cachedSc)
                : fetchSourceControlSnapshot(env, {
                      state: "open",
                      refresh: true,
                      nowMs,
                      revalidate: false,
                      waitUntil,
                      fetchImpl,
                  }).catch(() => null),
            cachedPkg
                ? Promise.resolve(cachedPkg)
                : fetchSourceControlPackagesSnapshot(env, {
                      refresh: true,
                      nowMs,
                      revalidate: false,
                      maxRegistryLookups: 0,
                      waitUntil,
                      fetchImpl,
                  }).catch(() => null),
        ]);

        if (!scSnap?.configured && !pkgSnap?.configured) {
            return 0;
        }

        const mergedAlerts = mergeAndDeduplicateSecurityAlerts(
            scSnap?.security_alerts ?? [],
            pkgSnap?.osv_alerts ?? [],
        );

        const activeFingerprints = new Set<string>();
        for (const alert of mergedAlerts) {
            const isSecret = alert.kind === "secret";
            const isHighPlus = alert.severity === "critical" || alert.severity === "high";
            if (!isSecret && !isHighPlus) {
                continue;
            }
            const orderedIds = orderCanonicalAdvisoryIds(alert.advisory_ids);
            const primaryId = selectCanonicalAdvisoryId(orderedIds, alert.id);
            const repoSlug = alert.repo?.trim().toLowerCase() ?? "";
            const fpPrefix = isSecret ? "secret" : "cve";
            const buildFp = (id: string): string =>
                repoSlug ? `${fpPrefix}:${repoSlug}:${id}` : `${fpPrefix}:${id}`;
            const fp = buildFp(primaryId);
            const aliasFingerprints = orderedIds
                .filter((id) => id !== primaryId)
                .map((id) => buildFp(id));
            activeFingerprints.add(fp);
            for (const aliasFp of aliasFingerprints) {
                activeFingerprints.add(aliasFp);
            }

            const sev: SecurityIncidentSeverity =
                isSecret || alert.severity === "critical" ? "critical" : "high";
            const repoLabel = alert.repo ? ` (${alert.repo})` : "";
            const pkgName = alert.package_name?.trim() || "";
            const rawTitle = alert.title.trim();
            const dedupTitle =
                pkgName && rawTitle.toLowerCase().startsWith(`${pkgName.toLowerCase()}:`)
                    ? rawTitle.slice(pkgName.length + 1).trim()
                    : rawTitle;
            const subject = pkgName || formatSecuritySource(alert.source);
            const cveTitle = dedupTitle ? `${subject}: ${dedupTitle}` : rawTitle || subject;
            await trigger(
                {
                    fingerprint: fp,
                    ...(aliasFingerprints.length > 0 ? { aliasFingerprints } : {}),
                    category: "supply_chain",
                    severity: sev,
                    title: isSecret
                        ? `GitHub Secret Scanning alert${repoLabel}: ${rawTitle}`
                        : cveTitle,
                    description: isSecret
                        ? `Potential credential leak detected by GitHub Secret Scanning${repoLabel}. Rotate exposed credentials immediately.`
                        : `Vulnerability detected via ${alert.source}${repoLabel}${alert.package_name ? ` in ${alert.package_name}` : ""}${alert.fixed_version ? ` (fixed in ${alert.fixed_version})` : ""}.`,
                    evidence: {
                        repo: alert.repo,
                        source: alert.source,
                        advisory_ids: (orderedIds.length > 0
                            ? orderedIds
                            : alert.advisory_ids
                        ).join(", "),
                        package: alert.package_name,
                        fixed_version: alert.fixed_version,
                        url: alert.url,
                    },
                },
                {
                    source: "supply_chain",
                    eventType: isSecret ? "secret_scanning_alert" : "cve_high_alert",
                    recordEventOnRepeat: false,
                },
            );
        }

        // Auto-resolve ONLY when every monitored repo and responsible scanner succeeded
        // completely (including full OSV detail resolution) so capped/partial scans never
        // falsely resolve open advisories.
        const allScReposHealthy =
            scSnap?.available === true &&
            !scSnap.error &&
            scSnap.repos.length > 0 &&
            scSnap.repos.every((r) => r.available && !r.error);
        const secretScannerOk =
            allScReposHealthy &&
            scSnap.security_sources.some(
                (s) => s.source === "github_secret_scanning" && s.status === "ok",
            );
        const githubVulnScannersHealthy =
            allScReposHealthy &&
            !scSnap.security_sources.some(
                (s) => s.source !== "github_secret_scanning" && s.status === "error",
            );
        const osvDetailLower = (pkgSnap?.osv_status.detail ?? "").toLowerCase();
        const osvDetailsComplete =
            pkgSnap?.osv_status.incomplete !== true &&
            !osvDetailLower.includes("capped") &&
            !osvDetailLower.includes("failed");
        const osvScannerOk =
            pkgSnap?.available === true &&
            !pkgSnap.error &&
            pkgSnap.repos.length > 0 &&
            pkgSnap.osv_status.status === "ok" &&
            osvDetailsComplete;
        const canAutoResolveCve = githubVulnScannersHealthy && osvScannerOk;

        if (secretScannerOk || canAutoResolveCve) {
            const openSupplyChain = await db
                .select({ fingerprint: securityIncidents.fingerprint })
                .from(securityIncidents)
                .where(
                    and(
                        eq(securityIncidents.category, "supply_chain"),
                        inArray(securityIncidents.status, ["open", "acknowledged"]),
                    ),
                )
                .catch(() => [] as Array<{ fingerprint: string }>);
            for (const row of openSupplyChain) {
                if (activeFingerprints.has(row.fingerprint)) {
                    continue;
                }
                if (row.fingerprint.startsWith("secret:") && !secretScannerOk) {
                    continue;
                }
                if (row.fingerprint.startsWith("cve:") && !canAutoResolveCve) {
                    continue;
                }
                resolved += await resolveOpenIncidentsByFingerprint(
                    env,
                    row.fingerprint,
                    "Advisory no longer reported open by GitHub / OSV.dev.",
                    { nowSec, fetchImpl },
                );
            }
        }
    } catch {
        // Non-fatal if source-control integration is unconfigured or rate-limited.
    }

    return resolved;
}
