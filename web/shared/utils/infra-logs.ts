import type {
    InfraHttpLogEntry,
    InfraHttpStatusClass,
    InfraLogAttribute,
    InfraLogEntry,
    InfraLogLevel,
} from "../types/infra";

const MAX_LOG_MESSAGE_CHARS = 4096;
const MAX_ATTR_VALUE_CHARS = 512;
const MAX_ATTR_KEY_CHARS = 128;
const MAX_ATTR_COUNT = 24;

const REPO_SLUG_RE = /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/;
const COMMIT_SHA_RE = /^[0-9a-f]{7,40}$/i;

const SECRET_REDACTION_RULES: readonly { pattern: RegExp; replacement: string }[] = [
    {
        pattern:
            /-----BEGIN\s+(?:RSA\s+|EC\s+|OPENSSH\s+)?PRIVATE\s+KEY-----[\s\S]*?-----END\s+(?:RSA\s+|EC\s+|OPENSSH\s+)?PRIVATE\s+KEY-----/g,
        replacement: "[REDACTED_PRIVATE_KEY]",
    },
    {
        pattern: /-----BEGIN\s+(?:RSA\s+|EC\s+|OPENSSH\s+)?PRIVATE\s+KEY-----/g,
        replacement: "[REDACTED_PRIVATE_KEY]",
    },
    {
        pattern: /\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}\b|\bgithub_pat_[A-Za-z0-9_]{30,}\b/g,
        replacement: "[REDACTED_GITHUB_TOKEN]",
    },
    {
        pattern:
            /https:\/\/(?:canary\.|ptb\.)?discord(?:app)?\.com\/api\/webhooks\/\d+\/[A-Za-z0-9_-]{20,}/gi,
        replacement: "[REDACTED_DISCORD_WEBHOOK]",
    },
    {
        pattern: /\b[MNO][A-Za-z0-9_-]{23,28}\.[A-Za-z0-9_-]{6}\.[A-Za-z0-9_-]{27,}/g,
        replacement: "[REDACTED_DISCORD_TOKEN]",
    },
    {
        pattern: /\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}/g,
        replacement: "[REDACTED_JWT]",
    },
    {
        pattern: /\bAKIA[0-9A-Z]{16}\b/g,
        replacement: "[REDACTED_AWS_KEY]",
    },
    {
        pattern: /\b(Bearer\s+)[A-Za-z0-9._~+/=-]{16,}/gi,
        replacement: "$1[REDACTED]",
    },
];

const RESERVED_SLOG_KEYS = new Set([
    "time",
    "ts",
    "timestamp",
    "level",
    "lvl",
    "severity",
    "msg",
    "message",
]);

export interface RawRailwayLogAttribute {
    key?: unknown;
    value?: unknown;
}

export interface RawRailwayLog {
    timestamp?: unknown;
    message?: unknown;
    severity?: unknown;
    attributes?: unknown;
}

export interface RawRailwayHttpLog {
    timestamp?: unknown;
    requestId?: unknown;
    method?: unknown;
    path?: unknown;
    host?: unknown;
    httpStatus?: unknown;
    totalDuration?: unknown;
    upstreamRqDuration?: unknown;
    txBytes?: unknown;
    rxBytes?: unknown;
    edgeRegion?: unknown;
    srcIp?: unknown;
    clientUa?: unknown;
    upstreamErrors?: unknown;
    responseDetails?: unknown;
}

function isPlainRecord(value: unknown): value is Record<string, unknown> {
    return typeof value === "object" && value !== null && !Array.isArray(value);
}

/**
 * Strips ANSI escape sequences (CSI/OSC), C0/C1 control characters, and Unicode BiDi
 * override/isolate characters using a single char-code scan with slice fast-path.
 */
export function stripAnsiAndControl(raw: string): string {
    if (!raw) {
        return "";
    }
    const len = raw.length;
    let out = "";
    let sliceStart = 0;
    let mutated = false;

    for (let i = 0; i < len; i++) {
        const code = raw.charCodeAt(i);
        // Fast path: printable ASCII and regular non-BiDi Unicode characters
        if (
            (code >= 0x20 && code < 0x7f) ||
            code === 0x0a ||
            (code > 0x9f && (code < 0x202a || code > 0x202e) && (code < 0x2066 || code > 0x2069))
        ) {
            continue;
        }
        mutated = true;
        if (i > sliceStart) {
            out += raw.slice(sliceStart, i);
        }
        // ESC sequences
        if (code === 0x1b) {
            const next = i + 1 < len ? raw.charCodeAt(i + 1) : -1;
            if (next === 0x5b) {
                i += 2;
                while (i < len) {
                    const c = raw.charCodeAt(i);
                    if (c >= 0x40 && c <= 0x7e) {
                        break;
                    }
                    i++;
                }
            } else if (next === 0x5d) {
                i += 2;
                while (i < len) {
                    const c = raw.charCodeAt(i);
                    if (c === 0x07) {
                        break;
                    }
                    if (c === 0x1b && i + 1 < len && raw.charCodeAt(i + 1) === 0x5c) {
                        i++;
                        break;
                    }
                    i++;
                }
            }
            sliceStart = i + 1;
            continue;
        }
        if (code === 0x09) {
            out += " ";
        }
        sliceStart = i + 1;
    }

    if (!mutated) {
        return raw;
    }
    if (sliceStart < len) {
        out += raw.slice(sliceStart);
    }
    return out;
}

export function redactLogText(raw: string): string {
    if (!raw) {
        return "";
    }
    let text = raw;
    for (const rule of SECRET_REDACTION_RULES) {
        text = text.replace(rule.pattern, rule.replacement);
    }
    return text;
}

function sanitizeLogString(raw: string, maxChars: number): string {
    // Cap input before regex scanning to bound CPU cost on unexpectedly large log lines.
    const scanCap = Math.max(maxChars * 4, 16_384);
    const bounded = raw.length > scanCap ? raw.slice(0, scanCap) : raw;
    const cleaned = redactLogText(stripAnsiAndControl(bounded)).trim();
    if (cleaned.length <= maxChars) {
        return cleaned;
    }
    return `${cleaned.slice(0, maxChars - 1)}…`;
}

export function normalizeLogLevel(raw: string | null | undefined): InfraLogLevel {
    if (!raw) {
        return "info";
    }
    const lower = raw.trim().toLowerCase();
    switch (lower) {
        case "error":
        case "err":
        case "fatal":
        case "critical":
        case "crit":
        case "panic":
        case "stderr":
            return "error";
        case "warn":
        case "warning":
        case "wrn":
            return "warn";
        case "debug":
        case "dbg":
        case "trace":
            return "debug";
        default:
            return "info";
    }
}

function stringifyAttributeValue(value: unknown): string {
    if (typeof value === "string") {
        return value;
    }
    if (typeof value === "number" || typeof value === "boolean") {
        return String(value);
    }
    if (value === null || value === undefined) {
        return "null";
    }
    try {
        return JSON.stringify(value);
    } catch {
        return "[unserializable]";
    }
}

function unquoteJsonScalar(raw: string): string {
    if (raw.length >= 2 && raw.startsWith('"') && raw.endsWith('"')) {
        try {
            const parsed: unknown = JSON.parse(raw);
            if (typeof parsed === "string") {
                return parsed;
            }
        } catch {
            // Keep original value if not valid JSON string.
        }
    }
    return raw;
}

function parseEmbeddedSlogJson(message: string): {
    message: string;
    level: string | null;
    attributes: InfraLogAttribute[];
} | null {
    const trimmed = message.trim();
    if (!trimmed.startsWith("{") || !trimmed.endsWith("}")) {
        return null;
    }
    let parsed: unknown;
    try {
        parsed = JSON.parse(trimmed);
    } catch {
        return null;
    }
    if (!isPlainRecord(parsed)) {
        return null;
    }
    const msgCandidate =
        typeof parsed.msg === "string"
            ? parsed.msg
            : typeof parsed.message === "string"
              ? parsed.message
              : null;
    const levelCandidate =
        typeof parsed.level === "string"
            ? parsed.level
            : typeof parsed.severity === "string"
              ? parsed.severity
              : typeof parsed.lvl === "string"
                ? parsed.lvl
                : null;
    if (msgCandidate === null && levelCandidate === null) {
        return null;
    }

    const attrs: InfraLogAttribute[] = [];
    for (const [k, v] of Object.entries(parsed)) {
        if (RESERVED_SLOG_KEYS.has(k.toLowerCase())) {
            continue;
        }
        attrs.push({ key: k, value: stringifyAttributeValue(v) });
    }
    return {
        message: msgCandidate ?? trimmed,
        level: levelCandidate,
        attributes: attrs,
    };
}

function computeStableLogId(
    timestamp: string,
    level: InfraLogLevel,
    message: string,
    attributes: readonly InfraLogAttribute[],
): string {
    let hash = 0x811c9dc5;
    const mix = (text: string): void => {
        for (let i = 0; i < text.length; i++) {
            hash ^= text.charCodeAt(i);
            hash = Math.imul(hash, 0x01000193);
        }
    };
    mix(timestamp);
    mix("|");
    mix(level);
    mix("|");
    mix(message);
    for (const attr of attributes) {
        mix("|");
        mix(attr.key);
        mix("=");
        mix(attr.value);
    }
    return `${timestamp}#${(hash >>> 0).toString(36)}`;
}

export function parseRuntimeLogLine(raw: RawRailwayLog): InfraLogEntry | null {
    const timestamp =
        typeof raw.timestamp === "string" && raw.timestamp.trim().length > 0
            ? raw.timestamp.trim()
            : "";
    if (!timestamp) {
        return null;
    }

    const rawMessage = typeof raw.message === "string" ? raw.message : "";
    const embedded = parseEmbeddedSlogJson(rawMessage);

    const rawSeverity =
        typeof raw.severity === "string" && raw.severity.trim().length > 0
            ? raw.severity
            : (embedded?.level ?? null);

    let level = normalizeLogLevel(rawSeverity);
    if (embedded?.level && level === "info") {
        level = normalizeLogLevel(embedded.level);
    }

    const attrMap = new Map<string, string>();

    if (Array.isArray(raw.attributes)) {
        for (const item of raw.attributes) {
            if (!isPlainRecord(item)) {
                continue;
            }
            const rawKey = typeof item.key === "string" ? item.key.trim() : "";
            if (!rawKey || RESERVED_SLOG_KEYS.has(rawKey.toLowerCase())) {
                if (rawKey.toLowerCase() === "level" && typeof item.value === "string") {
                    level = normalizeLogLevel(unquoteJsonScalar(item.value));
                }
                continue;
            }
            const cleanKey = sanitizeLogString(rawKey, MAX_ATTR_KEY_CHARS);
            const rawVal =
                typeof item.value === "string"
                    ? unquoteJsonScalar(item.value)
                    : stringifyAttributeValue(item.value);
            const cleanVal = sanitizeLogString(rawVal, MAX_ATTR_VALUE_CHARS);
            if (cleanKey) {
                attrMap.set(cleanKey, cleanVal);
            }
        }
    }

    if (embedded) {
        for (const attr of embedded.attributes) {
            const cleanKey = sanitizeLogString(attr.key, MAX_ATTR_KEY_CHARS);
            if (!cleanKey || attrMap.has(cleanKey)) {
                continue;
            }
            attrMap.set(cleanKey, sanitizeLogString(attr.value, MAX_ATTR_VALUE_CHARS));
        }
    }

    const attributes: InfraLogAttribute[] = [];
    for (const [key, value] of attrMap) {
        if (attributes.length >= MAX_ATTR_COUNT) {
            break;
        }
        attributes.push({ key, value });
    }

    const message = sanitizeLogString(embedded?.message ?? rawMessage, MAX_LOG_MESSAGE_CHARS);
    const id = computeStableLogId(timestamp, level, message, attributes);

    return {
        id,
        timestamp,
        level,
        message,
        attributes,
    };
}

export function parseBuildLogLine(raw: RawRailwayLog): InfraLogEntry | null {
    const timestamp =
        typeof raw.timestamp === "string" && raw.timestamp.trim().length > 0
            ? raw.timestamp.trim()
            : "";
    if (!timestamp) {
        return null;
    }
    const rawMessage = typeof raw.message === "string" ? raw.message : "";
    const level = normalizeLogLevel(typeof raw.severity === "string" ? raw.severity : null);
    const message = sanitizeLogString(rawMessage, MAX_LOG_MESSAGE_CHARS);
    const id = computeStableLogId(timestamp, level, message, []);
    return {
        id,
        timestamp,
        level,
        message,
        attributes: [],
    };
}

export function classifyHttpStatus(status: number): Exclude<InfraHttpStatusClass, "all"> | "other" {
    if (status >= 200 && status < 300) {
        return "2xx";
    }
    if (status >= 300 && status < 400) {
        return "3xx";
    }
    if (status >= 400 && status < 500) {
        return "4xx";
    }
    if (status >= 500 && status < 600) {
        return "5xx";
    }
    return "other";
}

function readOptionalFiniteNumber(value: unknown): number | null {
    return typeof value === "number" && Number.isFinite(value) ? value : null;
}

function readOptionalSanitizedString(value: unknown, maxChars: number): string | null {
    if (typeof value !== "string") {
        return null;
    }
    const cleaned = sanitizeLogString(value, maxChars);
    return cleaned.length > 0 ? cleaned : null;
}

export function normalizeHttpLog(raw: RawRailwayHttpLog): InfraHttpLogEntry | null {
    const timestamp =
        typeof raw.timestamp === "string" && raw.timestamp.trim().length > 0
            ? raw.timestamp.trim()
            : "";
    if (!timestamp) {
        return null;
    }
    const method = readOptionalSanitizedString(raw.method, 16)?.toUpperCase() ?? "GET";
    const path = readOptionalSanitizedString(raw.path, 512) ?? "/";
    const httpStatus = readOptionalFiniteNumber(raw.httpStatus) ?? 0;
    const requestId = readOptionalSanitizedString(raw.requestId, 128) ?? "";
    const id = requestId
        ? `${timestamp}#${requestId}`
        : computeStableLogId(timestamp, "info", `${method} ${path} ${httpStatus}`, []);

    return {
        id,
        timestamp,
        request_id: requestId,
        method,
        path,
        host: readOptionalSanitizedString(raw.host, 256),
        http_status: Math.round(httpStatus),
        status_class: classifyHttpStatus(httpStatus),
        total_duration_ms: readOptionalFiniteNumber(raw.totalDuration),
        upstream_duration_ms: readOptionalFiniteNumber(raw.upstreamRqDuration),
        tx_bytes: readOptionalFiniteNumber(raw.txBytes),
        rx_bytes: readOptionalFiniteNumber(raw.rxBytes),
        edge_region: readOptionalSanitizedString(raw.edgeRegion, 64),
        src_ip: readOptionalSanitizedString(raw.srcIp, 64),
        client_ua: readOptionalSanitizedString(raw.clientUa, 256),
        upstream_errors: readOptionalSanitizedString(raw.upstreamErrors, 512),
        response_details: readOptionalSanitizedString(raw.responseDetails, 512),
    };
}

/**
 * Compares ISO-8601 timestamps chronologically by parsed epoch milliseconds rather than
 * lexicographical order (which breaks when fractional seconds omit trailing zeros).
 */
export function isNewerTimestamp(candidate: string, current: string | null): boolean {
    if (!candidate) {
        return false;
    }
    if (!current) {
        return true;
    }
    const tc = Date.parse(candidate);
    const tcur = Date.parse(current);
    if (Number.isFinite(tc) && Number.isFinite(tcur)) {
        if (tc !== tcur) {
            return tc > tcur;
        }
        return false;
    }
    return candidate > current;
}

/**
 * Merges incoming log entries into an existing ascending chronological list, deduplicating
 * by deterministic entry ID and retaining at most `maxEntries` most-recent entries.
 * Precomputes parsed epoch timestamps once per item to avoid O(N log N) Date.parse churn.
 */
export function dedupAndSortLogs<T extends { id: string; timestamp: string }>(
    existing: readonly T[],
    incoming: readonly T[],
    maxEntries = 1000,
): T[] {
    if (incoming.length === 0) {
        return existing.length > maxEntries
            ? existing.slice(existing.length - maxEntries)
            : [...existing];
    }
    const seen = new Set<string>();
    const keyed: Array<{ item: T; ts: number }> = [];
    const append = (item: T): void => {
        if (seen.has(item.id)) {
            return;
        }
        seen.add(item.id);
        keyed.push({ item, ts: Date.parse(item.timestamp) });
    };
    for (const item of existing) {
        append(item);
    }
    for (const item of incoming) {
        append(item);
    }
    keyed.sort((a, b) => {
        if (Number.isFinite(a.ts) && Number.isFinite(b.ts) && a.ts !== b.ts) {
            return a.ts - b.ts;
        }
        return a.item.timestamp.localeCompare(b.item.timestamp);
    });
    const start = keyed.length > maxEntries ? keyed.length - maxEntries : 0;
    const out: T[] = [];
    for (let i = start; i < keyed.length; i++) {
        out.push(keyed[i]!.item);
    }
    return out;
}

/**
 * Builds a validated GitHub commit URL only when both `repo` and `sha` strictly match
 * expected GitHub formats (preventing injection of arbitrary hosts or traversal segments).
 */
export function buildSafeCommitUrl(
    repo: string | null | undefined,
    sha: string | null | undefined,
): string | null {
    const cleanRepo = repo?.trim() ?? "";
    const cleanSha = sha?.trim() ?? "";
    if (!REPO_SLUG_RE.test(cleanRepo) || !COMMIT_SHA_RE.test(cleanSha)) {
        return null;
    }
    const [owner, name] = cleanRepo.split("/");
    if (!owner || !name || owner === "." || owner === ".." || name === "." || name === "..") {
        return null;
    }
    return `https://github.com/${cleanRepo}/commit/${cleanSha}`;
}
