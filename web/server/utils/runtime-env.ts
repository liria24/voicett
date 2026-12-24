import { getHostBinding, getRuntimeContext } from "vite-hub/runtime";
import type { H3Event } from "vite-hub/server";
import type { EnvRecord } from "./env";

const KNOWN_BINDING_KEYS = [
    "DB",
    "VOICETT_OIDC",
    "VOICETT_API_BASE_URL",
    "OIDC_AUDIENCE",
    "AUTH_DISCORD_CLIENT_ID",
    "DISCORD_CLIENT_ID",
    "AUTH_DISCORD_CLIENT_SECRET",
    "DISCORD_CLIENT_SECRET",
    "BETTER_AUTH_SECRET",
    "VITEHUB_SECRET",
    "OAUTH_STATE_SECRET",
    "PUBLIC_BASE_URL",
    "OWNER_USER_IDS",
    "RAILWAY_API_TOKEN",
    "RAILWAY_PROJECT_ID",
    "RAILWAY_ENVIRONMENT_ID",
    "RAILWAY_SERVICE_ID",
    "RAILWAY_VOLUME_ID",
    "CLOUDFLARE_API_TOKEN",
    "CLOUDFLARE_ACCOUNT_ID",
    "CLOUDFLARE_WORKERS_SCRIPT_NAME",
    "CLOUDFLARE_D1_DATABASE_ID",
    "CLOUDFLARE_WORKERS_PLAN",
    "FORGES_GITHUB_APP_ID",
    "FORGES_GITHUB_PRIVATE_KEY",
    "FORGES_GITHUB_INSTALLATION_ID",
    "FORGES_GITHUB_REPO",
    "FORGES_GITHUB_REPOS",
    "FORGES_GITHUB_READ_ONLY",
    "SECURITY_WEBHOOK_URL",
    "SECURITY_ALERT_MIN_SEVERITY",
    "SECURITY_RAILWAY_MONTHLY_USD_THRESHOLD",
    "SECURITY_RAILWAY_MEMORY_PRESSURE_MIB",
    "SECURITY_ALLOWED_COUNTRIES",
    "DEV_LOCAL_BEARER_TOKEN",
    "NODE_ENV",
] as const;

const envByCarrier = new WeakMap<object, EnvRecord>();

/**
 * Collects runtime environment variables and Cloudflare Worker bindings (such as `VOICETT_OIDC`)
 * via ViteHub's host-neutral `getHostBinding()` helper, falling back to `process.env` in local dev.
 * Results are memoized per `H3Event` / `Request` carrier object to avoid repeating 26 binding lookups.
 */
export function getRuntimeEnv(eventOrRequest?: object): EnvRecord {
    if (eventOrRequest) {
        const cached = envByCarrier.get(eventOrRequest);
        if (cached) {
            return cached;
        }
    }

    const out: EnvRecord = {};
    const procEnv = typeof process !== "undefined" ? process.env : undefined;

    for (const key of KNOWN_BINDING_KEYS) {
        const [error, value] = getHostBinding<unknown>(key, eventOrRequest);
        if (!error && value !== undefined) {
            out[key] = value;
            continue;
        }
        if (procEnv && procEnv[key] !== undefined) {
            out[key] = procEnv[key];
        }
    }

    if (eventOrRequest) {
        envByCarrier.set(eventOrRequest, out);
    }

    return out;
}

/**
 * Schedules a non-blocking background task (such as edge cache population) on Cloudflare Workers'
 * `waitUntil()` lifecycle when available, or detaches safely in local/test runtimes.
 */
export function scheduleWaitUntil(event: H3Event | undefined, promise: Promise<unknown>): void {
    const safePromise = promise.catch(() => undefined);
    if (event) {
        const eventWithWaitUntil = event as H3Event & {
            waitUntil?: (p: Promise<unknown>) => void;
        };
        if (typeof eventWithWaitUntil.waitUntil === "function") {
            eventWithWaitUntil.waitUntil(safePromise);
            return;
        }
        try {
            getRuntimeContext(event).waitUntil(safePromise);
            return;
        } catch {
            // Fall through when Standard Context is unavailable.
        }
    }
    void safePromise;
}

/**
 * Returns a reusable `waitUntil` callback bound to the given request event.
 */
export function createWaitUntil(event?: H3Event): (promise: Promise<unknown>) => void {
    return (promise: Promise<unknown>) => scheduleWaitUntil(event, promise);
}

/**
 * Resolves the memoized runtime environment alongside a request-bound `waitUntil` scheduler
 * so API routes and MCP tools share one uniform request-context glue helper.
 */
export function getRequestContext(event?: H3Event): {
    env: EnvRecord;
    waitUntil: (promise: Promise<unknown>) => void;
} {
    return {
        env: getRuntimeEnv(event),
        waitUntil: createWaitUntil(event),
    };
}
