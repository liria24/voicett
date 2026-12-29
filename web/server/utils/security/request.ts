import type { H3Event } from "vite-hub/server";

import type { SecurityIncidentSeverity } from "../../../shared/types/security";
import { setBoundedMapEntry, touchLruMapEntry } from "../edge-cache";
import { isRecord } from "../env";

export interface RequestLike {
    readonly headers: Headers;
    readonly url: string;
}

export interface RequestNetworkInfo {
    ipAddress?: string;
    country?: string;
    asn?: string;
    userAgent?: string;
    path?: string;
}

const MAX_UA_LENGTH = 200;
const MAX_IP_LENGTH = 64;
const MAX_PATH_LENGTH = 160;
const MAX_BURST_ENTRIES = 256;

/**
 * Strips ASCII control characters with a zero-allocation fast path for clean strings,
 * avoiding control-char regexes (zero oxlint warnings) and clamping to `maxLen`.
 */
export function sanitizeBoundedText(
    raw: string | null | undefined,
    maxLen: number,
    keepNewlines = false,
): string | undefined {
    if (!raw) {
        return undefined;
    }
    const trimmed = raw.trim();
    if (trimmed.length === 0) {
        return undefined;
    }
    const scanLen = Math.min(trimmed.length, maxLen);
    let dirty = false;
    for (let i = 0; i < scanLen; i++) {
        const code = trimmed.charCodeAt(i);
        if (
            code === 0x7f ||
            (code < 0x20 && !(keepNewlines && (code === 0x09 || code === 0x0a || code === 0x0d)))
        ) {
            dirty = true;
            break;
        }
    }
    if (!dirty) {
        return trimmed.length > maxLen ? trimmed.slice(0, maxLen) : trimmed;
    }

    let out = "";
    for (let i = 0; i < trimmed.length && out.length < maxLen; i++) {
        const code = trimmed.charCodeAt(i);
        if (
            code === 0x7f ||
            (code < 0x20 && !(keepNewlines && (code === 0x09 || code === 0x0a || code === 0x0d)))
        ) {
            continue;
        }
        out += trimmed[i];
    }
    const cleaned = out.trim();
    return cleaned.length > 0 ? cleaned : undefined;
}

/**
 * Extracts pathname cheaply without constructing a full URL object on hot paths.
 */
export function extractPathnameFast(rawUrl: string): string {
    if (rawUrl.length === 0) {
        return "";
    }
    const trimEnd = (start: number): string => {
        let end = rawUrl.length;
        const q = rawUrl.indexOf("?", start);
        if (q >= 0 && q < end) {
            end = q;
        }
        const h = rawUrl.indexOf("#", start);
        if (h >= 0 && h < end) {
            end = h;
        }
        return rawUrl.slice(start, end);
    };
    if (rawUrl.charCodeAt(0) === 0x2f /* '/' */) {
        return trimEnd(0);
    }
    const schemeEnd = rawUrl.indexOf("://");
    if (schemeEnd >= 0) {
        const pathStart = rawUrl.indexOf("/", schemeEnd + 3);
        if (pathStart < 0) {
            return "/";
        }
        return trimEnd(pathStart);
    }
    try {
        return new URL(rawUrl).pathname;
    } catch {
        return "";
    }
}

function readCloudflareMeta(carrier: RequestLike | H3Event): { country?: string; asn?: string } {
    const rawCarrier = carrier as unknown as Record<string, unknown>;
    const cfDirect = isRecord(rawCarrier.cf) ? rawCarrier.cf : null;
    const reqObj = isRecord(rawCarrier.req) ? rawCarrier.req : null;
    const cfFromReq = reqObj && isRecord(reqObj.cf) ? reqObj.cf : null;
    const ctxObj = isRecord(rawCarrier.context) ? rawCarrier.context : null;
    const cfWrapper = ctxObj && isRecord(ctxObj.cloudflare) ? ctxObj.cloudflare : null;
    const cfFromWrapper =
        cfWrapper && isRecord(cfWrapper.request) && isRecord(cfWrapper.request.cf)
            ? cfWrapper.request.cf
            : null;

    const cf = cfDirect ?? cfFromReq ?? cfFromWrapper;
    if (!cf) {
        return {};
    }
    const country =
        typeof cf.country === "string" && cf.country.trim().length > 0
            ? cf.country.trim().toUpperCase().slice(0, 8)
            : undefined;
    const asnNum =
        typeof cf.asn === "number" && Number.isFinite(cf.asn)
            ? `AS${Math.trunc(cf.asn)}`
            : typeof cf.asn === "string" && cf.asn.trim().length > 0
              ? cf.asn.trim()
              : undefined;
    const asOrg =
        typeof cf.asOrganization === "string" && cf.asOrganization.trim().length > 0
            ? sanitizeBoundedText(cf.asOrganization, 48, false)
            : undefined;
    const asn = asnNum ? (asOrg ? `${asnNum} (${asOrg})` : asnNum) : undefined;
    return { country, asn };
}

/**
 * Extracts client IP, country, ASN, User-Agent, and pathname from a Cloudflare Worker Request
 * or H3Event without leaking query parameters. Call lazily only when logging/alerting.
 */
export function extractRequestNetworkInfo(
    eventOrRequest: H3Event | RequestLike | undefined,
): RequestNetworkInfo {
    if (!eventOrRequest) {
        return {};
    }
    const req: RequestLike = "req" in eventOrRequest ? eventOrRequest.req : eventOrRequest;
    const headers = req.headers;

    const cfIp = sanitizeBoundedText(headers.get("cf-connecting-ip"), MAX_IP_LENGTH, false);
    const xffRaw = headers.get("x-forwarded-for");
    const xffFirst = xffRaw
        ? sanitizeBoundedText(xffRaw.split(",")[0], MAX_IP_LENGTH, false)
        : undefined;
    const ipAddress = cfIp ?? xffFirst;

    const cfMeta = readCloudflareMeta(eventOrRequest);
    const headerCountry = sanitizeBoundedText(headers.get("cf-ipcountry"), 8, false)?.toUpperCase();
    const country =
        cfMeta.country ?? (headerCountry && headerCountry !== "XX" ? headerCountry : undefined);
    const userAgent = sanitizeBoundedText(headers.get("user-agent"), MAX_UA_LENGTH, false);
    const path = sanitizeBoundedText(extractPathnameFast(req.url), MAX_PATH_LENGTH, false);

    return {
        ipAddress,
        country,
        asn: cfMeta.asn,
        userAgent,
        path,
    };
}

interface BurstWindow {
    count: number;
    expiresAtMs: number;
}

/**
 * Synchronous, bounded per-isolate sliding-window burst counter (never stores Promises)
 * with per-entry expiry timestamps so mixed 5m / 10m windows never prematurely evict each other.
 */
export class SecurityBurstTracker {
    private readonly windows = new Map<string, BurstWindow>();

    record(key: string, windowMs: number, nowMs = Date.now()): number {
        const existing = this.windows.get(key);
        if (!existing || nowMs >= existing.expiresAtMs) {
            setBoundedMapEntry(
                this.windows,
                key,
                { count: 1, expiresAtMs: nowMs + windowMs },
                MAX_BURST_ENTRIES,
                { nowMs, getExpiresAt: (v) => v.expiresAtMs },
            );
            return 1;
        }
        existing.count += 1;
        touchLruMapEntry(this.windows, key, existing);
        return existing.count;
    }

    reset(): void {
        this.windows.clear();
    }
}

export const securityBurstTracker = new SecurityBurstTracker();

/**
 * Logarithmic burst sampler that prevents unauthenticated probe/401 floods from amplifying
 * into 3 D1 queries per request while still recording initial detection, severity escalation,
 * and periodic flood milestones.
 */
export function shouldSampleBurstIncident(count: number, threshold: number): boolean {
    if (count < threshold) {
        return false;
    }
    if (count === threshold) {
        return true;
    }
    if (threshold === 1 && count === 3) {
        return true;
    }
    return count === 10 || count === 25 || count === 50 || count % 100 === 0;
}

export const AUTH_401_BURST_THRESHOLD = 10;
export const AUTH_401_MEDIUM_THRESHOLD = 25;
export const AUTH_401_HIGH_THRESHOLD = 100;
export const EDGE_SCANNER_BURST_THRESHOLD = 5;
export const EDGE_PROBE_MEDIUM_THRESHOLD = 10;
export const EDGE_PROBE_HIGH_THRESHOLD = 50;

/**
 * Classifies unauthenticated 401 burst counts (5-minute window) for /api/admin/* and /mcp.
 * Single expired browser tabs (~5-7 parallel calls) stay below threshold; sustained floods escalate.
 */
export function classifyAuth401BurstSeverity(hits: number): SecurityIncidentSeverity {
    if (hits >= AUTH_401_HIGH_THRESHOLD) {
        return "high";
    }
    if (hits >= AUTH_401_MEDIUM_THRESHOLD) {
        return "medium";
    }
    return "low";
}

/**
 * Classifies blocked 404 edge probe counts (5-minute window) for sensitive dotfiles and scanners.
 */
export function classifyEdgeProbeSeverity(hits: number): SecurityIncidentSeverity {
    if (hits >= EDGE_PROBE_HIGH_THRESHOLD) {
        return "high";
    }
    if (hits >= EDGE_PROBE_MEDIUM_THRESHOLD) {
        return "medium";
    }
    return "low";
}

const IMMEDIATE_SECRET_PROBES = /^\/(?:\.env(?:\.|$)|\.git(?:\/|$)|\.aws(?:\/|$)|\.ssh(?:\/|$))/i;

const SCANNER_PROBE_PATTERNS: readonly RegExp[] = [
    /^\/wp-(?:admin|login|content|includes)(?:\/|\.|$)/i,
    /^\/xmlrpc\.php$/i,
    /^\/phpmyadmin(?:\/|$)/i,
    /^\/actuator(?:\/|$)/i,
    /^\/server-status$/i,
    /^\/vendor\/phpunit(?:\/|$)/i,
    /^\/(?:config|backup|dump|db|admin)\.(?:php|sql|bak|zip|tar|gz|yml|yaml|json)$/i,
];

function decodePathnameSafely(pathname: string): string {
    try {
        return decodeURIComponent(pathname);
    } catch {
        return pathname.replaceAll(/%[0-9a-fA-F]{2}/g, (match) => {
            try {
                return decodeURIComponent(match);
            } catch {
                return match;
            }
        });
    }
}

export function normalizeProbePathname(pathname: string): string {
    let current = pathname;
    const hashIdx = current.indexOf("#");
    if (hashIdx >= 0) {
        current = current.slice(0, hashIdx);
    }
    const queryIdx = current.indexOf("?");
    if (queryIdx >= 0) {
        current = current.slice(0, queryIdx);
    }
    for (let i = 0; i < 3 && current.includes("%"); i++) {
        const decoded = decodePathnameSafely(current);
        if (decoded === current) {
            break;
        }
        current = decoded;
    }
    if (current.includes("\\")) {
        current = current.replaceAll("\\", "/");
    }
    if (current.includes("//")) {
        current = current.replaceAll(/\/{2,}/g, "/");
    }
    if (current.includes("/.") || current === ".") {
        const trailingSlash = current.endsWith("/") && current.length > 1;
        const segments = current.split("/");
        const stack: string[] = [];
        for (const seg of segments) {
            if (!seg || seg === ".") {
                continue;
            }
            if (seg === "..") {
                stack.pop();
                continue;
            }
            stack.push(seg);
        }
        current = `/${stack.join("/")}${trailingSlash && stack.length > 0 ? "/" : ""}`;
    }
    return current;
}

function matchesRoutePrefix(path: string, prefix: string): boolean {
    return path === prefix || path.startsWith(`${prefix}/`);
}

/**
 * Classifies well-known autonomous scanner probe paths with O(1) prefix rejection for normal routes.
 */
export function classifyHighRiskProbePath(
    pathname: string,
): "secret_probe" | "scanner_probe" | null {
    const normalized = normalizeProbePathname(pathname);
    if (
        normalized.length <= 1 ||
        matchesRoutePrefix(normalized, "/admin") ||
        normalized.startsWith("/api/") ||
        matchesRoutePrefix(normalized, "/uptime") ||
        matchesRoutePrefix(normalized, "/changelog") ||
        matchesRoutePrefix(normalized, "/invite") ||
        matchesRoutePrefix(normalized, "/overlay") ||
        matchesRoutePrefix(normalized, "/studio") ||
        matchesRoutePrefix(normalized, "/login") ||
        matchesRoutePrefix(normalized, "/oauth") ||
        matchesRoutePrefix(normalized, "/mcp") ||
        normalized.startsWith("/_nuxt/") ||
        normalized.startsWith("/.well-known/")
    ) {
        return null;
    }
    if (IMMEDIATE_SECRET_PROBES.test(normalized)) {
        return "secret_probe";
    }
    for (const pattern of SCANNER_PROBE_PATTERNS) {
        if (pattern.test(normalized)) {
            return "scanner_probe";
        }
    }
    return null;
}
