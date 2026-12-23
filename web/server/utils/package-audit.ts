import type { ForgeProvider } from "forges";
import type {
    PackageAuditSummary,
    PackageDependencyItem,
    PackageEcosystem,
    PackageUpdateKind,
    SecurityScannerStatus,
    SecuritySeverity,
    SourceControlPackagesSnapshot,
    SourceControlSecurityAlert,
} from "../../shared/types/source-control";
import { sortSecurityAlertsBySeverity } from "../../shared/utils/security-alerts";
import { type EnvRecord, isRecord } from "./env";
import {
    createSourceControlProvider,
    makeRepoRef,
    resolveSourceControlConfig,
    SOURCE_CONTROL_USER_AGENT,
} from "./source-control-client";
import type { FetchLike } from "./voicett-client";

export const PACKAGE_AUDIT_CACHE_TTL_MS = 6 * 60 * 60 * 1000; // 6 hours
export const PACKAGE_AUDIT_DEGRADED_CACHE_TTL_MS = 5 * 60 * 1000; // 5 minutes for partial failures
export const MAX_REGISTRY_LOOKUPS = 34;
const MAX_OSV_DETAIL_FETCHES = 8;
const OSV_DETAIL_CACHE_TTL_MS = 24 * 60 * 60 * 1000; // 24 hours
const REGISTRY_CONCURRENCY = 10;
const REGISTRY_TIMEOUT_MS = 4_000;
const OSV_TIMEOUT_MS = 6_000;
const DEFAULT_EDGE_CACHE_ORIGIN = "https://voicett.liria.me";
const MAX_OSV_DETAIL_CACHE_ENTRIES = 128;

const MANIFEST_SPECS = [
    { path: "go.mod", kind: "gomod" },
    { path: "package.json", kind: "packagejson" },
    { path: "web/package.json", kind: "packagejson" },
] as const;

export interface ParsedManifestDependency {
    manifest: string;
    ecosystem: PackageEcosystem;
    name: string;
    section: "direct" | "dev" | "indirect";
    currentSpec: string;
    currentVersion: string | null;
}

export interface ParsedSemver {
    major: number;
    minor: number;
    patch: number;
    prerelease: string | null;
}

interface MemoryCacheEntry<T> {
    value: T;
    expiresAt: number;
}

const packageAuditMemoryCache = new Map<string, MemoryCacheEntry<SourceControlPackagesSnapshot>>();
const osvDetailMemoryCache = new Map<string, MemoryCacheEntry<Record<string, unknown>>>();

interface WorkerCacheStorage {
    default?: Cache;
}

function getEdgeCache(): Cache | null {
    if (typeof caches === "undefined") {
        return null;
    }
    const storage = caches as unknown as WorkerCacheStorage;
    return storage.default ?? null;
}

function edgeCacheRequest(namespace: string, cacheKey: string): Request {
    return new Request(
        `${DEFAULT_EDGE_CACHE_ORIGIN}/__internal-cache/source-control-v2/${namespace}/${encodeURIComponent(cacheKey)}`,
    );
}

async function readPackageCache(
    cacheKey: string,
    edgeCache: Cache | null,
    nowMs: number,
): Promise<SourceControlPackagesSnapshot | null> {
    const hit = packageAuditMemoryCache.get(cacheKey);
    if (hit && hit.expiresAt > nowMs) {
        return hit.value;
    }
    if (edgeCache) {
        try {
            const cachedRes = await edgeCache.match(edgeCacheRequest("packages", cacheKey));
            if (cachedRes) {
                const parsed = (await cachedRes.json()) as SourceControlPackagesSnapshot;
                const ttlMs = isDegradedPackageSnapshot(parsed)
                    ? PACKAGE_AUDIT_DEGRADED_CACHE_TTL_MS
                    : PACKAGE_AUDIT_CACHE_TTL_MS;
                const parsedTs = Date.parse(parsed.fetched_at);
                const expiresAt = Number.isFinite(parsedTs) ? parsedTs + ttlMs : nowMs + ttlMs;
                if (expiresAt > nowMs) {
                    packageAuditMemoryCache.set(cacheKey, { value: parsed, expiresAt });
                    return parsed;
                }
            }
        } catch {
            // Fall through to live audit on edge cache errors.
        }
    }
    return null;
}

function isDegradedPackageSnapshot(snapshot: SourceControlPackagesSnapshot): boolean {
    if (snapshot.error || snapshot.osv_status.status === "error") {
        return true;
    }
    if (snapshot.dependencies.length === 0) {
        return false;
    }
    let lookupErrors = 0;
    for (const dep of snapshot.dependencies) {
        if (dep.error && dep.error !== "Skipped to stay within subrequest budget") {
            lookupErrors++;
        }
    }
    return lookupErrors / snapshot.dependencies.length > 0.2;
}

function writePackageCache(
    cacheKey: string,
    edgeCache: Cache | null,
    value: SourceControlPackagesSnapshot,
    nowMs: number,
    waitUntilFn?: (promise: Promise<unknown>) => void,
): void {
    const ttlMs = isDegradedPackageSnapshot(value)
        ? PACKAGE_AUDIT_DEGRADED_CACHE_TTL_MS
        : PACKAGE_AUDIT_CACHE_TTL_MS;
    const expiresAt = nowMs + ttlMs;
    packageAuditMemoryCache.set(cacheKey, { value, expiresAt });
    if (edgeCache) {
        const maxAgeSeconds = Math.max(1, Math.floor(ttlMs / 1000));
        const putWork = edgeCache
            .put(
                edgeCacheRequest("packages", cacheKey),
                new Response(JSON.stringify(value), {
                    headers: {
                        "Content-Type": "application/json",
                        "Cache-Control": `public, max-age=${maxAgeSeconds}`,
                    },
                }),
            )
            .catch(() => undefined);
        if (waitUntilFn) {
            waitUntilFn(putWork);
        } else {
            void putWork;
        }
    }
}

async function readOsvDetailCache(
    vulnId: string,
    edgeCache: Cache | null,
    nowMs: number,
): Promise<Record<string, unknown> | null> {
    const mem = osvDetailMemoryCache.get(vulnId);
    if (mem && mem.expiresAt > nowMs) {
        return mem.value;
    }
    if (edgeCache) {
        try {
            const cachedRes = await edgeCache.match(edgeCacheRequest("osv-vuln", vulnId));
            if (cachedRes) {
                const parsed: unknown = await cachedRes.json();
                if (isRecord(parsed)) {
                    osvDetailMemoryCache.set(vulnId, {
                        value: parsed,
                        expiresAt: nowMs + OSV_DETAIL_CACHE_TTL_MS,
                    });
                    return parsed;
                }
            }
        } catch {
            // Fall through to live OSV detail lookup.
        }
    }
    return null;
}

function writeOsvDetailCache(
    vulnId: string,
    edgeCache: Cache | null,
    value: Record<string, unknown>,
    nowMs: number,
    waitUntilFn?: (promise: Promise<unknown>) => void,
): void {
    osvDetailMemoryCache.delete(vulnId);
    osvDetailMemoryCache.set(vulnId, { value, expiresAt: nowMs + OSV_DETAIL_CACHE_TTL_MS });
    while (osvDetailMemoryCache.size > MAX_OSV_DETAIL_CACHE_ENTRIES) {
        const oldest = osvDetailMemoryCache.keys().next().value;
        if (oldest === undefined) {
            break;
        }
        osvDetailMemoryCache.delete(oldest);
    }
    if (edgeCache) {
        const maxAgeSeconds = Math.floor(OSV_DETAIL_CACHE_TTL_MS / 1000);
        const putWork = edgeCache
            .put(
                edgeCacheRequest("osv-vuln", vulnId),
                new Response(JSON.stringify(value), {
                    headers: {
                        "Content-Type": "application/json",
                        "Cache-Control": `public, max-age=${maxAgeSeconds}`,
                    },
                }),
            )
            .catch(() => undefined);
        if (waitUntilFn) {
            waitUntilFn(putWork);
        } else {
            void putWork;
        }
    }
}

export function resetPackageAuditCacheForTest(): void {
    packageAuditMemoryCache.clear();
    osvDetailMemoryCache.clear();
}

export function escapeGoModulePath(modulePath: string): string {
    return modulePath.replace(/[A-Z]/g, (ch) => `!${ch.toLowerCase()}`);
}

export function parseSemver(raw: string | null | undefined): ParsedSemver | null {
    if (!raw) {
        return null;
    }
    const cleaned = raw.trim().replace(/^v/i, "");
    const match = /^(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$/.exec(cleaned);
    if (!match) {
        return null;
    }
    return {
        major: Number.parseInt(match[1]!, 10),
        minor: Number.parseInt(match[2]!, 10),
        patch: Number.parseInt(match[3]!, 10),
        prerelease: match[4] ?? null,
    };
}

function comparePrerelease(a: string | null, b: string | null): number {
    if (a === b) {
        return 0;
    }
    if (a === null) {
        return 1; // Release > prerelease
    }
    if (b === null) {
        return -1;
    }
    const aParts = a.split(".");
    const bParts = b.split(".");
    const len = Math.max(aParts.length, bParts.length);
    for (let i = 0; i < len; i++) {
        const ap = aParts[i];
        const bp = bParts[i];
        if (ap === undefined) {
            return -1;
        }
        if (bp === undefined) {
            return 1;
        }
        const aNum = /^\d+$/.test(ap) ? Number.parseInt(ap, 10) : null;
        const bNum = /^\d+$/.test(bp) ? Number.parseInt(bp, 10) : null;
        if (aNum !== null && bNum !== null) {
            if (aNum !== bNum) {
                return aNum - bNum;
            }
        } else if (aNum !== null) {
            return -1;
        } else if (bNum !== null) {
            return 1;
        } else if (ap !== bp) {
            return ap < bp ? -1 : 1;
        }
    }
    return 0;
}

export function compareSemver(a: ParsedSemver, b: ParsedSemver): number {
    if (a.major !== b.major) {
        return a.major - b.major;
    }
    if (a.minor !== b.minor) {
        return a.minor - b.minor;
    }
    if (a.patch !== b.patch) {
        return a.patch - b.patch;
    }
    return comparePrerelease(a.prerelease, b.prerelease);
}

/**
 * Extracts a clean concrete version (major.minor.patch[-pre]) from an npm range specifier.
 * Returns null for non-concrete ranges like `latest`, `^4`, `workspace:*`, or git URLs.
 */
export function extractConcreteNpmVersion(spec: string): string | null {
    const trimmed = spec.trim();
    if (
        !trimmed ||
        trimmed === "latest" ||
        trimmed === "*" ||
        trimmed.startsWith("workspace:") ||
        trimmed.startsWith("file:") ||
        trimmed.startsWith("git+") ||
        trimmed.startsWith("github:") ||
        trimmed.startsWith("http://") ||
        trimmed.startsWith("https://")
    ) {
        return null;
    }
    const stripped = trimmed.replace(/^(?:\^|~|>=|<=|>|<|=)\s*/, "");
    return parseSemver(stripped) ? stripped.replace(/^v/i, "") : null;
}

export function classifyPackageUpdate(
    currentSpec: string,
    currentVersion: string | null,
    latestVersion: string | null,
): PackageUpdateKind {
    const latest = parseSemver(latestVersion);
    if (!latest) {
        return "unknown";
    }

    const current = parseSemver(currentVersion);
    if (!current) {
        // Support major-only npm specs such as "^4" cleanly without flagging false updates.
        const majorOnlyMatch = /^(?:\^|~)?(\d+)$/.exec(currentSpec.trim());
        if (majorOnlyMatch) {
            const pinnedMajor = Number.parseInt(majorOnlyMatch[1]!, 10);
            if (latest.major > pinnedMajor) {
                return "major";
            }
            return "up_to_date";
        }
        return "unknown";
    }

    const cmp = compareSemver(latest, current);
    if (cmp <= 0) {
        return current.prerelease !== null ? "prerelease" : "up_to_date";
    }

    if (latest.major > current.major) {
        return "major";
    }
    if (latest.minor > current.minor) {
        return "minor";
    }
    if (latest.patch > current.patch) {
        return "patch";
    }
    // Same major.minor.patch, moving from prerelease -> stable
    return "patch";
}

export function parseGoMod(content: string): ParsedManifestDependency[] {
    const out: ParsedManifestDependency[] = [];
    const lines = content.split(/\r?\n/);
    let inRequireBlock = false;

    for (const rawLine of lines) {
        const trimmed = rawLine.trim();
        if (!trimmed || trimmed.startsWith("//")) {
            continue;
        }
        if (inRequireBlock) {
            if (trimmed === ")") {
                inRequireBlock = false;
                continue;
            }
            const parsed = parseGoRequireEntry(trimmed);
            if (parsed) {
                out.push(parsed);
            }
            continue;
        }
        if (/^require\s*\($/.test(trimmed)) {
            inRequireBlock = true;
            continue;
        }
        if (trimmed.startsWith("require ")) {
            const rest = trimmed.slice("require ".length).trim();
            const parsed = parseGoRequireEntry(rest);
            if (parsed) {
                out.push(parsed);
            }
        }
    }

    return out;
}

function parseGoRequireEntry(line: string): ParsedManifestDependency | null {
    const commentIdx = line.indexOf("//");
    const comment = commentIdx >= 0 ? line.slice(commentIdx + 2) : "";
    const codePart = (commentIdx >= 0 ? line.slice(0, commentIdx) : line).trim();
    const parts = codePart.split(/\s+/);
    if (parts.length < 2) {
        return null;
    }
    const name = parts[0]!;
    const version = parts[1]!;
    if (!name || !version.startsWith("v")) {
        return null;
    }
    const isIndirect = /\bindirect\b/i.test(comment);
    return {
        manifest: "go.mod",
        ecosystem: "go",
        name,
        section: isIndirect ? "indirect" : "direct",
        currentSpec: version,
        currentVersion: parseSemver(version) ? version : null,
    };
}

export function parsePackageJson(
    content: string,
    manifestPath: string,
): ParsedManifestDependency[] {
    let parsed: unknown;
    try {
        parsed = JSON.parse(content);
    } catch {
        return [];
    }
    if (!isRecord(parsed)) {
        return [];
    }

    const out: ParsedManifestDependency[] = [];
    const sections: Array<{ key: "dependencies" | "devDependencies"; section: "direct" | "dev" }> = [
        { key: "dependencies", section: "direct" },
        { key: "devDependencies", section: "dev" },
    ];

    for (const { key, section } of sections) {
        const map = parsed[key];
        if (!isRecord(map)) {
            continue;
        }
        for (const [name, rawSpec] of Object.entries(map)) {
            if (typeof rawSpec !== "string") {
                continue;
            }
            out.push({
                manifest: manifestPath,
                ecosystem: "npm",
                name,
                section,
                currentSpec: rawSpec,
                currentVersion: extractConcreteNpmVersion(rawSpec),
            });
        }
    }

    return out;
}

function registryPageUrl(ecosystem: PackageEcosystem, name: string): string {
    if (ecosystem === "go") {
        return `https://pkg.go.dev/${name}`;
    }
    return `https://www.npmjs.com/package/${name}`;
}

async function fetchJsonWithTimeout(
    url: string,
    init: RequestInit,
    timeoutMs: number,
    fetchImpl: FetchLike,
): Promise<{ ok: boolean; status: number; data: unknown }> {
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), timeoutMs);
    try {
        const headers = new Headers(init.headers);
        if (!headers.has("user-agent")) {
            headers.set("user-agent", SOURCE_CONTROL_USER_AGENT);
        }
        const res = await fetchImpl(url, {
            ...init,
            headers,
            signal: controller.signal,
        });
        if (!res.ok) {
            return { ok: false, status: res.status, data: null };
        }
        const data: unknown = await res.json();
        return { ok: true, status: res.status, data };
    } finally {
        clearTimeout(timer);
    }
}

async function lookupLatestVersion(
    dep: ParsedManifestDependency,
    fetchImpl: FetchLike,
): Promise<{ latestVersion: string | null; error?: string }> {
    try {
        if (dep.ecosystem === "go") {
            const escaped = escapeGoModulePath(dep.name);
            const url = `https://proxy.golang.org/${escaped}/@latest`;
            const res = await fetchJsonWithTimeout(
                url,
                { method: "GET", headers: { Accept: "application/json" } },
                REGISTRY_TIMEOUT_MS,
                fetchImpl,
            );
            if (!res.ok || !isRecord(res.data) || typeof res.data.Version !== "string") {
                return { latestVersion: null, error: `HTTP ${res.status}` };
            }
            return { latestVersion: res.data.Version };
        }

        const encoded = dep.name
            .split("/")
            .map((segment) => encodeURIComponent(segment))
            .join("/");
        const url = `https://registry.npmjs.org/${encoded}/latest`;
        const res = await fetchJsonWithTimeout(
            url,
            { method: "GET", headers: { Accept: "application/json" } },
            REGISTRY_TIMEOUT_MS,
            fetchImpl,
        );
        if (!res.ok || !isRecord(res.data) || typeof res.data.version !== "string") {
            return { latestVersion: null, error: `HTTP ${res.status}` };
        }
        return { latestVersion: res.data.version };
    } catch (err) {
        return {
            latestVersion: null,
            error: err instanceof Error ? err.message : "lookup failed",
        };
    }
}

async function runWithConcurrency<T, R>(
    items: readonly T[],
    concurrency: number,
    worker: (item: T) => Promise<R>,
): Promise<R[]> {
    const results: R[] = Array.from({ length: items.length });
    let cursor = 0;
    const runners = Array.from({ length: Math.min(concurrency, items.length) }, async () => {
        while (cursor < items.length) {
            const index = cursor++;
            results[index] = await worker(items[index]!);
        }
    });
    await Promise.all(runners);
    return results;
}

function mapOsvSeverity(vuln: Record<string, unknown>): SecuritySeverity {
    if (isRecord(vuln.database_specific) && typeof vuln.database_specific.severity === "string") {
        const raw = vuln.database_specific.severity.trim().toLowerCase();
        if (raw === "critical") {
            return "critical";
        }
        if (raw === "high") {
            return "high";
        }
        if (raw === "moderate" || raw === "medium") {
            return "medium";
        }
        if (raw === "low") {
            return "low";
        }
    }
    if (Array.isArray(vuln.severity)) {
        for (const entry of vuln.severity) {
            if (isRecord(entry) && typeof entry.score === "string") {
                const numeric = Number.parseFloat(entry.score);
                if (Number.isFinite(numeric)) {
                    if (numeric >= 9.0) {
                        return "critical";
                    }
                    if (numeric >= 7.0) {
                        return "high";
                    }
                    if (numeric >= 4.0) {
                        return "medium";
                    }
                    if (numeric > 0) {
                        return "low";
                    }
                }
            }
        }
    }
    return "medium";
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

export async function queryOsvVulnerabilities(
    deps: readonly ParsedManifestDependency[],
    fetchImpl: FetchLike,
    options?: {
        edgeCache?: Cache | null;
        nowMs?: number;
        waitUntil?: (promise: Promise<unknown>) => void;
    },
): Promise<{ alerts: SourceControlSecurityAlert[]; status: SecurityScannerStatus }> {
    // Deduplicate (ecosystem, name, version) before sending batch query.
    const uniqueTargets: Array<{
        ecosystem: "Go" | "npm";
        name: string;
        version: string;
        dep: ParsedManifestDependency;
    }> = [];
    const seen = new Set<string>();

    for (const dep of deps) {
        if (!dep.currentVersion) {
            continue;
        }
        const eco = dep.ecosystem === "go" ? "Go" : "npm";
        // OSV expects Go versions without leading "v".
        const osvVersion =
            dep.ecosystem === "go" ? dep.currentVersion.replace(/^v/i, "") : dep.currentVersion;
        const key = `${eco}:${dep.name}:${osvVersion}`;
        if (seen.has(key)) {
            continue;
        }
        seen.add(key);
        uniqueTargets.push({
            ecosystem: eco,
            name: dep.name,
            version: osvVersion,
            dep,
        });
    }

    if (uniqueTargets.length === 0) {
        return {
            alerts: [],
            status: { source: "osv", status: "ok", count: 0 },
        };
    }

    let batchRes: { ok: boolean; status: number; data: unknown };
    try {
        batchRes = await fetchJsonWithTimeout(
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
            fetchImpl,
        );
    } catch (err) {
        return {
            alerts: [],
            status: {
                source: "osv",
                status: "error",
                detail: err instanceof Error ? err.message : "OSV.dev request failed",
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

    const matchesByVulnId = new Map<
        string,
        {
            id: string;
            modified?: string;
            target: (typeof uniqueTargets)[number];
        }
    >();

    for (let i = 0; i < uniqueTargets.length; i++) {
        const resultItem = batchRes.data.results[i];
        const target = uniqueTargets[i]!;
        if (!isRecord(resultItem) || !Array.isArray(resultItem.vulns)) {
            continue;
        }
        for (const v of resultItem.vulns) {
            if (!isRecord(v) || typeof v.id !== "string") {
                continue;
            }
            const dedupKey = `${v.id}:${target.name}`;
            if (!matchesByVulnId.has(dedupKey)) {
                matchesByVulnId.set(dedupKey, {
                    id: v.id,
                    modified: typeof v.modified === "string" ? v.modified : undefined,
                    target,
                });
            }
        }
    }

    if (matchesByVulnId.size === 0) {
        return {
            alerts: [],
            status: { source: "osv", status: "ok", count: 0 },
        };
    }

    const uniqueVulnIds = Array.from(
        new Set(Array.from(matchesByVulnId.values()).map((entry) => entry.id)),
    ).slice(0, MAX_OSV_DETAIL_FETCHES);

    const detailMap = new Map<string, Record<string, unknown>>();
    const nowMs = options?.nowMs ?? Date.now();
    const edgeCache = options?.edgeCache ?? null;
    await runWithConcurrency(uniqueVulnIds, 4, async (vulnId) => {
        try {
            const cachedDetail = await readOsvDetailCache(vulnId, edgeCache, nowMs);
            if (cachedDetail) {
                detailMap.set(vulnId, cachedDetail);
                return;
            }
            const res = await fetchJsonWithTimeout(
                `https://api.osv.dev/v1/vulns/${encodeURIComponent(vulnId)}`,
                { method: "GET", headers: { Accept: "application/json" } },
                REGISTRY_TIMEOUT_MS,
                fetchImpl,
            );
            if (res.ok && isRecord(res.data)) {
                detailMap.set(vulnId, res.data);
                writeOsvDetailCache(vulnId, edgeCache, res.data, nowMs, options?.waitUntil);
            }
        } catch {
            // Keep minimal batch entry when detail lookup fails.
        }
    });

    const alerts: SourceControlSecurityAlert[] = [];
    for (const match of matchesByVulnId.values()) {
        const detail = detailMap.get(match.id);
        const advisoryIds = new Set<string>([match.id.toUpperCase()]);
        if (detail && Array.isArray(detail.aliases)) {
            for (const alias of detail.aliases) {
                if (typeof alias === "string" && alias.trim().length > 0) {
                    advisoryIds.add(alias.trim().toUpperCase());
                }
            }
        }
        const summary =
            detail && typeof detail.summary === "string" && detail.summary.trim().length > 0
                ? detail.summary.trim()
                : `${match.id} in ${match.target.name}`;
        const severity = detail ? mapOsvSeverity(detail) : "medium";
        const fixedVersion = detail
            ? extractOsvFixedVersion(detail, match.target.name)
            : undefined;
        const published =
            detail && typeof detail.published === "string" ? detail.published : match.modified;

        alerts.push({
            id: `osv:${match.id}:${match.target.name}`,
            advisory_ids: Array.from(advisoryIds),
            source: "osv",
            kind: "dependency",
            severity,
            state: "open",
            title: summary,
            package_name: match.target.name,
            ecosystem: match.target.dep.ecosystem,
            installed_version: match.target.dep.currentVersion ?? undefined,
            fixed_version: fixedVersion,
            url: `https://osv.dev/vulnerability/${encodeURIComponent(match.id)}`,
            created_at: published,
        });
    }

    const sorted = sortSecurityAlertsBySeverity(alerts);
    return {
        alerts: sorted,
        status: { source: "osv", status: "ok", count: sorted.length },
    };
}

function summarizeDependencies(
    deps: readonly PackageDependencyItem[],
    osvCount: number,
): PackageAuditSummary {
    let major = 0;
    let minor = 0;
    let patch = 0;
    let prerelease = 0;
    let upToDate = 0;
    let unknown = 0;

    for (const dep of deps) {
        switch (dep.update_kind) {
            case "major":
                major++;
                break;
            case "minor":
                minor++;
                break;
            case "patch":
                patch++;
                break;
            case "prerelease":
                prerelease++;
                break;
            case "up_to_date":
                upToDate++;
                break;
            default:
                unknown++;
                break;
        }
    }

    return {
        total_direct: deps.length,
        outdated: major + minor + patch,
        major,
        minor,
        patch,
        prerelease,
        up_to_date: upToDate,
        unknown,
        osv_vulnerabilities: osvCount,
    };
}

const UPDATE_KIND_SORT_ORDER: Record<PackageUpdateKind, number> = {
    major: 0,
    minor: 1,
    patch: 2,
    prerelease: 3,
    up_to_date: 4,
    unknown: 5,
};

export interface FetchSourceControlPackagesOptions {
    refresh?: boolean;
    nowMs?: number;
    cacheOrigin?: string;
    waitUntil?: (promise: Promise<unknown>) => void;
    provider?: ForgeProvider;
    fetchImpl?: FetchLike;
    maxRegistryLookups?: number;
}

export async function fetchSourceControlPackagesSnapshot(
    env: EnvRecord,
    options?: FetchSourceControlPackagesOptions,
): Promise<SourceControlPackagesSnapshot> {
    const nowMs = options?.nowMs ?? Date.now();
    const fetchedAt = new Date(nowMs).toISOString();
    const config = resolveSourceControlConfig(env);

    const emptySummary: PackageAuditSummary = {
        total_direct: 0,
        outdated: 0,
        major: 0,
        minor: 0,
        patch: 0,
        prerelease: 0,
        up_to_date: 0,
        unknown: 0,
        osv_vulnerabilities: 0,
    };

    if (!options?.provider && !config.configured) {
        return {
            configured: false,
            available: false,
            fetched_at: fetchedAt,
            cached: false,
            error: config.error,
            missing_env: config.missingEnv,
            repo: config.repoFullName,
            manifests_read: [],
            summary: emptySummary,
            dependencies: [],
            osv_alerts: [],
            osv_status: { source: "osv", status: "unavailable", count: 0 },
            truncated_lookups: false,
        };
    }

    const cacheKey = config.repoFullName;
    const edgeCache = options?.provider || options?.fetchImpl ? null : getEdgeCache();

    if (!options?.refresh) {
        const hit = await readPackageCache(cacheKey, edgeCache, nowMs);
        if (hit) {
            return { ...hit, cached: true };
        }
    }

    const provider =
        options?.provider ??
        createSourceControlProvider(config, {
            readOnly: true,
            waitUntil: options?.waitUntil,
        });
    const repoRef = makeRepoRef(provider, config.repoOwner, config.repoName);
    const fetchImpl = options?.fetchImpl ?? fetch;

    const fileResults = await Promise.allSettled(
        MANIFEST_SPECS.map((spec) =>
            provider.contents.getFile(repoRef, spec.path, { as: "text", metadata: false }),
        ),
    );

    const manifestsRead: string[] = [];
    const allParsed: ParsedManifestDependency[] = [];
    const errors: string[] = [];

    for (let i = 0; i < MANIFEST_SPECS.length; i++) {
        const spec = MANIFEST_SPECS[i]!;
        const settled = fileResults[i];
        if (!settled) {
            continue;
        }
        if (settled.status === "fulfilled") {
            const file = settled.value;
            if (file.encoding === "utf-8") {
                manifestsRead.push(spec.path);
                if (spec.kind === "gomod") {
                    allParsed.push(...parseGoMod(file.content));
                } else {
                    allParsed.push(...parsePackageJson(file.content, spec.path));
                }
            }
        } else {
            const msg =
                settled.reason instanceof Error
                    ? settled.reason.message
                    : `unable to read ${spec.path}`;
            errors.push(`${spec.path}: ${msg}`);
        }
    }

    if (manifestsRead.length === 0) {
        return {
            configured: true,
            available: false,
            fetched_at: fetchedAt,
            cached: false,
            error: errors.join(" · ") || "Failed to read package manifests from repository.",
            repo: config.repoFullName,
            manifests_read: [],
            summary: emptySummary,
            dependencies: [],
            osv_alerts: [],
            osv_status: { source: "osv", status: "unavailable", count: 0 },
            truncated_lookups: false,
        };
    }

    // Direct dependencies (Go direct + npm deps/devDeps) are checked against registries;
    // ALL dependencies (including Go indirect) are scanned via 1 OSV.dev batch request.
    const directDeps = allParsed.filter(
        (dep): dep is ParsedManifestDependency & { section: "direct" | "dev" } =>
            dep.section === "direct" || dep.section === "dev",
    );

    const lookupCap = options?.maxRegistryLookups ?? MAX_REGISTRY_LOOKUPS;
    const toLookup = directDeps.slice(0, lookupCap);
    const overflow = directDeps.slice(lookupCap);

    const [osvResult, lookupResults] = await Promise.all([
        queryOsvVulnerabilities(allParsed, fetchImpl, {
            edgeCache,
            nowMs,
            waitUntil: options?.waitUntil,
        }),
        runWithConcurrency(toLookup, REGISTRY_CONCURRENCY, async (dep) => {
            const lookup = await lookupLatestVersion(dep, fetchImpl);
            const updateKind = classifyPackageUpdate(
                dep.currentSpec,
                dep.currentVersion,
                lookup.latestVersion,
            );
            const item: PackageDependencyItem = {
                manifest: dep.manifest,
                ecosystem: dep.ecosystem,
                name: dep.name,
                section: dep.section,
                current_spec: dep.currentSpec,
                current_version: dep.currentVersion,
                latest_version: lookup.latestVersion,
                update_kind: updateKind,
                registry_url: registryPageUrl(dep.ecosystem, dep.name),
                error: lookup.error,
            };
            return item;
        }),
    ]);

    const overflowItems: PackageDependencyItem[] = overflow.map((dep) => ({
        manifest: dep.manifest,
        ecosystem: dep.ecosystem,
        name: dep.name,
        section: dep.section,
        current_spec: dep.currentSpec,
        current_version: dep.currentVersion,
        latest_version: null,
        update_kind: "unknown",
        registry_url: registryPageUrl(dep.ecosystem, dep.name),
        error: "Skipped to stay within subrequest budget",
    }));

    const dependencies = [...lookupResults, ...overflowItems].sort((a, b) => {
        const kindDiff =
            UPDATE_KIND_SORT_ORDER[a.update_kind] - UPDATE_KIND_SORT_ORDER[b.update_kind];
        if (kindDiff !== 0) {
            return kindDiff;
        }
        return a.name.localeCompare(b.name);
    });

    const snapshot: SourceControlPackagesSnapshot = {
        configured: true,
        available: true,
        fetched_at: fetchedAt,
        cached: false,
        error: errors.length > 0 ? errors.join(" · ") : undefined,
        repo: config.repoFullName,
        manifests_read: manifestsRead,
        summary: summarizeDependencies(dependencies, osvResult.alerts.length),
        dependencies,
        osv_alerts: osvResult.alerts,
        osv_status: osvResult.status,
        truncated_lookups: overflow.length > 0,
    };

    writePackageCache(cacheKey, edgeCache, snapshot, nowMs, options?.waitUntil);
    return snapshot;
}
