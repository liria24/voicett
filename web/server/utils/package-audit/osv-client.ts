import type {
    PackageEcosystem,
    SecurityScannerStatus,
    SourceControlSecurityAlert,
} from "../../../shared/types/source-control";
import { sortSecurityAlertsBySeverity } from "../../../shared/utils/security-alerts";
import { orderCanonicalAdvisoryIds } from "../../../shared/utils/security-suppression";
import { isRecord } from "../env";
import { fetchJsonWithTimeout } from "../http-client";
import { SOURCE_CONTROL_USER_AGENT } from "../source-control/config";
import type { FetchLike } from "../voicett/transport";
import {
    MAX_OSV_DETAIL_FETCHES,
    readOsvDetailCache,
    readOsvDetailMemory,
    runWithConcurrency,
    SWR_WRITE_SUBREQUEST_RESERVE,
    writeOsvDetailCache,
} from "./budget-cache";
import type { SubrequestBudget } from "./budget-cache";
import { mapOsvSeverity } from "./cvss";
import type { ParsedManifestDependency } from "./manifest-parsers";
import { REGISTRY_TIMEOUT_MS } from "./registry-client";

const OSV_TIMEOUT_MS = 6_000;
const USER_AGENT_HEADERS = { "user-agent": SOURCE_CONTROL_USER_AGENT };

function extractOsvFixedVersion(
    vuln: Record<string, unknown>,
    pkgName: string,
): string | undefined {
    if (!Array.isArray(vuln.affected)) {
        return undefined;
    }
    for (const aff of vuln.affected) {
        if (!isRecord(aff)) {
            continue;
        }
        const pkg = isRecord(aff.package) ? aff.package : null;
        if (pkg && typeof pkg.name === "string" && pkg.name !== pkgName) {
            continue;
        }
        if (!Array.isArray(aff.ranges)) {
            continue;
        }
        for (const range of aff.ranges) {
            if (!isRecord(range) || !Array.isArray(range.events)) {
                continue;
            }
            for (const ev of range.events) {
                if (isRecord(ev) && typeof ev.fixed === "string" && ev.fixed.trim().length > 0) {
                    return ev.fixed.trim();
                }
            }
        }
    }
    return undefined;
}

function mapOsvEcosystem(ecosystem: PackageEcosystem): "Go" | "npm" | "crates.io" {
    if (ecosystem === "go") {
        return "Go";
    }
    if (ecosystem === "cargo") {
        return "crates.io";
    }
    return "npm";
}

export async function queryOsvVulnerabilities(
    deps: readonly ParsedManifestDependency[],
    fetchImpl: FetchLike,
    options?: {
        edgeCache?: Cache | null;
        nowMs?: number;
        waitUntil?: (promise: Promise<unknown>) => void;
        budget?: SubrequestBudget;
        maxDetailFetches?: number;
    },
): Promise<{ alerts: SourceControlSecurityAlert[]; status: SecurityScannerStatus }> {
    const uniqueTargets: Array<{
        ecosystem: "Go" | "npm" | "crates.io";
        name: string;
        version: string;
        deps: ParsedManifestDependency[];
    }> = [];
    const byKey = new Map<string, (typeof uniqueTargets)[number]>();

    for (const dep of deps) {
        if (!dep.currentVersion) {
            continue;
        }
        const eco = mapOsvEcosystem(dep.ecosystem);
        const osvVersion =
            dep.ecosystem === "go" ? dep.currentVersion.replace(/^v/i, "") : dep.currentVersion;
        const key = `${eco}:${dep.name}:${osvVersion}`;
        const existing = byKey.get(key);
        if (existing) {
            if (!existing.deps.some((d) => d.repo === dep.repo)) {
                existing.deps.push(dep);
            }
            continue;
        }
        const entry = {
            ecosystem: eco,
            name: dep.name,
            version: osvVersion,
            deps: [dep],
        };
        byKey.set(key, entry);
        uniqueTargets.push(entry);
    }

    if (uniqueTargets.length === 0) {
        return {
            alerts: [],
            status: { source: "osv", status: "ok", count: 0 },
        };
    }

    const budget = options?.budget;
    if (budget && !budget.tryConsume(1, SWR_WRITE_SUBREQUEST_RESERVE)) {
        return {
            alerts: [],
            status: {
                source: "osv",
                status: "error",
                detail: "Skipped to stay within subrequest budget",
                count: 0,
            },
        };
    }

    let batchRes: { ok: boolean; status: number; data: unknown };
    try {
        batchRes = await fetchJsonWithTimeout(
            fetchImpl,
            "https://api.osv.dev/v1/querybatch",
            {
                method: "POST",
                headers: {
                    "Content-Type": "application/json",
                    Accept: "application/json",
                },
                body: JSON.stringify({
                    queries: uniqueTargets.map((target) => ({
                        version: target.version,
                        package: {
                            name: target.name,
                            ecosystem: target.ecosystem,
                        },
                    })),
                }),
            },
            OSV_TIMEOUT_MS,
            { defaultHeaders: USER_AGENT_HEADERS },
        );
    } catch (err) {
        console.warn("[package-audit] OSV.dev batch request failed", err);
        return {
            alerts: [],
            status: {
                source: "osv",
                status: "error",
                detail: "OSV.dev request failed",
                count: 0,
            },
        };
    }

    if (!batchRes.ok || !isRecord(batchRes.data) || !Array.isArray(batchRes.data.results)) {
        return {
            alerts: [],
            status: {
                source: "osv",
                status: "error",
                detail: `OSV.dev HTTP ${batchRes.status}`,
                count: 0,
            },
        };
    }

    const matchesByRepoVuln = new Map<
        string,
        {
            id: string;
            modified?: string;
            dep: ParsedManifestDependency;
        }
    >();

    for (let i = 0; i < uniqueTargets.length; i++) {
        const resultItem: unknown = batchRes.data.results[i];
        const target = uniqueTargets[i]!;
        if (!isRecord(resultItem) || !Array.isArray(resultItem.vulns)) {
            continue;
        }
        for (const v of resultItem.vulns) {
            if (!isRecord(v) || typeof v.id !== "string") {
                continue;
            }
            for (const dep of target.deps) {
                const dedupKey = `${dep.repo}|${v.id}:${dep.name}`;
                if (!matchesByRepoVuln.has(dedupKey)) {
                    matchesByRepoVuln.set(dedupKey, {
                        id: v.id,
                        modified: typeof v.modified === "string" ? v.modified : undefined,
                        dep,
                    });
                }
            }
        }
    }

    if (matchesByRepoVuln.size === 0) {
        return {
            alerts: [],
            status: { source: "osv", status: "ok", count: 0 },
        };
    }

    const vulnMetaMap = new Map<
        string,
        { id: string; modifiedMs: number; hasDirectDep: boolean; matchCount: number }
    >();
    for (const entry of matchesByRepoVuln.values()) {
        const parsedMod = entry.modified ? Date.parse(entry.modified) : 0;
        const modMs = Number.isFinite(parsedMod) ? parsedMod : 0;
        const isDirect = entry.dep.section !== "indirect";
        const existing = vulnMetaMap.get(entry.id);
        if (existing) {
            existing.matchCount++;
            existing.hasDirectDep = existing.hasDirectDep || isDirect;
            existing.modifiedMs = Math.max(existing.modifiedMs, modMs);
        } else {
            vulnMetaMap.set(entry.id, {
                id: entry.id,
                modifiedMs: modMs,
                hasDirectDep: isDirect,
                matchCount: 1,
            });
        }
    }

    const detailMap = new Map<string, Record<string, unknown>>();
    const nowMs = options?.nowMs ?? Date.now();
    const edgeCache = options?.edgeCache ?? null;

    const uncachedVulns: Array<{
        id: string;
        modifiedMs: number;
        hasDirectDep: boolean;
        matchCount: number;
    }> = [];
    for (const meta of vulnMetaMap.values()) {
        const memHit = readOsvDetailMemory(meta.id, nowMs);
        if (memHit) {
            detailMap.set(meta.id, memHit);
        } else {
            uncachedVulns.push(meta);
        }
    }

    uncachedVulns.sort((a, b) => {
        if (a.hasDirectDep !== b.hasDirectDep) {
            return a.hasDirectDep ? -1 : 1;
        }
        if (a.matchCount !== b.matchCount) {
            return b.matchCount - a.matchCount;
        }
        if (a.modifiedMs !== b.modifiedMs) {
            return b.modifiedMs - a.modifiedMs;
        }
        return a.id.localeCompare(b.id);
    });

    const detailCap = Math.max(0, Math.trunc(options?.maxDetailFetches ?? MAX_OSV_DETAIL_FETCHES));
    const selectedUncached = uncachedVulns.slice(0, detailCap);
    let skippedDetails = uncachedVulns.length - selectedUncached.length;
    let failedDetails = 0;

    await runWithConcurrency(selectedUncached, 4, async ({ id: vulnId }) => {
        try {
            if (edgeCache) {
                if (budget && !budget.tryConsume(2, SWR_WRITE_SUBREQUEST_RESERVE)) {
                    if (!budget.tryConsume(1, SWR_WRITE_SUBREQUEST_RESERVE)) {
                        skippedDetails++;
                        return;
                    }
                    const edgeHit = await readOsvDetailCache(vulnId, edgeCache, nowMs);
                    if (edgeHit) {
                        detailMap.set(vulnId, edgeHit);
                    } else {
                        skippedDetails++;
                    }
                    return;
                }
                const edgeHit = await readOsvDetailCache(vulnId, edgeCache, nowMs);
                if (edgeHit) {
                    budget?.refund(1);
                    detailMap.set(vulnId, edgeHit);
                    return;
                }
            } else if (budget && !budget.tryConsume(1, SWR_WRITE_SUBREQUEST_RESERVE)) {
                skippedDetails++;
                return;
            }
            const res = await fetchJsonWithTimeout(
                fetchImpl,
                `https://api.osv.dev/v1/vulns/${encodeURIComponent(vulnId)}`,
                { method: "GET", headers: { Accept: "application/json" } },
                REGISTRY_TIMEOUT_MS,
                { defaultHeaders: USER_AGENT_HEADERS },
            );
            if (res.ok && isRecord(res.data)) {
                detailMap.set(vulnId, res.data);
                writeOsvDetailCache(vulnId, edgeCache, res.data, nowMs, options?.waitUntil, budget);
            } else {
                failedDetails++;
            }
        } catch (err) {
            failedDetails++;
            console.warn("[package-audit] OSV detail fetch failed", vulnId, err);
        }
    });

    const rawAlerts: Array<{ alert: SourceControlSecurityAlert; hasDetail: boolean }> = [];
    for (const match of matchesByRepoVuln.values()) {
        const detail = detailMap.get(match.id);
        const advisoryIds = new Set<string>([match.id.toUpperCase()]);
        if (detail && Array.isArray(detail.aliases)) {
            for (const alias of detail.aliases) {
                if (typeof alias === "string" && alias.trim().length > 0) {
                    advisoryIds.add(alias.trim().toUpperCase());
                }
            }
        }
        const canonicalIds = orderCanonicalAdvisoryIds(Array.from(advisoryIds));
        const summary =
            detail && typeof detail.summary === "string" && detail.summary.trim().length > 0
                ? detail.summary.trim()
                : `${match.id} in ${match.dep.name}`;
        const severity = detail ? mapOsvSeverity(detail) : "medium";
        const fixedVersion = detail ? extractOsvFixedVersion(detail, match.dep.name) : undefined;
        const published =
            detail && typeof detail.published === "string" ? detail.published : match.modified;

        rawAlerts.push({
            hasDetail: detail !== undefined,
            alert: {
                repo: match.dep.repo || undefined,
                id: match.dep.repo
                    ? `${match.dep.repo}:osv:${match.id}:${match.dep.name}`
                    : `osv:${match.id}:${match.dep.name}`,
                advisory_ids: canonicalIds,
                source: "osv",
                kind: "dependency",
                severity,
                state: "open",
                title: summary,
                package_name: match.dep.name,
                ecosystem: match.dep.ecosystem,
                installed_version: match.dep.currentVersion ?? undefined,
                fixed_version: fixedVersion,
                url: `https://osv.dev/vulnerability/${encodeURIComponent(match.id)}`,
                created_at: published,
            },
        });
    }

    // Sort detail-enriched records BEFORE fallback stubs (so a failed/capped "medium" stub never
    // overrides a real detail-enriched "low" advisory), then highest severity first so aliased
    // OSV records (e.g. GHSA critical + RUSTSEC medium) merge into the strongest entry.
    const severityOrder: Record<SourceControlSecurityAlert["severity"], number> = {
        critical: 0,
        high: 1,
        medium: 2,
        low: 3,
        unknown: 4,
    };
    const sortedBySev = [...rawAlerts]
        .sort((a, b) => {
            if (a.hasDetail !== b.hasDetail) {
                return a.hasDetail ? -1 : 1;
            }
            const sevDiff = severityOrder[a.alert.severity] - severityOrder[b.alert.severity];
            if (sevDiff !== 0) {
                return sevDiff;
            }
            const aTime = a.alert.created_at ? Date.parse(a.alert.created_at) : 0;
            const bTime = b.alert.created_at ? Date.parse(b.alert.created_at) : 0;
            const safeATime = Number.isFinite(aTime) ? aTime : 0;
            const safeBTime = Number.isFinite(bTime) ? bTime : 0;
            if (safeATime !== safeBTime) {
                return safeBTime - safeATime;
            }
            return a.alert.id.localeCompare(b.alert.id);
        })
        .map((r) => r.alert);

    const mergedAlerts: SourceControlSecurityAlert[] = [];
    const byRepoPkgAlias = new Map<string, SourceControlSecurityAlert>();
    for (const candidate of sortedBySev) {
        const scope = `${(candidate.repo ?? "").trim().toLowerCase()}|${(candidate.package_name ?? "").trim().toLowerCase()}`;
        const matches = new Set<SourceControlSecurityAlert>();
        for (const id of candidate.advisory_ids) {
            const hit = byRepoPkgAlias.get(`${scope}|${id}`);
            if (hit) {
                matches.add(hit);
            }
        }
        if (matches.size > 0) {
            // Preserve the highest-priority already-merged alert (sortedBySev order:
            // detail-enriched first, then highest severity) regardless of advisory_ids order.
            const matchedList = Array.from(matches).sort(
                (a, b) => mergedAlerts.indexOf(a) - mergedAlerts.indexOf(b),
            );
            const primary = matchedList[0]!;
            const allIds = [...primary.advisory_ids, ...candidate.advisory_ids];
            if (!primary.fixed_version && candidate.fixed_version) {
                primary.fixed_version = candidate.fixed_version;
            }
            for (let i = 1; i < matchedList.length; i++) {
                const redundant = matchedList[i]!;
                allIds.push(...redundant.advisory_ids);
                if (severityOrder[redundant.severity] < severityOrder[primary.severity]) {
                    primary.severity = redundant.severity;
                }
                if (!primary.fixed_version && redundant.fixed_version) {
                    primary.fixed_version = redundant.fixed_version;
                }
                const idx = mergedAlerts.indexOf(redundant);
                if (idx >= 0) {
                    mergedAlerts.splice(idx, 1);
                }
            }
            primary.advisory_ids = orderCanonicalAdvisoryIds(allIds);
            for (const id of primary.advisory_ids) {
                byRepoPkgAlias.set(`${scope}|${id}`, primary);
            }
            continue;
        }
        mergedAlerts.push(candidate);
        for (const id of candidate.advisory_ids) {
            byRepoPkgAlias.set(`${scope}|${id}`, candidate);
        }
    }

    const sorted = sortSecurityAlertsBySeverity(mergedAlerts);
    const incomplete = skippedDetails > 0 || failedDetails > 0;
    const detailParts: string[] = [];
    if (skippedDetails > 0) {
        detailParts.push(
            `Detail lookup capped (${skippedDetails} additional advisories using batch metadata)`,
        );
    }
    if (failedDetails > 0) {
        detailParts.push(
            `Detail lookup failed for ${failedDetails} advisories (using batch metadata)`,
        );
    }
    return {
        alerts: sorted,
        status: {
            source: "osv",
            status: "ok",
            ...(incomplete ? { incomplete: true } : {}),
            ...(detailParts.length > 0 ? { detail: detailParts.join(" · ") } : {}),
            count: sorted.length,
        },
    };
}
