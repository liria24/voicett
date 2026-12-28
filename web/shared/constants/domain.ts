export const COST_RANGES = ["1h", "6h", "24h", "3d", "7d", "30d"] as const;
export const TIME_RANGES = ["24h", "7d", "30d"] as const;
export const UPTIME_WINDOWS = ["72h", "30d", "90d"] as const;
export const INFRA_LOG_TYPES = ["runtime", "build", "http"] as const;

export const CHANGELOG_CATEGORIES = ["feature", "improvement", "fix", "announcement"] as const;
export const CHANGELOG_STATUSES = ["draft", "published", "archived"] as const;
export const CHANGELOG_FILTERS = ["all", "draft", "published", "archived"] as const;
export const ALLOWED_CHANGELOG_TAGS = [
    "a",
    "blockquote",
    "br",
    "code",
    "del",
    "em",
    "h1",
    "h2",
    "h3",
    "h4",
    "h5",
    "h6",
    "hr",
    "li",
    "ol",
    "p",
    "pre",
    "s",
    "strong",
    "sub",
    "sup",
    "table",
    "tbody",
    "td",
    "th",
    "thead",
    "tr",
    "ul",
] as const;

export const FEEDBACK_STATUSES = ["open", "resolved"] as const;
export const FEEDBACK_FILTERS = ["all", "open", "resolved"] as const;

export const BOT_ONLINE_STATUSES = ["online", "idle", "dnd", "invisible"] as const;
export const BOT_ACTIVITY_TYPES = [
    "none",
    "custom",
    "playing",
    "listening",
    "watching",
    "competing",
] as const;

export const FEATURE_FLAG_ROLLOUT_SCOPES = ["guild", "user"] as const;

export const SECURITY_INCIDENT_SEVERITIES = ["low", "medium", "high", "critical"] as const;
export const SECURITY_EVENT_SEVERITIES = ["info", "low", "medium", "high", "critical"] as const;
export const SECURITY_INCIDENT_STATUSES = [
    "open",
    "acknowledged",
    "resolved",
    "false_positive",
] as const;
export const SECURITY_INCIDENT_STATUS_FILTERS = [
    "active",
    "open",
    "acknowledged",
    "resolved",
    "false_positive",
    "all",
] as const;
export const SECURITY_ORIGIN_KINDS = [
    "owner_ip",
    "owner_country",
    "owner_asn",
    "owner_ua",
    "oauth_client",
] as const;

/**
 * Single source of truth for secret detection & log redaction patterns.
 * Non-global base expressions (safe for `.test()`); log redaction clones with `g` flag.
 */
export const SECRET_PATTERN_SOURCES = {
    privateKeyHeader: /-----BEGIN\s+(?:RSA\s+|EC\s+|OPENSSH\s+)?PRIVATE\s+KEY-----/,
    privateKeyBlock:
        /-----BEGIN\s+(?:RSA\s+|EC\s+|OPENSSH\s+)?PRIVATE\s+KEY-----[\s\S]*?-----END\s+(?:RSA\s+|EC\s+|OPENSSH\s+)?PRIVATE\s+KEY-----/,
    githubToken: /\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}\b|\bgithub_pat_[A-Za-z0-9_]{30,}\b/,
    discordWebhookUrl:
        /https:\/\/(?:canary\.|ptb\.)?discord(?:app)?\.com\/api\/webhooks\/\d+\/[A-Za-z0-9_-]{20,}/i,
    discordBotToken: /\b[MNO][A-Za-z0-9_-]{23,28}\.[A-Za-z0-9_-]{6}\.[A-Za-z0-9_-]{27,}/,
    jwtBearerToken: /\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}/,
    awsAccessKey: /\bAKIA[0-9A-Z]{16}\b/,
} as const;
