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
    invalidateSwrMemoryCache,
    readSwrCache,
    scheduleSwrRevalidation,
    writeSwrCache,
} from "./source-control-cache";
import {
    getCachedInstallationToken,
    makeRepoRef,
    type RepoSlug,
    resolveSourceControlConfig,
    SOURCE_CONTROL_USER_AGENT,
    type SourceControlConfig,
} from "./source-control-client";
import type { FetchLike } from "./voicett-client";

export const PACKAGE_AUDIT_CACHE_TTL_MS = 6 * 60 * 60 * 1000; // 6 hours
export const PACKAGE_AUDIT_DEGRADED_CACHE_TTL_MS = 5 * 60 * 1000; // 5 minutes for partial failures
export const PACKAGE_AUDIT_STALE_GRACE_MS = 48 * 60 * 60 * 1000; // 48 hours SWR grace
export const MAX_REGISTRY_LOOKUPS = 80;
export const MAX_PACKAGE_AUDIT_SUBREQUESTS = 200;
const MAX_OSV_DETAIL_FETCHES = 10;
const OSV_DETAIL_CACHE_TTL_MS = 24 * 60 * 60 * 1000; // 24 hours
const REGISTRY_ITEM_CACHE_TTL_MS = 6 * 60 * 60 * 1000; // 6 hours per-package cache
export const REGISTRY_NEGATIVE_CACHE_TTL_MS = 60 * 60 * 1000; // 1 hour negative cache for 404/unpublished
const REGISTRY_CONCURRENCY = 12;
const REGISTRY_TIMEOUT_MS = 4_500;
const OSV_TIMEOUT_MS = 6_000;
const GITHUB_MANIFEST_TIMEOUT_MS = 10_000;
const DEFAULT_EDGE_CACHE_ORIGIN = "https://voicett.liria.me";
export const MAX_OSV_DETAIL_CACHE_ENTRIES = 128;
export const MAX_REGISTRY_MEMORY_ENTRIES = 512;
const SWR_WRITE_SUBREQUEST_RESERVE = 2;

const MANIFEST_SPECS = [
    { path: "go.mod", alias: "goMod", kind: "gomod" },
    { path: "package.json", alias: "rootPkg", kind: "packagejson" },
    { path: "web/package.json", alias: "webPkg", kind: "packagejson" },
    { path: "Cargo.toml", alias: "cargoToml", kind: "cargotoml" },
] as const;

export interface ParsedManifestDependency {
    repo: string;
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

interface RegistryLookupResult {
    latestVersion: string | null;
    error?: string;
    negativeCacheable?: boolean;
    budgetExhausted?: boolean;
}

/**
 * Tracks combined external fetch + Cloudflare Cache API subrequests per invocation so
 * cold package audits always stay safely below Workers runtime subrequest caps.
 */
export class SubrequestBudget {
    private used = 0;
    readonly limit: number;

    constructor(limit: number) {
        this.limit = Math.max(0, Math.trunc(limit));
    }

    get consumed(): number {
        return this.used;
    }

    get remaining(): number {
        return Math.max(0, this.limit - this.used);
    }

    tryConsume(count = 1, reserve = 0): boolean {
        if (count <= 0) {
            return true;
        }
        if (this.used + count + reserve > this.limit) {
            return false;
        }
        this.used += count;
        return true;
    }

    refund(count = 1): void {
        if (count <= 0) {
            return;
        }
        this.used = Math.max(0, this.used - count);
    }
}

const osvDetailMemoryCache = new Map<string, MemoryCacheEntry<Record<string, unknown>>>();
const registryItemMemoryCache = new Map<string, MemoryCacheEntry<RegistryLookupResult>>();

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
        `${DEFAULT_EDGE_CACHE_ORIGIN}/__internal-cache/source-control-v3/${namespace}/${encodeURIComponent(cacheKey)}`,
    );
}

function scheduleWork(
    work: Promise<unknown>,
    waitUntilFn?: (promise: Promise<unknown>) => void,
): void {
    if (waitUntilFn) {
        waitUntilFn(work);
    } else {
        void work;
    }
}

function setBoundedExpiringCache<T>(
    map: Map<string, MemoryCacheEntry<T>>,
    key: string,
    entry: MemoryCacheEntry<T>,
    nowMs: number,
    maxEntries: number,
): void {
    map.delete(key);
    map.set(key, entry);
    if (map.size <= maxEntries) {
        return;
    }
    for (const [candidateKey, candidate] of map) {
        if (candidate.expiresAt <= nowMs) {
            map.delete(candidateKey);
        }
    }
    while (map.size > maxEntries) {
        const oldest = map.keys().next().value;
        if (oldest === undefined) {
            break;
        }
        map.delete(oldest);
    }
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
    return lookupErrors / snapshot.dependencies.length > 0.25;
}

function readOsvDetailMemory(vulnId: string, nowMs: number): Record<string, unknown> | null {
    const mem = osvDetailMemoryCache.get(vulnId);
    if (!mem) {
        return null;
    }
    if (mem.expiresAt > nowMs) {
        osvDetailMemoryCache.delete(vulnId);
        osvDetailMemoryCache.set(vulnId, mem);
        return mem.value;
    }
    osvDetailMemoryCache.delete(vulnId);
    return null;
}

async function readOsvDetailCache(
    vulnId: string,
    edgeCache: Cache | null,
    nowMs: number,
): Promise<Record<string, unknown> | null> {
    const memHit = readOsvDetailMemory(vulnId, nowMs);
    if (memHit) {
        return memHit;
    }
    if (edgeCache) {
        try {
            const cachedRes = await edgeCache.match(edgeCacheRequest("osv-vuln", vulnId));
            if (cachedRes) {
                const raw: unknown = await cachedRes.json();
                if (
                    isRecord(raw) &&
                    "value" in raw &&
                    isRecord(raw.value) &&
                    typeof raw.expiresAt === "number"
                ) {
                    if (raw.expiresAt > nowMs) {
                        setBoundedExpiringCache(
                            osvDetailMemoryCache,
                            vulnId,
                            { value: raw.value, expiresAt: raw.expiresAt },
                            nowMs,
                            MAX_OSV_DETAIL_CACHE_ENTRIES,
                        );
                        return raw.value;
                    }
                    return null;
                }
                // Backward compatibility with legacy un-enveloped Edge Cache entries.
                if (isRecord(raw)) {
                    setBoundedExpiringCache(
                        osvDetailMemoryCache,
                        vulnId,
                        { value: raw, expiresAt: nowMs + OSV_DETAIL_CACHE_TTL_MS },
                        nowMs,
                        MAX_OSV_DETAIL_CACHE_ENTRIES,
                    );
                    return raw;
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
    budget?: SubrequestBudget,
): void {
    const expiresAt = nowMs + OSV_DETAIL_CACHE_TTL_MS;
    setBoundedExpiringCache(
        osvDetailMemoryCache,
        vulnId,
        { value, expiresAt },
        nowMs,
        MAX_OSV_DETAIL_CACHE_ENTRIES,
    );
    if (edgeCache && (!budget || budget.tryConsume(1, SWR_WRITE_SUBREQUEST_RESERVE))) {
        const maxAgeSeconds = Math.floor(OSV_DETAIL_CACHE_TTL_MS / 1000);
        scheduleWork(
            edgeCache
                .put(
                    edgeCacheRequest("osv-vuln", vulnId),
                    new Response(JSON.stringify({ value, expiresAt }), {
                        headers: {
                            "Content-Type": "application/json",
                            "Cache-Control": `public, max-age=${maxAgeSeconds}`,
                        },
                    }),
                )
                .catch(() => undefined),
            waitUntilFn,
        );
    }
}

function readRegistryItemMemory(key: string, nowMs: number): RegistryLookupResult | null {
    const mem = registryItemMemoryCache.get(key);
    if (!mem) {
        return null;
    }
    if (mem.expiresAt > nowMs) {
        registryItemMemoryCache.delete(key);
        registryItemMemoryCache.set(key, mem);
        return mem.value;
    }
    registryItemMemoryCache.delete(key);
    return null;
}

async function readRegistryItemCache(
    key: string,
    edgeCache: Cache | null,
    nowMs: number,
): Promise<RegistryLookupResult | null> {
    const memHit = readRegistryItemMemory(key, nowMs);
    if (memHit) {
        return memHit;
    }
    if (edgeCache) {
        try {
            const res = await edgeCache.match(edgeCacheRequest("registry-latest", key));
            if (res) {
                const raw: unknown = await res.json();
                if (
                    isRecord(raw) &&
                    "value" in raw &&
                    isRecord(raw.value) &&
                    typeof raw.expiresAt === "number" &&
                    (typeof raw.value.latestVersion === "string" ||
                        raw.value.latestVersion === null)
                ) {
                    if (raw.expiresAt <= nowMs) {
                        return null;
                    }
                    const value: RegistryLookupResult = {
                        latestVersion: raw.value.latestVersion,
                        error:
                            typeof raw.value.error === "string" ? raw.value.error : undefined,
                    };
                    setBoundedExpiringCache(
                        registryItemMemoryCache,
                        key,
                        { value, expiresAt: raw.expiresAt },
                        nowMs,
                        MAX_REGISTRY_MEMORY_ENTRIES,
                    );
                    return value;
                }
                // Backward compatibility with legacy un-enveloped Edge Cache entries.
                if (
                    isRecord(raw) &&
                    (typeof raw.latestVersion === "string" || raw.latestVersion === null)
                ) {
                    const value: RegistryLookupResult = {
                        latestVersion: raw.latestVersion,
                        error: typeof raw.error === "string" ? raw.error : undefined,
                    };
                    setBoundedExpiringCache(
                        registryItemMemoryCache,
                        key,
                        { value, expiresAt: nowMs + REGISTRY_ITEM_CACHE_TTL_MS },
                        nowMs,
                        MAX_REGISTRY_MEMORY_ENTRIES,
                    );
                    return value;
                }
            }
        } catch {
            // Fall through to live lookup.
        }
    }
    return null;
}

function writeRegistryItemCache(
    key: string,
    edgeCache: Cache | null,
    value: RegistryLookupResult,
    nowMs: number,
    waitUntilFn?: (promise: Promise<unknown>) => void,
    budget?: SubrequestBudget,
): void {
    const ttlMs = value.latestVersion
        ? REGISTRY_ITEM_CACHE_TTL_MS
        : value.negativeCacheable
          ? REGISTRY_NEGATIVE_CACHE_TTL_MS
          : 0;
    if (ttlMs <= 0) {
        return;
    }

    const stored: RegistryLookupResult = {
        latestVersion: value.latestVersion,
        ...(value.error ? { error: value.error } : {}),
    };
    const expiresAt = nowMs + ttlMs;
    setBoundedExpiringCache(
        registryItemMemoryCache,
        key,
        { value: stored, expiresAt },
        nowMs,
        MAX_REGISTRY_MEMORY_ENTRIES,
    );
    if (edgeCache && (!budget || budget.tryConsume(1, SWR_WRITE_SUBREQUEST_RESERVE))) {
        const maxAgeSeconds = Math.max(60, Math.floor(ttlMs / 1000));
        scheduleWork(
            edgeCache
                .put(
                    edgeCacheRequest("registry-latest", key),
                    new Response(JSON.stringify({ value: stored, expiresAt }), {
                        headers: {
                            "Content-Type": "application/json",
                            "Cache-Control": `public, max-age=${maxAgeSeconds}`,
                        },
                    }),
                )
                .catch(() => undefined),
            waitUntilFn,
        );
    }
}

export function getPackageAuditMemoryCacheSizesForTest(): {
    osvDetails: number;
    registryItems: number;
} {
    return {
        osvDetails: osvDetailMemoryCache.size,
        registryItems: registryItemMemoryCache.size,
    };
}

export function resetPackageAuditCacheForTest(): void {
    osvDetailMemoryCache.clear();
    registryItemMemoryCache.clear();
    invalidateSwrMemoryCache("packages:");
}

export function escapeGoModulePath(modulePath: string): string {
    return modulePath.replace(/[A-Z]/g, (ch) => `!${ch.toLowerCase()}`);
}

/**
 * Computes the crates.io sparse index path per Cargo RFC 2789.
 */
export function cratesIndexPath(crateName: string): string {
    const lower = crateName.trim().toLowerCase();
    if (lower.length === 1) {
        return `1/${lower}`;
    }
    if (lower.length === 2) {
        return `2/${lower}`;
    }
    if (lower.length === 3) {
        return `3/${lower.charAt(0)}/${lower}`;
    }
    return `${lower.slice(0, 2)}/${lower.slice(2, 4)}/${lower}`;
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

/**
 * Extracts a concrete semver string from a Cargo version requirement such as
 * `"1.0.99"`, `"=0.0.16"`, `"^0.13.1"`, `"3.0.0-beta.2"`, or `"1.40"` (-> `"1.40.0"`).
 */
export function extractConcreteCargoVersion(spec: string): string | null {
    const trimmed = spec.trim();
    if (!trimmed || trimmed === "*" || trimmed.includes(",")) {
        return null;
    }
    const stripped = trimmed.replace(/^(?:\^|~|>=|<=|>|<|=)\s*/, "");
    if (parseSemver(stripped)) {
        return stripped.replace(/^v/i, "");
    }
    const twoPart = /^(\d+)\.(\d+)$/.exec(stripped);
    if (twoPart) {
        return `${twoPart[1]}.${twoPart[2]}.0`;
    }
    return null;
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
        // Support major-only specs such as "^4" or "1" cleanly without flagging false updates.
        const majorOnlyMatch = /^(?:\^|~|=)?(\d+)$/.exec(currentSpec.trim());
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

interface GoReplaceRule {
    oldPath: string;
    oldVersion?: string;
    newTarget: string;
    newVersion?: string;
    isLocal: boolean;
}

function parseGoReplaceRule(code: string): GoReplaceRule | null {
    const arrowIdx = code.indexOf("=>");
    if (arrowIdx <= 0) {
        return null;
    }
    const leftTokens = code.slice(0, arrowIdx).trim().split(/\s+/).filter(Boolean);
    const rightTokens = code.slice(arrowIdx + 2).trim().split(/\s+/).filter(Boolean);
    if (leftTokens.length === 0 || rightTokens.length === 0) {
        return null;
    }
    const oldPath = leftTokens[0]!;
    const oldVersion = leftTokens[1];
    const newTarget = rightTokens[0]!;
    const newVersion = rightTokens[1];
    const isLocal =
        !newVersion ||
        newTarget.startsWith("./") ||
        newTarget.startsWith("../") ||
        newTarget.startsWith("/");
    return {
        oldPath,
        oldVersion,
        newTarget,
        newVersion,
        isLocal,
    };
}

export function parseGoMod(content: string, repo = ""): ParsedManifestDependency[] {
    const out: ParsedManifestDependency[] = [];
    const replaces: GoReplaceRule[] = [];
    const lines = content.split(/\r?\n/);
    let blockMode: "none" | "require" | "replace" = "none";

    for (const rawLine of lines) {
        const trimmed = rawLine.trim();
        if (!trimmed || trimmed.startsWith("//")) {
            continue;
        }
        const commentIdx = trimmed.indexOf("//");
        const code = (commentIdx >= 0 ? trimmed.slice(0, commentIdx) : trimmed).trim();
        if (!code) {
            continue;
        }

        if (blockMode === "require") {
            if (code === ")") {
                blockMode = "none";
                continue;
            }
            const parsed = parseGoRequireEntry(trimmed, repo);
            if (parsed) {
                out.push(parsed);
            }
            continue;
        }
        if (blockMode === "replace") {
            if (code === ")") {
                blockMode = "none";
                continue;
            }
            const rule = parseGoReplaceRule(code);
            if (rule) {
                replaces.push(rule);
            }
            continue;
        }

        if (/^require\s*\($/.test(code)) {
            blockMode = "require";
            continue;
        }
        if (/^replace\s*\($/.test(code)) {
            blockMode = "replace";
            continue;
        }
        if (code.startsWith("require ")) {
            const rest = trimmed.slice(trimmed.indexOf("require") + "require".length).trim();
            const parsed = parseGoRequireEntry(rest, repo);
            if (parsed) {
                out.push(parsed);
            }
            continue;
        }
        if (code.startsWith("replace ")) {
            const rule = parseGoReplaceRule(code.slice("replace ".length).trim());
            if (rule) {
                replaces.push(rule);
            }
        }
    }

    if (replaces.length === 0) {
        return out;
    }

    const resolved: ParsedManifestDependency[] = [];
    for (const dep of out) {
        // Specific version replace takes precedence over wildcard module replace.
        const matchedRule =
            replaces.find((r) => r.oldPath === dep.name && r.oldVersion === dep.currentSpec) ??
            replaces.find((r) => r.oldPath === dep.name && !r.oldVersion);
        if (!matchedRule) {
            resolved.push(dep);
            continue;
        }
        if (matchedRule.isLocal || !matchedRule.newVersion) {
            // Skip local filesystem replacements so registries/OSV aren't queried with stale versions.
            continue;
        }
        resolved.push({
            ...dep,
            name: matchedRule.newTarget,
            currentSpec: matchedRule.newVersion,
            currentVersion: parseSemver(matchedRule.newVersion) ? matchedRule.newVersion : null,
        });
    }

    return resolved;
}

function parseGoRequireEntry(line: string, repo: string): ParsedManifestDependency | null {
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
        repo,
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
    repo = "",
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
                repo,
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

function stripTomlComment(line: string): string {
    let inDouble = false;
    let inSingle = false;
    let escaped = false;
    for (let i = 0; i < line.length; i++) {
        const ch = line.charAt(i);
        if (escaped) {
            escaped = false;
            continue;
        }
        if (inDouble) {
            if (ch === "\\") {
                escaped = true;
            } else if (ch === '"') {
                inDouble = false;
            }
            continue;
        }
        if (inSingle) {
            if (ch === "'") {
                inSingle = false;
            }
            continue;
        }
        if (ch === '"') {
            inDouble = true;
        } else if (ch === "'") {
            inSingle = true;
        } else if (ch === "#") {
            return line.slice(0, i);
        }
    }
    return line;
}

function countBraceDelta(line: string): number {
    let delta = 0;
    let inDouble = false;
    let inSingle = false;
    let escaped = false;
    for (let i = 0; i < line.length; i++) {
        const ch = line.charAt(i);
        if (escaped) {
            escaped = false;
            continue;
        }
        if (inDouble) {
            if (ch === "\\") {
                escaped = true;
            } else if (ch === '"') {
                inDouble = false;
            }
            continue;
        }
        if (inSingle) {
            if (ch === "'") {
                inSingle = false;
            }
            continue;
        }
        if (ch === '"') {
            inDouble = true;
        } else if (ch === "'") {
            inSingle = true;
        } else if (ch === "{") {
            delta++;
        } else if (ch === "}") {
            delta--;
        }
    }
    return delta;
}

function readTomlQuotedString(
    input: string,
    startIdx: number,
): { value: string; nextIdx: number } | null {
    const quote = input.charAt(startIdx);
    if (quote !== '"' && quote !== "'") {
        return null;
    }
    let out = "";
    let i = startIdx + 1;
    while (i < input.length) {
        const ch = input.charAt(i);
        if (quote === '"' && ch === "\\" && i + 1 < input.length) {
            const next = input.charAt(i + 1);
            out += next === "n" ? "\n" : next === "t" ? "\t" : next;
            i += 2;
            continue;
        }
        if (ch === quote) {
            return { value: out, nextIdx: i + 1 };
        }
        out += ch;
        i++;
    }
    return null;
}

function parseTomlStringLiteral(raw: string): string | null {
    const trimmed = raw.trim();
    if (trimmed.length < 2) {
        return null;
    }
    const parsed = readTomlQuotedString(trimmed, 0);
    if (!parsed || parsed.nextIdx !== trimmed.length) {
        return null;
    }
    return parsed.value;
}

function parseTomlHeaderSegments(header: string): string[] {
    const segments: string[] = [];
    let i = 0;
    const len = header.length;

    while (i < len) {
        while (i < len && (header.charAt(i) === " " || header.charAt(i) === "\t")) {
            i++;
        }
        if (i >= len) {
            break;
        }
        const ch = header.charAt(i);
        if (ch === '"' || ch === "'") {
            const quoted = readTomlQuotedString(header, i);
            if (!quoted) {
                return [];
            }
            segments.push(quoted.value);
            i = quoted.nextIdx;
        } else {
            const start = i;
            while (
                i < len &&
                header.charAt(i) !== "." &&
                header.charAt(i) !== " " &&
                header.charAt(i) !== "\t"
            ) {
                i++;
            }
            const bare = header.slice(start, i);
            if (!bare) {
                return [];
            }
            segments.push(bare);
        }
        while (i < len && (header.charAt(i) === " " || header.charAt(i) === "\t")) {
            i++;
        }
        if (i < len) {
            if (header.charAt(i) !== ".") {
                return [];
            }
            i++;
        }
    }

    return segments;
}

function splitTopLevelTomlKeyValue(line: string): { key: string; value: string } | null {
    let i = 0;
    const len = line.length;
    while (i < len && (line.charAt(i) === " " || line.charAt(i) === "\t")) {
        i++;
    }
    if (i >= len) {
        return null;
    }
    let key: string;
    const first = line.charAt(i);
    if (first === '"' || first === "'") {
        const quoted = readTomlQuotedString(line, i);
        if (!quoted) {
            return null;
        }
        key = quoted.value;
        i = quoted.nextIdx;
    } else {
        const start = i;
        while (i < len && /[A-Za-z0-9_-]/.test(line.charAt(i))) {
            i++;
        }
        key = line.slice(start, i);
        if (!key) {
            return null;
        }
    }
    while (i < len && (line.charAt(i) === " " || line.charAt(i) === "\t")) {
        i++;
    }
    if (i >= len || line.charAt(i) !== "=") {
        return null;
    }
    const value = line.slice(i + 1).trim();
    return { key, value };
}

/**
 * Parses top-level `key = value` pairs inside a TOML inline table `{ ... }` without
 * false-matching hyphenated keys or tokens inside string literals / nested structures.
 */
function parseInlineTomlTable(
    inner: string,
): Map<string, { raw: string; stringValue: string | null }> {
    const result = new Map<string, { raw: string; stringValue: string | null }>();
    let i = 0;
    const len = inner.length;

    while (i < len) {
        while (
            i < len &&
            (inner.charAt(i) === " " ||
                inner.charAt(i) === "\t" ||
                inner.charAt(i) === "\r" ||
                inner.charAt(i) === "\n" ||
                inner.charAt(i) === ",")
        ) {
            i++;
        }
        if (i >= len) {
            break;
        }

        // Parse key (bare or quoted).
        let key: string;
        const ch = inner.charAt(i);
        if (ch === '"' || ch === "'") {
            const quoted = readTomlQuotedString(inner, i);
            if (!quoted) {
                break;
            }
            key = quoted.value;
            i = quoted.nextIdx;
        } else {
            const keyStart = i;
            while (i < len && /[A-Za-z0-9_-]/.test(inner.charAt(i))) {
                i++;
            }
            key = inner.slice(keyStart, i);
            if (!key) {
                // Skip unexpected token until next comma at depth 0.
                while (i < len && inner.charAt(i) !== ",") {
                    i++;
                }
                continue;
            }
        }

        while (i < len && (inner.charAt(i) === " " || inner.charAt(i) === "\t")) {
            i++;
        }
        if (i >= len || inner.charAt(i) !== "=") {
            break;
        }
        i++; // skip '='
        while (i < len && (inner.charAt(i) === " " || inner.charAt(i) === "\t")) {
            i++;
        }

        // Scan value respecting quotes, nested braces, and nested brackets.
        const valStart = i;
        let braceDepth = 0;
        let bracketDepth = 0;
        let inDouble = false;
        let inSingle = false;
        let escaped = false;
        while (i < len) {
            const c = inner.charAt(i);
            if (escaped) {
                escaped = false;
                i++;
                continue;
            }
            if (inDouble) {
                if (c === "\\") {
                    escaped = true;
                } else if (c === '"') {
                    inDouble = false;
                }
                i++;
                continue;
            }
            if (inSingle) {
                if (c === "'") {
                    inSingle = false;
                }
                i++;
                continue;
            }
            if (c === '"') {
                inDouble = true;
            } else if (c === "'") {
                inSingle = true;
            } else if (c === "{") {
                braceDepth++;
            } else if (c === "}") {
                braceDepth = Math.max(0, braceDepth - 1);
            } else if (c === "[") {
                bracketDepth++;
            } else if (c === "]") {
                bracketDepth = Math.max(0, bracketDepth - 1);
            } else if (c === "," && braceDepth === 0 && bracketDepth === 0) {
                break;
            }
            i++;
        }

        const rawValue = inner.slice(valStart, i).trim();
        result.set(key, {
            raw: rawValue,
            stringValue: parseTomlStringLiteral(rawValue),
        });
        if (i < len && inner.charAt(i) === ",") {
            i++;
        }
    }

    return result;
}

function classifyDepTableSection(segment: string): "direct" | "dev" | null {
    if (segment === "dependencies" || segment === "build-dependencies") {
        return "direct";
    }
    if (segment === "dev-dependencies") {
        return "dev";
    }
    return null;
}

/**
 * Parses Cargo.toml `[dependencies]`, `[dev-dependencies]`, `[build-dependencies]`,
 * `[workspace.dependencies]`, target-scoped dependency tables (`[target.'...'.dependencies]`),
 * and sub-table entries (including quoted keys and target sub-tables). Handles `package = "..."`
 * crate renames and skips local `path` / `git` dependencies without a crates.io version.
 */
export function parseCargoToml(
    content: string,
    manifestPath = "Cargo.toml",
    repo = "",
): ParsedManifestDependency[] {
    const out: ParsedManifestDependency[] = [];
    const lines = content.split(/\r?\n/);

    type TableMode =
        | { kind: "none" }
        | { kind: "deps"; section: "direct" | "dev" }
        | {
              kind: "subdep";
              section: "direct" | "dev";
              keyName: string;
              packageName?: string;
              version?: string;
              isLocalOrGit: boolean;
          };

    let mode: TableMode = { kind: "none" };

    const flushSubdep = (): void => {
        if (mode.kind !== "subdep") {
            return;
        }
        if (mode.version && !mode.isLocalOrGit) {
            const crateName = mode.packageName ?? mode.keyName;
            out.push({
                repo,
                manifest: manifestPath,
                ecosystem: "cargo",
                name: crateName,
                section: mode.section,
                currentSpec: mode.version,
                currentVersion: extractConcreteCargoVersion(mode.version),
            });
        }
    };

    const classifyHeader = (header: string): TableMode => {
        const segs = parseTomlHeaderSegments(header.trim());
        if (segs.length === 0) {
            return { kind: "none" };
        }
        if (segs.length === 1) {
            const section = classifyDepTableSection(segs[0]!);
            return section ? { kind: "deps", section } : { kind: "none" };
        }
        if (segs.length === 2) {
            if (segs[0] === "workspace") {
                const section = classifyDepTableSection(segs[1]!);
                return section ? { kind: "deps", section } : { kind: "none" };
            }
            const section = classifyDepTableSection(segs[0]!);
            if (section) {
                return {
                    kind: "subdep",
                    section,
                    keyName: segs[1]!,
                    isLocalOrGit: false,
                };
            }
            return { kind: "none" };
        }
        if (segs.length === 3) {
            if (segs[0] === "workspace") {
                const section = classifyDepTableSection(segs[1]!);
                if (section) {
                    return {
                        kind: "subdep",
                        section,
                        keyName: segs[2]!,
                        isLocalOrGit: false,
                    };
                }
            }
            if (segs[0] === "target") {
                const section = classifyDepTableSection(segs[2]!);
                if (section) {
                    return { kind: "deps", section };
                }
            }
            return { kind: "none" };
        }
        if (segs.length === 4 && segs[0] === "target") {
            const section = classifyDepTableSection(segs[2]!);
            if (section) {
                return {
                    kind: "subdep",
                    section,
                    keyName: segs[3]!,
                    isLocalOrGit: false,
                };
            }
        }
        return { kind: "none" };
    };

    let pendingLine = "";
    let pendingBraceBalance = 0;
    const logicalLines: string[] = [];
    for (const raw of lines) {
        const stripped = stripTomlComment(raw).trim();
        if (!stripped) {
            continue;
        }
        if (pendingLine) {
            pendingLine += ` ${stripped}`;
            pendingBraceBalance += countBraceDelta(stripped);
            if (pendingBraceBalance <= 0) {
                logicalLines.push(pendingLine);
                pendingLine = "";
                pendingBraceBalance = 0;
            }
            continue;
        }
        const delta = countBraceDelta(stripped);
        if (delta > 0) {
            pendingLine = stripped;
            pendingBraceBalance = delta;
            continue;
        }
        logicalLines.push(stripped);
    }
    if (pendingLine) {
        logicalLines.push(pendingLine);
    }

    for (const line of logicalLines) {
        if (line.startsWith("[[")) {
            flushSubdep();
            mode = { kind: "none" };
            continue;
        }
        if (line.startsWith("[") && line.endsWith("]")) {
            flushSubdep();
            mode = classifyHeader(line.slice(1, -1));
            continue;
        }

        const kv = splitTopLevelTomlKeyValue(line);
        if (!kv) {
            continue;
        }
        const { key, value } = kv;

        if (mode.kind === "subdep") {
            if (key === "version") {
                const str = parseTomlStringLiteral(value);
                if (str) {
                    mode.version = str;
                }
            } else if (key === "package") {
                const str = parseTomlStringLiteral(value);
                if (str) {
                    mode.packageName = str;
                }
            } else if (key === "git" || key === "path") {
                mode.isLocalOrGit = true;
            }
            continue;
        }

        if (mode.kind !== "deps") {
            continue;
        }

        const directSpec = parseTomlStringLiteral(value);
        if (directSpec) {
            out.push({
                repo,
                manifest: manifestPath,
                ecosystem: "cargo",
                name: key,
                section: mode.section,
                currentSpec: directSpec,
                currentVersion: extractConcreteCargoVersion(directSpec),
            });
            continue;
        }

        if (value.startsWith("{") && value.endsWith("}")) {
            const fields = parseInlineTomlTable(value.slice(1, -1));
            const version = fields.get("version")?.stringValue ?? null;
            const hasGitOrPath = fields.has("git") || fields.has("path");
            if (!version || hasGitOrPath) {
                continue;
            }
            const renamed = fields.get("package")?.stringValue ?? null;
            out.push({
                repo,
                manifest: manifestPath,
                ecosystem: "cargo",
                name: renamed ?? key,
                section: mode.section,
                currentSpec: version,
                currentVersion: extractConcreteCargoVersion(version),
            });
        }
    }

    flushSubdep();
    return out;
}

const CRATES_INDEX_YANKED_TRUE_RE = /"yanked"\s*:\s*true(?:\s*[,}])/;
const CRATES_INDEX_VERS_RE = /"vers"\s*:\s*"([^"]+)"/;

/**
 * Parses NDJSON content returned by `https://index.crates.io/...` and selects the
 * highest non-yanked stable semver (falling back to highest non-yanked prerelease).
 * Scans backward from the end and avoids `JSON.parse` on historical lines that cannot
 * improve the best candidate already found.
 */
export function parseCratesIndexLatest(ndjson: string): string | null {
    let bestStable: { raw: string; parsed: ParsedSemver } | null = null;
    let bestPre: { raw: string; parsed: ParsedSemver } | null = null;

    let end = ndjson.length;
    while (end > 0) {
        const nlIdx = ndjson.lastIndexOf("\n", end - 1);
        const start = nlIdx >= 0 ? nlIdx + 1 : 0;
        const trimmed = ndjson.slice(start, end).trim();
        end = nlIdx >= 0 ? nlIdx : 0;

        if (!trimmed) {
            continue;
        }
        // Fast-skip yanked entries before allocating parsed JSON objects.
        if (CRATES_INDEX_YANKED_TRUE_RE.test(trimmed)) {
            continue;
        }

        // Fast-peek version string so historical releases lower than bestStable skip JSON.parse.
        const versMatch = CRATES_INDEX_VERS_RE.exec(trimmed);
        if (versMatch?.[1]) {
            const peeked = parseSemver(versMatch[1]);
            if (peeked) {
                if (peeked.prerelease === null) {
                    if (bestStable && compareSemver(peeked, bestStable.parsed) <= 0) {
                        continue;
                    }
                } else {
                    if (bestStable !== null) {
                        continue;
                    }
                    if (bestPre && compareSemver(peeked, bestPre.parsed) <= 0) {
                        continue;
                    }
                }
            }
        }

        let entry: unknown;
        try {
            entry = JSON.parse(trimmed);
        } catch {
            continue;
        }
        if (!isRecord(entry) || entry.yanked === true || typeof entry.vers !== "string") {
            continue;
        }
        const parsed = parseSemver(entry.vers);
        if (!parsed) {
            continue;
        }
        if (parsed.prerelease === null) {
            if (!bestStable || compareSemver(parsed, bestStable.parsed) > 0) {
                bestStable = { raw: entry.vers, parsed };
            }
        } else if (!bestPre || compareSemver(parsed, bestPre.parsed) > 0) {
            bestPre = { raw: entry.vers, parsed };
        }
    }

    return bestStable?.raw ?? bestPre?.raw ?? null;
}

function registryPageUrl(ecosystem: PackageEcosystem, name: string): string {
    if (ecosystem === "go") {
        return `https://pkg.go.dev/${name}`;
    }
    if (ecosystem === "cargo") {
        return `https://crates.io/crates/${encodeURIComponent(name)}`;
    }
    return `https://www.npmjs.com/package/${name}`;
}

async function fetchTextWithTimeout(
    url: string,
    init: RequestInit,
    timeoutMs: number,
    fetchImpl: FetchLike,
): Promise<{ ok: boolean; status: number; text: string }> {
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
            await res.body?.cancel().catch(() => undefined);
            return { ok: false, status: res.status, text: "" };
        }
        const text = await res.text();
        return { ok: true, status: res.status, text };
    } finally {
        clearTimeout(timer);
    }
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
            await res.body?.cancel().catch(() => undefined);
            return { ok: false, status: res.status, data: null };
        }
        const data: unknown = await res.json();
        return { ok: true, status: res.status, data };
    } finally {
        clearTimeout(timer);
    }
}

async function lookupLatestVersion(
    ecosystem: PackageEcosystem,
    name: string,
    fetchImpl: FetchLike,
    options?: {
        edgeCache?: Cache | null;
        nowMs?: number;
        waitUntil?: (promise: Promise<unknown>) => void;
        budget?: SubrequestBudget;
    },
): Promise<RegistryLookupResult> {
    const nowMs = options?.nowMs ?? Date.now();
    const edgeCache = options?.edgeCache ?? null;
    const budget = options?.budget;
    const itemKey = `${ecosystem}:${name}`;

    const memHit = readRegistryItemMemory(itemKey, nowMs);
    if (memHit) {
        return memHit;
    }

    if (edgeCache) {
        // Reserve 2 subrequests upfront (1 for edgeCache.match + 1 for fallback fetch) so
        // concurrent workers never burn the entire budget on cache misses with 0 completed fetches.
        if (budget && !budget.tryConsume(2, SWR_WRITE_SUBREQUEST_RESERVE)) {
            // If only 1 subrequest remains, still allow a cache-only Edge Cache probe.
            if (!budget.tryConsume(1, SWR_WRITE_SUBREQUEST_RESERVE)) {
                return { latestVersion: null, budgetExhausted: true };
            }
            const edgeHit = await readRegistryItemCache(itemKey, edgeCache, nowMs);
            return edgeHit ?? { latestVersion: null, budgetExhausted: true };
        }
        const edgeHit = await readRegistryItemCache(itemKey, edgeCache, nowMs);
        if (edgeHit) {
            budget?.refund(1);
            return edgeHit;
        }
    } else if (budget && !budget.tryConsume(1, SWR_WRITE_SUBREQUEST_RESERVE)) {
        return { latestVersion: null, budgetExhausted: true };
    }

    let result: RegistryLookupResult;
    try {
        if (ecosystem === "go") {
            const escaped = escapeGoModulePath(name);
            const url = `https://proxy.golang.org/${escaped}/@latest`;
            const res = await fetchJsonWithTimeout(
                url,
                { method: "GET", headers: { Accept: "application/json" } },
                REGISTRY_TIMEOUT_MS,
                fetchImpl,
            );
            if (!res.ok || !isRecord(res.data) || typeof res.data.Version !== "string") {
                result = {
                    latestVersion: null,
                    error: `HTTP ${res.status}`,
                    negativeCacheable: res.status === 404 || res.status === 410,
                };
            } else {
                result = { latestVersion: res.data.Version };
            }
        } else if (ecosystem === "cargo") {
            const url = `https://index.crates.io/${cratesIndexPath(name)}`;
            const res = await fetchTextWithTimeout(
                url,
                { method: "GET", headers: { Accept: "text/plain" } },
                REGISTRY_TIMEOUT_MS,
                fetchImpl,
            );
            if (!res.ok) {
                result = {
                    latestVersion: null,
                    error: `HTTP ${res.status}`,
                    negativeCacheable: res.status === 404 || res.status === 410,
                };
            } else {
                const latest = parseCratesIndexLatest(res.text);
                result = latest
                    ? { latestVersion: latest }
                    : { latestVersion: null, error: "no release found", negativeCacheable: true };
            }
        } else {
            const encoded = name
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
                result = {
                    latestVersion: null,
                    error: `HTTP ${res.status}`,
                    negativeCacheable: res.status === 404 || res.status === 410,
                };
            } else {
                result = { latestVersion: res.data.version };
            }
        }
    } catch (err) {
        console.warn("[package-audit] registry lookup failed", ecosystem, name, err);
        result = {
            latestVersion: null,
            error: "Lookup failed",
        };
    }

    if (result.latestVersion || result.negativeCacheable) {
        writeRegistryItemCache(itemKey, edgeCache, result, nowMs, options?.waitUntil, budget);
    }
    return result;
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

function roundupCvss3(input: number): number {
    const intInput = Math.round(input * 100_000);
    if (intInput % 10_000 === 0) {
        return intInput / 100_000;
    }
    return (Math.floor(intInput / 10_000) + 1) / 10;
}

function computeCvss3BaseScore(metrics: Map<string, string>): number | null {
    const avMap: Record<string, number> = { N: 0.85, A: 0.62, L: 0.55, P: 0.2 };
    const acMap: Record<string, number> = { L: 0.77, H: 0.44 };
    const uiMap: Record<string, number> = { N: 0.85, R: 0.62 };
    const ciaMap: Record<string, number> = { N: 0, L: 0.22, H: 0.56 };

    const scope = metrics.get("S");
    if (scope !== "U" && scope !== "C") {
        return null;
    }
    const prMap: Record<string, number> =
        scope === "C" ? { N: 0.85, L: 0.68, H: 0.5 } : { N: 0.85, L: 0.62, H: 0.27 };

    const av = avMap[metrics.get("AV") ?? ""];
    const ac = acMap[metrics.get("AC") ?? ""];
    const pr = prMap[metrics.get("PR") ?? ""];
    const ui = uiMap[metrics.get("UI") ?? ""];
    const c = ciaMap[metrics.get("C") ?? ""];
    const i = ciaMap[metrics.get("I") ?? ""];
    const a = ciaMap[metrics.get("A") ?? ""];

    if (
        av === undefined ||
        ac === undefined ||
        pr === undefined ||
        ui === undefined ||
        c === undefined ||
        i === undefined ||
        a === undefined
    ) {
        return null;
    }

    const iss = 1 - (1 - c) * (1 - i) * (1 - a);
    const impact =
        scope === "U"
            ? 6.42 * iss
            : 7.52 * (iss - 0.029) - 3.25 * Math.pow(iss - 0.02, 15);
    if (impact <= 0) {
        return 0;
    }

    const exploitability = 8.22 * av * ac * pr * ui;
    const raw =
        scope === "U"
            ? Math.min(impact + exploitability, 10)
            : Math.min(1.08 * (impact + exploitability), 10);
    return roundupCvss3(raw);
}

function computeCvss4ApproxBaseScore(metrics: Map<string, string>): number | null {
    const avMap: Record<string, number> = { N: 0.85, A: 0.62, L: 0.55, P: 0.2 };
    const acMap: Record<string, number> = { L: 0.77, H: 0.44 };
    const atMap: Record<string, number> = { N: 1.0, P: 0.72 };
    const prMap: Record<string, number> = { N: 0.85, L: 0.62, H: 0.27 };
    const uiMap: Record<string, number> = { N: 0.85, P: 0.72, A: 0.62 };
    const ciaMap: Record<string, number> = { N: 0, L: 0.22, H: 0.56 };

    const av = avMap[metrics.get("AV") ?? ""];
    const ac = acMap[metrics.get("AC") ?? ""];
    const at = atMap[metrics.get("AT") ?? ""];
    const pr = prMap[metrics.get("PR") ?? ""];
    const ui = uiMap[metrics.get("UI") ?? ""];
    const vc = ciaMap[metrics.get("VC") ?? ""];
    const vi = ciaMap[metrics.get("VI") ?? ""];
    const va = ciaMap[metrics.get("VA") ?? ""];
    const sc = ciaMap[metrics.get("SC") ?? ""];
    const si = ciaMap[metrics.get("SI") ?? ""];
    const sa = ciaMap[metrics.get("SA") ?? ""];

    if (
        av === undefined ||
        ac === undefined ||
        at === undefined ||
        pr === undefined ||
        ui === undefined ||
        vc === undefined ||
        vi === undefined ||
        va === undefined ||
        sc === undefined ||
        si === undefined ||
        sa === undefined
    ) {
        return null;
    }

    const vIss = 1 - (1 - vc) * (1 - vi) * (1 - va);
    const sIss = 1 - (1 - sc) * (1 - si) * (1 - sa);
    if (vIss <= 0 && sIss <= 0) {
        return 0;
    }

    const hasSubsequent = sIss > 0;
    const effectiveIss = Math.max(vIss, sIss);
    const impact = hasSubsequent
        ? 7.52 * (effectiveIss - 0.029) - 3.25 * Math.pow(effectiveIss - 0.02, 15)
        : 6.42 * effectiveIss;
    if (impact <= 0) {
        return 0;
    }

    const exploitability = 8.22 * av * ac * at * pr * ui;
    const raw = hasSubsequent
        ? Math.min(1.08 * (impact + exploitability), 10)
        : Math.min(impact + exploitability, 10);
    return roundupCvss3(raw);
}

function computeCvss2BaseScore(metrics: Map<string, string>): number | null {
    const avMap: Record<string, number> = { L: 0.395, A: 0.646, N: 1.0 };
    const acMap: Record<string, number> = { H: 0.35, M: 0.61, L: 0.71 };
    const auMap: Record<string, number> = { M: 0.45, S: 0.56, N: 0.704 };
    const ciaMap: Record<string, number> = { N: 0, P: 0.275, C: 0.66 };

    const av = avMap[metrics.get("AV") ?? ""];
    const ac = acMap[metrics.get("AC") ?? ""];
    const au = auMap[metrics.get("Au") ?? metrics.get("AU") ?? ""];
    const c = ciaMap[metrics.get("C") ?? ""];
    const i = ciaMap[metrics.get("I") ?? ""];
    const a = ciaMap[metrics.get("A") ?? ""];

    if (
        av === undefined ||
        ac === undefined ||
        au === undefined ||
        c === undefined ||
        i === undefined ||
        a === undefined
    ) {
        return null;
    }

    const impact = 10.41 * (1 - (1 - c) * (1 - i) * (1 - a));
    if (impact <= 0) {
        return 0;
    }
    const exploitability = 20 * av * ac * au;
    const raw = (0.6 * impact + 0.4 * exploitability - 1.5) * 1.176;
    return Math.round(Math.max(0, Math.min(10, raw)) * 10) / 10;
}

/**
 * Evaluates a CVSS v3.0 / v3.1 vector, CVSS v4.0 vector (approximate base score),
 * CVSS v2.0 vector, or plain numeric score string into a 0.0-10.0 base score.
 */
export function computeCvssBaseScore(scoreOrVector: string): number | null {
    const trimmed = scoreOrVector.trim();
    if (!trimmed) {
        return null;
    }

    if (/^\d+(?:\.\d+)?$/.test(trimmed)) {
        const numeric = Number.parseFloat(trimmed);
        if (Number.isFinite(numeric) && numeric >= 0 && numeric <= 10) {
            return Math.round(numeric * 10) / 10;
        }
        return null;
    }

    const parts = trimmed.split("/");
    const metrics = new Map<string, string>();
    let versionPrefix = "";
    for (let idx = 0; idx < parts.length; idx++) {
        const part = parts[idx]!;
        const colon = part.indexOf(":");
        if (colon <= 0) {
            continue;
        }
        const key = part.slice(0, colon).trim();
        const val = part.slice(colon + 1).trim();
        if (idx === 0 && key.toUpperCase() === "CVSS") {
            versionPrefix = val;
            continue;
        }
        metrics.set(key.toUpperCase(), val.toUpperCase());
    }

    if (versionPrefix === "3.1" || versionPrefix === "3.0") {
        return computeCvss3BaseScore(metrics);
    }
    if (versionPrefix === "4.0") {
        return computeCvss4ApproxBaseScore(metrics);
    }
    if (versionPrefix === "2.0" || (!versionPrefix && metrics.has("AU"))) {
        return computeCvss2BaseScore(metrics);
    }
    return null;
}

function severityFromCvssScore(score: number): SecuritySeverity {
    if (score >= 9.0) {
        return "critical";
    }
    if (score >= 7.0) {
        return "high";
    }
    if (score >= 4.0) {
        return "medium";
    }
    return "low";
}

export function mapOsvSeverity(vuln: Record<string, unknown>): SecuritySeverity {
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
        let highestScore: number | null = null;
        for (const entry of vuln.severity) {
            if (isRecord(entry) && typeof entry.score === "string") {
                const score = computeCvssBaseScore(entry.score);
                if (score !== null && (highestScore === null || score > highestScore)) {
                    highestScore = score;
                }
            }
        }
        if (highestScore !== null) {
            return severityFromCvssScore(highestScore);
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
    },
): Promise<{ alerts: SourceControlSecurityAlert[]; status: SecurityScannerStatus }> {
    // Deduplicate (ecosystem, name, version) for the OSV batch query while retaining all owning repos.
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
        // OSV expects Go versions without leading "v".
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
        const resultItem = batchRes.data.results[i];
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

    // Aggregate per-advisory priority metadata so detail fetches are deterministic
    // and direct/recent/high-impact advisories are never arbitrarily dropped.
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

    // Serve isolate-memory hits first (0 subrequests, excluded from MAX_OSV_DETAIL_FETCHES cap).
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

    const selectedUncached = uncachedVulns.slice(0, MAX_OSV_DETAIL_FETCHES);
    let skippedDetails = uncachedVulns.length - selectedUncached.length;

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
                `https://api.osv.dev/v1/vulns/${encodeURIComponent(vulnId)}`,
                { method: "GET", headers: { Accept: "application/json" } },
                REGISTRY_TIMEOUT_MS,
                fetchImpl,
            );
            if (res.ok && isRecord(res.data)) {
                detailMap.set(vulnId, res.data);
                writeOsvDetailCache(
                    vulnId,
                    edgeCache,
                    res.data,
                    nowMs,
                    options?.waitUntil,
                    budget,
                );
            }
        } catch (err) {
            console.warn("[package-audit] OSV detail fetch failed", vulnId, err);
            // Keep minimal batch entry when detail lookup fails.
        }
    });

    const alerts: SourceControlSecurityAlert[] = [];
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
        const summary =
            detail && typeof detail.summary === "string" && detail.summary.trim().length > 0
                ? detail.summary.trim()
                : `${match.id} in ${match.dep.name}`;
        const severity = detail ? mapOsvSeverity(detail) : "medium";
        const fixedVersion = detail
            ? extractOsvFixedVersion(detail, match.dep.name)
            : undefined;
        const published =
            detail && typeof detail.published === "string" ? detail.published : match.modified;

        alerts.push({
            repo: match.dep.repo || undefined,
            id: match.dep.repo
                ? `${match.dep.repo}:osv:${match.id}:${match.dep.name}`
                : `osv:${match.id}:${match.dep.name}`,
            advisory_ids: Array.from(advisoryIds),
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
        });
    }

    const sorted = sortSecurityAlertsBySeverity(alerts);
    return {
        alerts: sorted,
        status: {
            source: "osv",
            status: "ok",
            ...(skippedDetails > 0
                ? {
                      detail: `Detail lookup capped (${skippedDetails} additional advisories using batch metadata)`,
                  }
                : {}),
            count: sorted.length,
        },
    };
}

export function summarizeDependencies(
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

function escapeGraphqlString(value: string): string {
    return value.replace(/\\/g, "\\\\").replace(/"/g, '\\"');
}

async function fetchRepoManifestsViaGraphQL(
    config: SourceControlConfig,
    nowMs: number,
    fetchImpl: FetchLike,
    waitUntil?: (promise: Promise<unknown>) => void,
    budget?: SubrequestBudget,
): Promise<{
    manifestsRead: string[];
    parsed: ParsedManifestDependency[];
    errors: string[];
}> {
    const manifestsRead: string[] = [];
    const parsed: ParsedManifestDependency[] = [];
    const errors: string[] = [];

    const reposByOwner = new Map<string, RepoSlug[]>();
    for (const repo of config.repos) {
        const key = repo.owner.toLowerCase();
        const list = reposByOwner.get(key) ?? [];
        list.push(repo);
        reposByOwner.set(key, list);
    }

    await Promise.all(
        Array.from(reposByOwner.values()).map(async (ownerRepos) => {
            const firstRepo = ownerRepos[0]!;
            let token: string;
            try {
                token = await getCachedInstallationToken(config, {
                    fetchImpl,
                    waitUntil,
                    nowMs,
                    repo: firstRepo,
                });
            } catch (err) {
                console.warn("[package-audit] GitHub auth failed", firstRepo.owner, err);
                errors.push(`${firstRepo.owner}: authentication failed`);
                return;
            }

            if (budget && !budget.tryConsume(1, SWR_WRITE_SUBREQUEST_RESERVE)) {
                errors.push(`${firstRepo.owner}: manifest query skipped to stay within budget`);
                return;
            }

            const repoBlocks = ownerRepos
                .map((repo, idx) => {
                    const objFields = MANIFEST_SPECS.map(
                        (spec) =>
                            `    ${spec.alias}: object(expression: "HEAD:${spec.path}") { ... on Blob { text } }`,
                    ).join("\n");
                    return `  r${idx}: repository(owner: "${escapeGraphqlString(repo.owner)}", name: "${escapeGraphqlString(repo.name)}") {\n${objFields}\n  }`;
                })
                .join("\n");

            const query = `query PackageManifestsBatch {\n${repoBlocks}\n}`;
            const res = await fetchJsonWithTimeout(
                "https://api.github.com/graphql",
                {
                    method: "POST",
                    headers: {
                        Accept: "application/vnd.github+json",
                        Authorization: `Bearer ${token}`,
                        "Content-Type": "application/json",
                    },
                    body: JSON.stringify({ query }),
                },
                GITHUB_MANIFEST_TIMEOUT_MS,
                fetchImpl,
            ).catch((err: unknown) => {
                console.warn("[package-audit] manifest GraphQL request failed", firstRepo.owner, err);
                return {
                    ok: false,
                    status: 0,
                    data: null,
                };
            });

            if (!res.ok || !isRecord(res.data)) {
                errors.push(
                    res.status > 0
                        ? `${firstRepo.owner}: manifest fetch HTTP ${res.status}`
                        : `${firstRepo.owner}: manifest query failed`,
                );
                return;
            }
            if (Array.isArray(res.data.errors) && res.data.errors.length > 0) {
                console.warn(
                    "[package-audit] manifest GraphQL errors",
                    firstRepo.owner,
                    res.data.errors,
                );
                errors.push(`${firstRepo.owner}: GitHub GraphQL returned partial errors`);
            }
            const data = isRecord(res.data.data) ? res.data.data : null;
            if (!data) {
                return;
            }

            for (let i = 0; i < ownerRepos.length; i++) {
                const repo = ownerRepos[i]!;
                const rawRepoNode = data[`r${i}`];
                if (!isRecord(rawRepoNode)) {
                    continue;
                }
                for (const spec of MANIFEST_SPECS) {
                    const rawBlob = rawRepoNode[spec.alias];
                    if (!isRecord(rawBlob) || typeof rawBlob.text !== "string") {
                        continue;
                    }
                    manifestsRead.push(`${repo.fullName}/${spec.path}`);
                    if (spec.kind === "gomod") {
                        parsed.push(...parseGoMod(rawBlob.text, repo.fullName));
                    } else if (spec.kind === "cargotoml") {
                        parsed.push(...parseCargoToml(rawBlob.text, spec.path, repo.fullName));
                    } else {
                        parsed.push(...parsePackageJson(rawBlob.text, spec.path, repo.fullName));
                    }
                }
            }
        }),
    );

    return { manifestsRead, parsed, errors };
}

async function fetchRepoManifestsViaProvider(
    config: SourceControlConfig,
    provider: ForgeProvider,
): Promise<{
    manifestsRead: string[];
    parsed: ParsedManifestDependency[];
    errors: string[];
}> {
    const manifestsRead: string[] = [];
    const parsed: ParsedManifestDependency[] = [];
    const errors: string[] = [];

    const tasks = config.repos.flatMap((repo) => {
        const repoRef = makeRepoRef(provider, repo.owner, repo.name);
        return MANIFEST_SPECS.map(async (spec) => {
            try {
                const file = await provider.contents.getFile(repoRef, spec.path, {
                    as: "text",
                    metadata: false,
                });
                if (file.encoding === "utf-8") {
                    return { repo, spec, content: file.content };
                }
                return null;
            } catch {
                return null;
            }
        });
    });

    const settled = await Promise.all(tasks);
    for (const hit of settled) {
        if (!hit) {
            continue;
        }
        manifestsRead.push(`${hit.repo.fullName}/${hit.spec.path}`);
        if (hit.spec.kind === "gomod") {
            parsed.push(...parseGoMod(hit.content, hit.repo.fullName));
        } else if (hit.spec.kind === "cargotoml") {
            parsed.push(...parseCargoToml(hit.content, hit.spec.path, hit.repo.fullName));
        } else {
            parsed.push(...parsePackageJson(hit.content, hit.spec.path, hit.repo.fullName));
        }
    }

    return { manifestsRead, parsed, errors };
}

export interface FetchSourceControlPackagesOptions {
    refresh?: boolean;
    revalidate?: boolean;
    nowMs?: number;
    cacheOrigin?: string;
    waitUntil?: (promise: Promise<unknown>) => void;
    provider?: ForgeProvider;
    fetchImpl?: FetchLike;
    edgeCache?: Cache | null;
    maxRegistryLookups?: number;
    maxSubrequests?: number;
}

function buildPackagesCacheKey(config: SourceControlConfig): string {
    return config.repos.map((r) => r.fullName.toLowerCase()).join(",");
}

export async function readCachedSourceControlPackagesSnapshot(
    env: EnvRecord,
    options?: {
        nowMs?: number;
        revalidate?: boolean;
        waitUntil?: (promise: Promise<unknown>) => void;
    },
): Promise<SourceControlPackagesSnapshot | null> {
    const nowMs = options?.nowMs ?? Date.now();
    const config = resolveSourceControlConfig(env);
    if (!config.configured) {
        return null;
    }
    const cacheKey = buildPackagesCacheKey(config);
    const hit = await readSwrCache<SourceControlPackagesSnapshot>({
        namespace: "packages",
        key: cacheKey,
        nowMs,
        staleGraceMs: PACKAGE_AUDIT_STALE_GRACE_MS,
        env,
        useEdgeCache: true,
        waitUntil: options?.waitUntil,
    });
    if (!hit) {
        return null;
    }
    // Cache-only reads (e.g. SSR `cache_only=1`) do NOT trigger background full revalidation
    // by default to prevent double subrequest storms when CSR refreshes immediately after.
    if (hit.stale && options?.revalidate === true && options?.waitUntil) {
        scheduleSwrRevalidation({
            namespace: "packages",
            key: cacheKey,
            nowMs,
            env,
            waitUntil: options.waitUntil,
            task: () =>
                fetchSourceControlPackagesSnapshot(env, {
                    refresh: true,
                    nowMs,
                    waitUntil: options.waitUntil,
                }),
        });
    }
    return {
        ...hit.value,
        cached: true,
        stale: hit.stale,
    };
}

async function fetchLiveSourceControlPackagesSnapshot(
    env: EnvRecord,
    config: SourceControlConfig,
    nowMs: number,
    options?: FetchSourceControlPackagesOptions,
): Promise<SourceControlPackagesSnapshot> {
    const fetchedAt = new Date(nowMs).toISOString();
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

    const fetchImpl = options?.fetchImpl ?? fetch;
    const edgeCache =
        options?.edgeCache !== undefined
            ? options.edgeCache
            : options?.provider || options?.fetchImpl
              ? null
              : getEdgeCache();
    const budget = new SubrequestBudget(
        options?.maxSubrequests ?? MAX_PACKAGE_AUDIT_SUBREQUESTS,
    );

    const manifestData = options?.provider
        ? await fetchRepoManifestsViaProvider(config, options.provider)
        : await fetchRepoManifestsViaGraphQL(config, nowMs, fetchImpl, options?.waitUntil, budget);

    if (manifestData.manifestsRead.length === 0) {
        return {
            configured: true,
            available: false,
            fetched_at: fetchedAt,
            cached: false,
            error:
                manifestData.errors.join(" · ") ||
                "Failed to read package manifests from repositories.",
            repo: config.repoFullName,
            repos: config.repos.map((r) => r.fullName),
            manifests_read: [],
            summary: emptySummary,
            dependencies: [],
            osv_alerts: [],
            osv_status: { source: "osv", status: "unavailable", count: 0 },
            truncated_lookups: false,
        };
    }

    // Run OSV vulnerability scan first so critical security advisories are never starved
    // by registry lookups, and unused OSV detail budget stays available for registries.
    const osvResult = await queryOsvVulnerabilities(manifestData.parsed, fetchImpl, {
        edgeCache,
        nowMs,
        waitUntil: options?.waitUntil,
        budget,
    });

    // Direct dependencies (Go direct + npm deps/devDeps + Cargo workspace/crate deps)
    // are deduplicated by (ecosystem, name) before querying registries; ALL dependencies
    // (including Go indirect) were scanned via 1 OSV.dev batch request above.
    const directDeps = manifestData.parsed.filter(
        (dep): dep is ParsedManifestDependency & { section: "direct" | "dev" } =>
            dep.section === "direct" || dep.section === "dev",
    );

    const uniqueRegistryByKey = new Map<
        string,
        { key: string; ecosystem: PackageEcosystem; name: string; isDirect: boolean }
    >();
    for (const dep of directDeps) {
        const key = `${dep.ecosystem}:${dep.name}`;
        const existing = uniqueRegistryByKey.get(key);
        if (existing) {
            if (dep.section === "direct") {
                existing.isDirect = true;
            }
        } else {
            uniqueRegistryByKey.set(key, {
                key,
                ecosystem: dep.ecosystem,
                name: dep.name,
                isDirect: dep.section === "direct",
            });
        }
    }

    const lookupByKey = new Map<string, RegistryLookupResult>();
    const uncachedRegistryKeys: Array<{
        key: string;
        ecosystem: PackageEcosystem;
        name: string;
        isDirect: boolean;
    }> = [];

    // Resolve isolate-memory cache hits first at 0 subrequest cost.
    for (const entry of uniqueRegistryByKey.values()) {
        const memHit = readRegistryItemMemory(entry.key, nowMs);
        if (memHit) {
            lookupByKey.set(entry.key, memHit);
        } else {
            uncachedRegistryKeys.push(entry);
        }
    }

    // Deterministic priority: direct runtime deps before devDependencies, then ecosystem/name.
    uncachedRegistryKeys.sort((a, b) => {
        if (a.isDirect !== b.isDirect) {
            return a.isDirect ? -1 : 1;
        }
        const ecoDiff = a.ecosystem.localeCompare(b.ecosystem);
        if (ecoDiff !== 0) {
            return ecoDiff;
        }
        return a.name.localeCompare(b.name);
    });

    const lookupCap = options?.maxRegistryLookups ?? MAX_REGISTRY_LOOKUPS;
    const toLookup = uncachedRegistryKeys.slice(0, Math.max(0, lookupCap));
    let truncated = uncachedRegistryKeys.length > toLookup.length;

    const lookupEntries = await runWithConcurrency(toLookup, REGISTRY_CONCURRENCY, async (target) => {
        const lookup = await lookupLatestVersion(target.ecosystem, target.name, fetchImpl, {
            edgeCache,
            nowMs,
            waitUntil: options?.waitUntil,
            budget,
        });
        return { key: target.key, lookup };
    });

    for (const entry of lookupEntries) {
        if (entry.lookup.budgetExhausted) {
            truncated = true;
        } else {
            lookupByKey.set(entry.key, entry.lookup);
        }
    }

    const dependencies: PackageDependencyItem[] = directDeps.map((dep) => {
        const key = `${dep.ecosystem}:${dep.name}`;
        const lookup = lookupByKey.get(key);
        if (!lookup) {
            return {
                repo: dep.repo,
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
            };
        }
        const updateKind = classifyPackageUpdate(
            dep.currentSpec,
            dep.currentVersion,
            lookup.latestVersion,
        );
        return {
            repo: dep.repo,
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
    });

    dependencies.sort((a, b) => {
        const kindDiff =
            UPDATE_KIND_SORT_ORDER[a.update_kind] - UPDATE_KIND_SORT_ORDER[b.update_kind];
        if (kindDiff !== 0) {
            return kindDiff;
        }
        const repoDiff = a.repo.localeCompare(b.repo);
        if (repoDiff !== 0) {
            return repoDiff;
        }
        return a.name.localeCompare(b.name);
    });

    const snapshot: SourceControlPackagesSnapshot = {
        configured: true,
        available: true,
        fetched_at: fetchedAt,
        cached: false,
        stale: false,
        error: manifestData.errors.length > 0 ? manifestData.errors.join(" · ") : undefined,
        repo: config.repoFullName,
        repos: config.repos.map((r) => r.fullName),
        manifests_read: manifestData.manifestsRead,
        summary: summarizeDependencies(dependencies, osvResult.alerts.length),
        dependencies,
        osv_alerts: osvResult.alerts,
        osv_status: osvResult.status,
        truncated_lookups: truncated,
    };

    const ttlMs = isDegradedPackageSnapshot(snapshot)
        ? PACKAGE_AUDIT_DEGRADED_CACHE_TTL_MS
        : PACKAGE_AUDIT_CACHE_TTL_MS;

    if (options?.maxRegistryLookups !== 0) {
        writeSwrCache({
            namespace: "packages",
            key: buildPackagesCacheKey(config),
            value: snapshot,
            nowMs,
            ttlMs,
            staleGraceMs: PACKAGE_AUDIT_STALE_GRACE_MS,
            env,
            useEdgeCache: !options?.provider && !options?.fetchImpl,
            waitUntil: options?.waitUntil,
        });
    }

    return snapshot;
}

export function filterPackageUpdatesSnapshot(
    snapshot: SourceControlPackagesSnapshot,
    options?: { repo?: string; outdatedOnly?: boolean },
): SourceControlPackagesSnapshot {
    const repoFilter = options?.repo?.trim().toLowerCase();
    const outdatedOnly = options?.outdatedOnly === true;
    if (!repoFilter && !outdatedOnly) {
        return snapshot;
    }
    const filteredDeps = snapshot.dependencies.filter((dep) => {
        if (repoFilter && dep.repo.toLowerCase() !== repoFilter) {
            return false;
        }
        if (outdatedOnly) {
            return (
                dep.update_kind === "major" ||
                dep.update_kind === "minor" ||
                dep.update_kind === "patch"
            );
        }
        return true;
    });
    const filteredAlerts = repoFilter
        ? snapshot.osv_alerts.filter((a) => (a.repo ?? "").toLowerCase() === repoFilter)
        : snapshot.osv_alerts;
    const filteredRepos = repoFilter
        ? snapshot.repos.filter((r) => r.toLowerCase() === repoFilter)
        : snapshot.repos;
    const filteredManifests = repoFilter
        ? snapshot.manifests_read.filter((m) => {
              const lower = m.toLowerCase();
              const shortRepo = repoFilter.includes("/")
                  ? repoFilter.slice(repoFilter.indexOf("/") + 1)
                  : repoFilter;
              return lower.startsWith(`${repoFilter}/`) || lower.startsWith(`${shortRepo}/`);
          })
        : snapshot.manifests_read;
    return {
        ...snapshot,
        repos: filteredRepos,
        manifests_read: filteredManifests,
        summary: summarizeDependencies(filteredDeps, filteredAlerts.length),
        dependencies: filteredDeps,
        osv_alerts: filteredAlerts,
        osv_status: {
            ...snapshot.osv_status,
            count: filteredAlerts.length,
        },
    };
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
            repos: config.repos.map((r) => r.fullName),
            manifests_read: [],
            summary: emptySummary,
            dependencies: [],
            osv_alerts: [],
            osv_status: { source: "osv", status: "unavailable", count: 0 },
            truncated_lookups: false,
        };
    }

    const cacheKey = buildPackagesCacheKey(config);
    if (!options?.refresh) {
        const hit = await readSwrCache<SourceControlPackagesSnapshot>({
            namespace: "packages",
            key: cacheKey,
            nowMs,
            staleGraceMs: PACKAGE_AUDIT_STALE_GRACE_MS,
            env,
            useEdgeCache: !options?.provider && !options?.fetchImpl,
            waitUntil: options?.waitUntil,
        });
        if (hit) {
            if (hit.stale && options?.revalidate !== false) {
                scheduleSwrRevalidation({
                    namespace: "packages",
                    key: cacheKey,
                    nowMs,
                    env,
                    waitUntil: options?.waitUntil,
                    task: () =>
                        fetchLiveSourceControlPackagesSnapshot(env, config, nowMs, {
                            ...options,
                            refresh: true,
                        }),
                });
            }
            return {
                ...hit.value,
                cached: true,
                stale: hit.stale,
            };
        }
    }

    return fetchLiveSourceControlPackagesSnapshot(env, config, nowMs, options);
}
