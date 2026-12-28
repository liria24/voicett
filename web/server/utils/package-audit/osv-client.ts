import type {
    PackageEcosystem,
    SecurityScannerStatus,
    SourceControlSecurityAlert,
} from "../../../shared/types/source-control";
import {
    deduplicateSecurityAlerts,
    SECURITY_SEVERITY_ORDER,
} from "../../../shared/utils/security-alerts";
import { orderCanonicalAdvisoryIds } from "../../../shared/utils/security-suppression";
import { isRecord } from "../env";
import { fetchJsonWithTimeout } from "../http-client";
import type { FetchLike } from "../http-client";
import { SOURCE_CONTROL_USER_AGENT } from "../source-control/config";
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

interface UniqueOsvTarget {
    ecosystem: "Go" | "npm" | "crates.io";
    name: string;
    version: string;
    deps: ParsedManifestDependency[];
}

interface OsvBatchMatch {
    id: string;
    modified?: string;
    dep: ParsedManifestDependency;
}

interface OsvVulnPriorityMeta {
    id: string;
    modifiedMs: number;
    hasDirectDep: boolean;
    matchCount: number;
}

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

function collectUniqueOsvTargets(deps: readonly ParsedManifestDependency[]): UniqueOsvTarget[] {
    const uniqueTargets: UniqueOsvTarget[] = [];
    const byKey = new Map<string, UniqueOsvTarget>();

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
        const entry: UniqueOsvTarget = {
            ecosystem: eco,
            name: dep.name,
            version: osvVersion,
            deps: [dep],
        };
        byKey.set(key, entry);
        uniqueTargets.push(entry);
    }
    return uniqueTargets;
}

async function fetchOsvBatchMatches(
    targets: readonly UniqueOsvTarget[],
    fetchImpl: FetchLike,
    budget?: SubrequestBudget,
): Promise<
    { ok: true; matches: Map<string, OsvBatchMatch> } | { ok: false; status: SecurityScannerStatus }
> {
    if (budget && !budget.tryConsume(1, SWR_WRITE_SUBREQUEST_RESERVE)) {
        return {
            ok: false,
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
                    queries: targets.map((target) => ({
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
            ok: false,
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
            ok: false,
            status: {
                source: "osv",
                status: "error",
                detail: `OSV.dev HTTP ${batchRes.status}`,
                count: 0,
            },
        };
    }

    const matches = new Map<string, OsvBatchMatch>();
    for (let i = 0; i < targets.length; i++) {
        const resultItem: unknown = batchRes.data.results[i];
        const target = targets[i]!;
        if (!isRecord(resultItem) || !Array.isArray(resultItem.vulns)) {
            continue;
        }
        for (const v of resultItem.vulns) {
            if (!isRecord(v) || typeof v.id !== "string") {
                continue;
            }
            for (const dep of target.deps) {
                const dedupKey = `${dep.repo}|${v.id}:${dep.name}`;
                if (!matches.has(dedupKey)) {
                    matches.set(dedupKey, {
                        id: v.id,
                        modified: typeof v.modified === "string" ? v.modified : undefined,
                        dep,
                    });
                }
            }
        }
    }

    return { ok: true, matches };
}

async function hydrateOsvDetails(
    matches: ReadonlyMap<string, OsvBatchMatch>,
    fetchImpl: FetchLike,
    options: {
        edgeCache: Cache | null;
        nowMs: number;
        waitUntil?: (promise: Promise<unknown>) => void;
        budget?: SubrequestBudget;
        detailCap: number;
    },
): Promise<{
    detailMap: Map<string, Record<string, unknown>>;
    skippedDetails: number;
    failedDetails: number;
}> {
    const vulnMetaMap = new Map<string, OsvVulnPriorityMeta>();
    for (const entry of matches.values()) {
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
    const uncachedVulns: OsvVulnPriorityMeta[] = [];
    for (const meta of vulnMetaMap.values()) {
        const memHit = readOsvDetailMemory(meta.id, options.nowMs);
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

    const selectedUncached = uncachedVulns.slice(0, options.detailCap);
    let skippedDetails = uncachedVulns.length - selectedUncached.length;
    let failedDetails = 0;

    await runWithConcurrency(selectedUncached, 4, async ({ id: vulnId }) => {
        try {
            if (options.edgeCache) {
                if (options.budget && !options.budget.tryConsume(2, SWR_WRITE_SUBREQUEST_RESERVE)) {
                    if (!options.budget.tryConsume(1, SWR_WRITE_SUBREQUEST_RESERVE)) {
                        skippedDetails++;
                        return;
                    }
                    const edgeHit = await readOsvDetailCache(
                        vulnId,
                        options.edgeCache,
                        options.nowMs,
                    );
                    if (edgeHit) {
                        detailMap.set(vulnId, edgeHit);
                    } else {
                        skippedDetails++;
                    }
                    return;
                }
                const edgeHit = await readOsvDetailCache(vulnId, options.edgeCache, options.nowMs);
                if (edgeHit) {
                    options.budget?.refund(1);
                    detailMap.set(vulnId, edgeHit);
                    return;
                }
            } else if (
                options.budget &&
                !options.budget.tryConsume(1, SWR_WRITE_SUBREQUEST_RESERVE)
            ) {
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
                writeOsvDetailCache(
                    vulnId,
                    options.edgeCache,
                    res.data,
                    options.nowMs,
                    options.waitUntil,
                    options.budget,
                );
            } else {
                failedDetails++;
            }
        } catch (err) {
            failedDetails++;
            console.warn("[package-audit] OSV detail fetch failed", vulnId, err);
        }
    });

    return { detailMap, skippedDetails, failedDetails };
}

function buildAndMergeOsvAlerts(
    matches: ReadonlyMap<string, OsvBatchMatch>,
    detailMap: ReadonlyMap<string, Record<string, unknown>>,
): SourceControlSecurityAlert[] {
    const rawAlerts: Array<{ alert: SourceControlSecurityAlert; hasDetail: boolean }> = [];
    for (const match of matches.values()) {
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
    const sortedBySev = [...rawAlerts]
        .sort((a, b) => {
            if (a.hasDetail !== b.hasDetail) {
                return a.hasDetail ? -1 : 1;
            }
            const sevDiff =
                SECURITY_SEVERITY_ORDER[a.alert.severity] -
                SECURITY_SEVERITY_ORDER[b.alert.severity];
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

    return deduplicateSecurityAlerts(sortedBySev, {
        scopeKey: (alert) =>
            `${(alert.repo ?? "").trim().toLowerCase()}|${(alert.package_name ?? "").trim().toLowerCase()}`,
        includePkgTitle: false,
        promoteIncomingSeverity: false,
    });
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
    const uniqueTargets = collectUniqueOsvTargets(deps);
    if (uniqueTargets.length === 0) {
        return {
            alerts: [],
            status: { source: "osv", status: "ok", count: 0 },
        };
    }

    const batch = await fetchOsvBatchMatches(uniqueTargets, fetchImpl, options?.budget);
    if (!batch.ok) {
        return { alerts: [], status: batch.status };
    }
    if (batch.matches.size === 0) {
        return {
            alerts: [],
            status: { source: "osv", status: "ok", count: 0 },
        };
    }

    const { detailMap, skippedDetails, failedDetails } = await hydrateOsvDetails(
        batch.matches,
        fetchImpl,
        {
            edgeCache: options?.edgeCache ?? null,
            nowMs: options?.nowMs ?? Date.now(),
            waitUntil: options?.waitUntil,
            budget: options?.budget,
            detailCap: Math.max(0, Math.trunc(options?.maxDetailFetches ?? MAX_OSV_DETAIL_FETCHES)),
        },
    );

    const sorted = buildAndMergeOsvAlerts(batch.matches, detailMap);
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
