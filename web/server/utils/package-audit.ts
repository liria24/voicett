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
import { invalidateSwrMemoryCache, readSwrCache, writeSwrCache } from "./source-control-cache";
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
export const MAX_REGISTRY_LOOKUPS = 160;
const MAX_OSV_DETAIL_FETCHES = 10;
const OSV_DETAIL_CACHE_TTL_MS = 24 * 60 * 60 * 1000; // 24 hours
const REGISTRY_ITEM_CACHE_TTL_MS = 6 * 60 * 60 * 1000; // 6 hours per-package cache
const REGISTRY_CONCURRENCY = 12;
const REGISTRY_TIMEOUT_MS = 4_500;
const OSV_TIMEOUT_MS = 6_000;
const GITHUB_MANIFEST_TIMEOUT_MS = 10_000;
const DEFAULT_EDGE_CACHE_ORIGIN = "https://voicett.liria.me";
const MAX_OSV_DETAIL_CACHE_ENTRIES = 128;
const MAX_REGISTRY_MEMORY_ENTRIES = 512;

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
        scheduleWork(
            edgeCache
                .put(
                    edgeCacheRequest("osv-vuln", vulnId),
                    new Response(JSON.stringify(value), {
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

async function readRegistryItemCache(
    key: string,
    edgeCache: Cache | null,
    nowMs: number,
): Promise<RegistryLookupResult | null> {
    const mem = registryItemMemoryCache.get(key);
    if (mem && mem.expiresAt > nowMs) {
        return mem.value;
    }
    if (edgeCache) {
        try {
            const res = await edgeCache.match(edgeCacheRequest("registry-latest", key));
            if (res) {
                const raw: unknown = await res.json();
                if (isRecord(raw) && (typeof raw.latestVersion === "string" || raw.latestVersion === null)) {
                    const value: RegistryLookupResult = {
                        latestVersion: raw.latestVersion,
                        error: typeof raw.error === "string" ? raw.error : undefined,
                    };
                    registryItemMemoryCache.set(key, {
                        value,
                        expiresAt: nowMs + REGISTRY_ITEM_CACHE_TTL_MS,
                    });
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
): void {
    if (!value.latestVersion) {
        return;
    }
    registryItemMemoryCache.delete(key);
    registryItemMemoryCache.set(key, { value, expiresAt: nowMs + REGISTRY_ITEM_CACHE_TTL_MS });
    while (registryItemMemoryCache.size > MAX_REGISTRY_MEMORY_ENTRIES) {
        const oldest = registryItemMemoryCache.keys().next().value;
        if (oldest === undefined) {
            break;
        }
        registryItemMemoryCache.delete(oldest);
    }
    if (edgeCache) {
        const maxAgeSeconds = Math.floor(REGISTRY_ITEM_CACHE_TTL_MS / 1000);
        scheduleWork(
            edgeCache
                .put(
                    edgeCacheRequest("registry-latest", key),
                    new Response(JSON.stringify(value), {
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

export function parseGoMod(content: string, repo = ""): ParsedManifestDependency[] {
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
            const parsed = parseGoRequireEntry(trimmed, repo);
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
            const parsed = parseGoRequireEntry(rest, repo);
            if (parsed) {
                out.push(parsed);
            }
        }
    }

    return out;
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

function extractInlineTomlStringField(body: string, field: string): string | null {
    const pattern = new RegExp(`\\b${field}\\s*=\\s*(?:"([^"]+)"|'([^']+)')`);
    const match = pattern.exec(body);
    return match ? (match[1] ?? match[2] ?? null) : null;
}

/**
 * Parses Cargo.toml `[dependencies]`, `[dev-dependencies]`, `[build-dependencies]`,
 * `[workspace.dependencies]`, target-scoped dependency tables, and sub-table entries
 * (such as `[workspace.dependencies.foo]`). Handles `package = "..."` crate renames and
 * skips local `path` / `git` dependencies without a crates.io version.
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
        const cleaned = header.trim();
        if (
            cleaned === "dependencies" ||
            cleaned === "workspace.dependencies" ||
            cleaned === "build-dependencies" ||
            cleaned.endsWith(".dependencies") ||
            cleaned.endsWith(".build-dependencies")
        ) {
            return { kind: "deps", section: "direct" };
        }
        if (cleaned === "dev-dependencies" || cleaned.endsWith(".dev-dependencies")) {
            return { kind: "deps", section: "dev" };
        }
        const subMatch =
            /^(?:workspace\.)?(dependencies|dev-dependencies|build-dependencies)\.([A-Za-z0-9_-]+)$/.exec(
                cleaned,
            );
        if (subMatch) {
            const sec = subMatch[1] === "dev-dependencies" ? "dev" : "direct";
            return {
                kind: "subdep",
                section: sec,
                keyName: subMatch[2]!,
                isLocalOrGit: false,
            };
        }
        return { kind: "none" };
    };

    let pendingLine = "";
    const logicalLines: string[] = [];
    for (const raw of lines) {
        const stripped = stripTomlComment(raw).trim();
        if (!stripped) {
            continue;
        }
        if (pendingLine) {
            pendingLine += ` ${stripped}`;
            const opens = (pendingLine.match(/\{/g) ?? []).length;
            const closes = (pendingLine.match(/\}/g) ?? []).length;
            if (closes >= opens) {
                logicalLines.push(pendingLine);
                pendingLine = "";
            }
            continue;
        }
        if (stripped.includes("{") && !stripped.includes("}")) {
            pendingLine = stripped;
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

        const eqIdx = line.indexOf("=");
        if (eqIdx <= 0) {
            continue;
        }
        const key = line.slice(0, eqIdx).trim().replace(/^["']|["']$/g, "");
        const value = line.slice(eqIdx + 1).trim();

        if (mode.kind === "subdep") {
            if (key === "version") {
                const m = /^["']([^"']+)["']$/.exec(value);
                if (m?.[1]) {
                    mode.version = m[1];
                }
            } else if (key === "package") {
                const m = /^["']([^"']+)["']$/.exec(value);
                if (m?.[1]) {
                    mode.packageName = m[1];
                }
            } else if (key === "git" || key === "path") {
                mode.isLocalOrGit = true;
            }
            continue;
        }

        if (mode.kind !== "deps") {
            continue;
        }

        const stringMatch = /^["']([^"']+)["']$/.exec(value);
        if (stringMatch?.[1]) {
            const spec = stringMatch[1];
            out.push({
                repo,
                manifest: manifestPath,
                ecosystem: "cargo",
                name: key,
                section: mode.section,
                currentSpec: spec,
                currentVersion: extractConcreteCargoVersion(spec),
            });
            continue;
        }

        if (value.startsWith("{") && value.endsWith("}")) {
            const inner = value.slice(1, -1);
            const version = extractInlineTomlStringField(inner, "version");
            const hasGitOrPath = /\b(?:git|path)\s*=/.test(inner);
            if (!version || hasGitOrPath) {
                continue;
            }
            const renamed = extractInlineTomlStringField(inner, "package");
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

/**
 * Parses NDJSON content returned by `https://index.crates.io/...` and selects the
 * highest non-yanked stable semver (falling back to highest non-yanked prerelease).
 */
export function parseCratesIndexLatest(ndjson: string): string | null {
    let bestStable: { raw: string; parsed: ParsedSemver } | null = null;
    let bestPre: { raw: string; parsed: ParsedSemver } | null = null;

    for (const rawLine of ndjson.split(/\r?\n/)) {
        const trimmed = rawLine.trim();
        if (!trimmed) {
            continue;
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
    },
): Promise<RegistryLookupResult> {
    const nowMs = options?.nowMs ?? Date.now();
    const edgeCache = options?.edgeCache ?? null;
    const itemKey = `${ecosystem}:${name}`;
    const cached = await readRegistryItemCache(itemKey, edgeCache, nowMs);
    if (cached) {
        return cached;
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
                result = { latestVersion: null, error: `HTTP ${res.status}` };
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
                result = { latestVersion: null, error: `HTTP ${res.status}` };
            } else {
                const latest = parseCratesIndexLatest(res.text);
                result = latest
                    ? { latestVersion: latest }
                    : { latestVersion: null, error: "no release found" };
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
                result = { latestVersion: null, error: `HTTP ${res.status}` };
            } else {
                result = { latestVersion: res.data.version };
            }
        }
    } catch (err) {
        result = {
            latestVersion: null,
            error: err instanceof Error ? err.message : "lookup failed",
        };
    }

    if (result.latestVersion) {
        writeRegistryItemCache(itemKey, edgeCache, result, nowMs, options?.waitUntil);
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

    const uniqueVulnIds = Array.from(
        new Set(Array.from(matchesByRepoVuln.values()).map((entry) => entry.id)),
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

function escapeGraphqlString(value: string): string {
    return value.replace(/\\/g, "\\\\").replace(/"/g, '\\"');
}

async function fetchRepoManifestsViaGraphQL(
    config: SourceControlConfig,
    nowMs: number,
    fetchImpl: FetchLike,
    waitUntil?: (promise: Promise<unknown>) => void,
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
                errors.push(
                    `${firstRepo.owner}: ${err instanceof Error ? err.message : "auth failed"}`,
                );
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
            ).catch((err: unknown) => ({
                ok: false,
                status: 0,
                data: err instanceof Error ? err.message : "manifest query failed",
            }));

            if (!res.ok || !isRecord(res.data)) {
                errors.push(`${firstRepo.owner}: manifest fetch HTTP ${res.status}`);
                return;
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
                    manifestsRead.push(`${repo.name}/${spec.path}`);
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
        manifestsRead.push(
            config.repos.length === 1 ? hit.spec.path : `${hit.repo.name}/${hit.spec.path}`,
        );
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
    maxRegistryLookups?: number;
}

function buildPackagesCacheKey(config: SourceControlConfig): string {
    return config.repos.map((r) => r.fullName.toLowerCase()).join(",");
}

export async function readCachedSourceControlPackagesSnapshot(
    env: EnvRecord,
    options?: {
        nowMs?: number;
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
    });
    if (!hit) {
        return null;
    }
    if (hit.stale && options?.waitUntil) {
        options.waitUntil(
            fetchSourceControlPackagesSnapshot(env, {
                refresh: true,
                nowMs,
                waitUntil: options.waitUntil,
            }).catch(() => undefined),
        );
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
    const edgeCache = options?.provider || options?.fetchImpl ? null : getEdgeCache();

    const manifestData = options?.provider
        ? await fetchRepoManifestsViaProvider(config, options.provider)
        : await fetchRepoManifestsViaGraphQL(config, nowMs, fetchImpl, options?.waitUntil);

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

    // Direct dependencies (Go direct + npm deps/devDeps + Cargo workspace/crate deps)
    // are deduplicated by (ecosystem, name) before querying registries; ALL dependencies
    // (including Go indirect) are scanned via 1 OSV.dev batch request.
    const directDeps = manifestData.parsed.filter(
        (dep): dep is ParsedManifestDependency & { section: "direct" | "dev" } =>
            dep.section === "direct" || dep.section === "dev",
    );

    const uniqueRegistryKeys: Array<{ key: string; ecosystem: PackageEcosystem; name: string }> = [];
    const seenRegistryKeys = new Set<string>();
    for (const dep of directDeps) {
        const key = `${dep.ecosystem}:${dep.name}`;
        if (!seenRegistryKeys.has(key)) {
            seenRegistryKeys.add(key);
            uniqueRegistryKeys.push({ key, ecosystem: dep.ecosystem, name: dep.name });
        }
    }

    const lookupCap = options?.maxRegistryLookups ?? MAX_REGISTRY_LOOKUPS;
    const toLookup = uniqueRegistryKeys.slice(0, lookupCap);
    const truncated = uniqueRegistryKeys.length > lookupCap;

    const [osvResult, lookupEntries] = await Promise.all([
        queryOsvVulnerabilities(manifestData.parsed, fetchImpl, {
            edgeCache,
            nowMs,
            waitUntil: options?.waitUntil,
        }),
        runWithConcurrency(toLookup, REGISTRY_CONCURRENCY, async (target) => {
            const lookup = await lookupLatestVersion(target.ecosystem, target.name, fetchImpl, {
                edgeCache,
                nowMs,
                waitUntil: options?.waitUntil,
            });
            return { key: target.key, lookup };
        }),
    ]);

    const lookupByKey = new Map(lookupEntries.map((entry) => [entry.key, entry.lookup]));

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
        });
        if (hit) {
            if (hit.stale && options?.revalidate !== false) {
                const revalidate = fetchLiveSourceControlPackagesSnapshot(
                    env,
                    config,
                    nowMs,
                    { ...options, refresh: true },
                ).catch(() => undefined);
                if (options?.waitUntil) {
                    options.waitUntil(revalidate);
                } else {
                    void revalidate;
                }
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
