import { isRecord, readEnvCsv } from "./env";
import type { EnvRecord } from "./env";

const SNOWFLAKE_RE = /^\d{17,22}$/;
const LOOPBACK_HOSTS = new Set(["localhost", "127.0.0.1", "::1"]);

export type ProcessEnvLike = Readonly<Record<string, string | undefined>>;

export interface DevAuthRequestLike {
    url: string;
    headers: Headers;
}

export interface CookieSerializeOptions {
    maxAge?: number;
    domain?: string;
    path?: string;
    expires?: Date;
    httpOnly?: boolean;
    secure?: boolean;
    sameSite?: string | boolean;
    partitioned?: boolean;
}

function readProcessEnv(override?: ProcessEnvLike): ProcessEnvLike {
    if (override) {
        return override;
    }
    const maybeProcess: unknown = Reflect.get(globalThis, "process");
    if (isRecord(maybeProcess) && isRecord(maybeProcess.env)) {
        return maybeProcess.env as ProcessEnvLike;
    }
    return {};
}

function isTruthyFlag(raw: string | undefined): boolean {
    if (!raw) {
        return false;
    }
    const normalized = raw.trim().toLowerCase();
    return normalized === "1" || normalized === "true";
}

/**
 * Checks whether the opt-in local dev auth bypass is active.
 * Requires compile-time dev mode (`import.meta.dev`), non-production `NODE_ENV`,
 * and explicit opt-in via `VOICETT_DEV_LOCAL_AUTH=1` (intentionally omitted from `server/env.ts`).
 */
export function isDevLocalAuthEnabled(isDevMode: boolean, processEnv?: ProcessEnvLike): boolean {
    if (!isDevMode) {
        return false;
    }
    const env = readProcessEnv(processEnv);
    if ((env.NODE_ENV ?? "").trim().toLowerCase() === "production") {
        return false;
    }
    return isTruthyFlag(env.VOICETT_DEV_LOCAL_AUTH);
}

/**
 * Extracts a lowercase hostname from a Host / X-Forwarded-Host header value or bare host string,
 * handling bare `::1` and IPv6 bracket notation (`[::1]:3000`) while rejecting comma-lists,
 * userinfo/path smuggling (`evil.test@localhost`, `localhost/evil.test`), or malformed values.
 */
function extractHostHeaderHostname(rawHost: string): string | null {
    const trimmed = rawHost.trim();
    if (trimmed.length === 0 || trimmed.includes(",") || /[\s@/?#\\]/.test(trimmed)) {
        return null;
    }
    if (trimmed === "::1") {
        return "::1";
    }
    try {
        const parsed = new URL(`http://${trimmed}`);
        if (
            parsed.username !== "" ||
            parsed.password !== "" ||
            parsed.pathname !== "/" ||
            parsed.search !== "" ||
            parsed.hash !== ""
        ) {
            return null;
        }
        return parsed.hostname.toLowerCase();
    } catch {
        return null;
    }
}

/**
 * Returns true only for loopback hostnames (`localhost`, `127.0.0.1`, `::1`, `[::1]`),
 * with optional port suffix. Rejects spoofed suffixes such as `localhost.attacker.test`.
 */
export function isLoopbackHost(rawHost: string): boolean {
    const hostname = extractHostHeaderHostname(rawHost);
    if (!hostname) {
        return false;
    }
    const bare =
        hostname.startsWith("[") && hostname.endsWith("]") ? hostname.slice(1, -1) : hostname;
    return LOOPBACK_HOSTS.has(bare);
}

/**
 * Verifies the incoming request originates directly from loopback without Cloudflare or
 * reverse-proxy host forwarding (blocking dev tunnels such as cloudflared/ngrok).
 */
export function isLoopbackLocalRequest(req: DevAuthRequestLike): boolean {
    if (req.headers.has("cf-ray") || req.headers.has("cf-connecting-ip")) {
        return false;
    }
    let parsedUrl: URL;
    try {
        parsedUrl = new URL(req.url);
    } catch {
        return false;
    }
    if (!isLoopbackHost(parsedUrl.hostname)) {
        return false;
    }
    const hostHeader = req.headers.get("host");
    if (hostHeader !== null && !isLoopbackHost(hostHeader)) {
        return false;
    }
    const forwardedHost = req.headers.get("x-forwarded-host");
    if (forwardedHost !== null && !isLoopbackHost(forwardedHost)) {
        return false;
    }
    return true;
}

/**
 * Guards state-changing dev session creation against cross-site browser requests (CSRF)
 * while still allowing local CLI / browser same-origin POSTs.
 */
export function isSameOriginDevRequest(req: DevAuthRequestLike): boolean {
    const fetchSite = (req.headers.get("sec-fetch-site") ?? "").trim().toLowerCase();
    if (fetchSite === "cross-site") {
        return false;
    }

    let requestOrigin: string;
    try {
        requestOrigin = new URL(req.url).origin;
    } catch {
        return false;
    }

    const originHeader = req.headers.get("origin");
    if (originHeader !== null) {
        try {
            return new URL(originHeader).origin === requestOrigin;
        } catch {
            return false;
        }
    }

    const refererHeader = req.headers.get("referer");
    if (refererHeader !== null) {
        try {
            return new URL(refererHeader).origin === requestOrigin;
        } catch {
            return false;
        }
    }

    return true;
}

/**
 * Resolves the Discord owner snowflake ID for local dev sign-in:
 * 1. Explicit `VOICETT_DEV_LOCAL_OWNER_ID` (when valid Discord snowflake)
 * 2. First valid Discord snowflake from `OWNER_USER_IDS`
 */
export function resolveDevLocalOwnerId(env: EnvRecord, processEnv?: ProcessEnvLike): string | null {
    const localEnv = readProcessEnv(processEnv);
    const explicit = (localEnv.VOICETT_DEV_LOCAL_OWNER_ID ?? "").trim();
    if (explicit.length > 0) {
        return SNOWFLAKE_RE.test(explicit) ? explicit : null;
    }
    for (const candidate of readEnvCsv(env, "OWNER_USER_IDS")) {
        if (SNOWFLAKE_RE.test(candidate)) {
            return candidate;
        }
    }
    return null;
}

export function resolveDevLocalOwnerName(processEnv?: ProcessEnvLike): string {
    const localEnv = readProcessEnv(processEnv);
    const raw = (localEnv.VOICETT_DEV_LOCAL_OWNER_NAME ?? "").trim();
    return raw.length > 0 ? raw.slice(0, 64) : "Local Dev Owner";
}

/**
 * Signs a Better Auth cookie value with HMAC-SHA256 using the exact `better-call` format:
 * `encodeURIComponent(`${value}.${base64(HMAC-SHA256(value, secret))}`)`.
 */
export async function signBetterAuthCookieValue(value: string, secret: string): Promise<string> {
    const encoder = new TextEncoder();
    const key = await crypto.subtle.importKey(
        "raw",
        encoder.encode(secret),
        { name: "HMAC", hash: "SHA-256" },
        false,
        ["sign"],
    );
    const signatureBuf = await crypto.subtle.sign("HMAC", key, encoder.encode(value));
    const bytes = new Uint8Array(signatureBuf);
    let binary = "";
    for (const byte of bytes) {
        binary += String.fromCharCode(byte);
    }
    const signature = btoa(binary);
    return encodeURIComponent(`${value}.${signature}`);
}

function formatCookieAttributes(options: CookieSerializeOptions): string {
    let attrs = "";
    if (
        typeof options.maxAge === "number" &&
        Number.isFinite(options.maxAge) &&
        options.maxAge >= 0
    ) {
        attrs += `; Max-Age=${Math.floor(options.maxAge)}`;
    }
    if (options.domain) {
        attrs += `; Domain=${options.domain}`;
    }
    attrs += `; Path=${options.path ?? "/"}`;
    if (options.expires) {
        attrs += `; Expires=${options.expires.toUTCString()}`;
    }
    if (options.httpOnly !== false) {
        attrs += "; HttpOnly";
    }
    if (options.secure) {
        attrs += "; Secure";
    }
    if (typeof options.sameSite === "string" && options.sameSite.length > 0) {
        attrs += `; SameSite=${options.sameSite.charAt(0).toUpperCase()}${options.sameSite.slice(1)}`;
    } else if (options.sameSite === true) {
        attrs += "; SameSite=Strict";
    }
    if (options.partitioned) {
        attrs += "; Partitioned";
    }
    return attrs;
}

export async function buildBetterAuthSessionSetCookieHeader(params: {
    cookieName: string;
    token: string;
    secret: string;
    attributes?: CookieSerializeOptions;
}): Promise<string> {
    const signedValue = await signBetterAuthCookieValue(params.token, params.secret);
    return `${params.cookieName}=${signedValue}${formatCookieAttributes(params.attributes ?? {})}`;
}

export function buildExpiredCookieHeader(
    cookieName: string,
    attributes?: CookieSerializeOptions,
): string {
    return `${cookieName}=${formatCookieAttributes({ ...attributes, maxAge: 0 })}`;
}
