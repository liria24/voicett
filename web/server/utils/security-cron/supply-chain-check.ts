import { and, eq, inArray } from "drizzle-orm";

import type { SecurityIncidentSeverity } from "../../../shared/types/security";
import { formatSecuritySource } from "../../../shared/utils/format";
import { mergeAndDeduplicateSecurityAlerts } from "../../../shared/utils/security-alerts";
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
    trigger: TriggerFn;
}): Promise<number> {
    const { db, env, nowMs, nowSec, fetchImpl, trigger } = params;
    let resolved = 0;

    try {
        // Prefer D1+Edge+Memory cache warmed by uptime-cron with ZERO background SWR
        // revalidation or registry lookups; fall back to live fetch only on cold cache miss.
        const [cachedSc, cachedPkg] = await Promise.all([
            readCachedSourceControlSnapshot(env, { state: "open", nowMs }).catch(() => null),
            readCachedSourceControlPackagesSnapshot(env, { nowMs }).catch(() => null),
        ]);

        const [scSnap, pkgSnap] = await Promise.all([
            cachedSc
                ? Promise.resolve(cachedSc)
                : fetchSourceControlSnapshot(env, {
                      state: "open",
                      nowMs,
                      revalidate: false,
                      fetchImpl,
                  }).catch(() => null),
            cachedPkg
                ? Promise.resolve(cachedPkg)
                : fetchSourceControlPackagesSnapshot(env, {
                      nowMs,
                      revalidate: false,
                      maxRegistryLookups: 0,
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
            const primaryId = alert.advisory_ids[0] ?? alert.id;
            const repoSlug = alert.repo?.trim().toLowerCase() ?? "";
            const fp = isSecret
                ? repoSlug
                    ? `secret:${repoSlug}:${primaryId}`
                    : `secret:${primaryId}`
                : repoSlug
                  ? `cve:${repoSlug}:${primaryId}`
                  : `cve:${primaryId}`;
            activeFingerprints.add(fp);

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
                        advisory_ids: alert.advisory_ids.join(", "),
                        package: alert.package_name,
                        fixed_version: alert.fixed_version,
                        url: alert.url,
                    },
                },
                {
                    source: "supply_chain",
                    eventType: isSecret ? "secret_scanning_alert" : "cve_high_alert",
                },
            );
        }

        // Auto-resolve ONLY when every monitored repo and responsible scanner succeeded
        // cleanly so partial multi-repo/network failures never falsely resolve open alerts.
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
        const osvScannerOk =
            pkgSnap?.available === true &&
            !pkgSnap.error &&
            pkgSnap.repos.length > 0 &&
            pkgSnap.osv_status.status === "ok";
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
