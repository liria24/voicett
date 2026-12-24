import type { PackageEcosystem } from "../../../shared/types/source-control";
import { isRecord } from "../env";
import { fetchJsonWithTimeout, fetchTextWithTimeout } from "../http-client";
import { SOURCE_CONTROL_USER_AGENT } from "../source-control/config";
import type { FetchLike } from "../voicett/transport";
import {
    readRegistryItemCache,
    readRegistryItemMemory,
    SWR_WRITE_SUBREQUEST_RESERVE,
    writeRegistryItemCache,
} from "./budget-cache";
import type { RegistryLookupResult, SubrequestBudget } from "./budget-cache";
import { cratesIndexPath, escapeGoModulePath, parseCratesIndexLatest } from "./semver";

export const REGISTRY_TIMEOUT_MS = 4_500;
const USER_AGENT_HEADERS = { "user-agent": SOURCE_CONTROL_USER_AGENT };

export function registryPageUrl(ecosystem: PackageEcosystem, name: string): string {
    if (ecosystem === "go") {
        return `https://pkg.go.dev/${name}`;
    }
    if (ecosystem === "cargo") {
        return `https://crates.io/crates/${encodeURIComponent(name)}`;
    }
    return `https://www.npmjs.com/package/${name}`;
}

export async function lookupLatestVersion(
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
        if (budget && !budget.tryConsume(2, SWR_WRITE_SUBREQUEST_RESERVE)) {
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
                fetchImpl,
                url,
                { method: "GET", headers: { Accept: "application/json" } },
                REGISTRY_TIMEOUT_MS,
                { defaultHeaders: USER_AGENT_HEADERS },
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
                fetchImpl,
                url,
                { method: "GET", headers: { Accept: "text/plain" } },
                REGISTRY_TIMEOUT_MS,
                { defaultHeaders: USER_AGENT_HEADERS },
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
                fetchImpl,
                url,
                { method: "GET", headers: { Accept: "application/json" } },
                REGISTRY_TIMEOUT_MS,
                { defaultHeaders: USER_AGENT_HEADERS },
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
