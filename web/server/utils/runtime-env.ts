import { getHostBinding, getRuntimeContext } from "vite-hub/runtime";
import type { ViteHubContext } from "vite-hub/runtime";
import type { H3Event } from "vite-hub/server";

import { appEnv } from "../env";
import type { AppServerEnv } from "../env";
import type { EnvRecord, OidcTokenBinding } from "./env";

const envByCarrier = new WeakMap<object, EnvRecord>();

/**
 * Reads typed, secret-protected server environment values declared in `server/env.ts`
 * via ViteHub's `@vite-hub/env` runtime.
 */
export function getServerEnv(eventOrRequest?: object): AppServerEnv {
    return appEnv.useServerEnv(eventOrRequest as ViteHubContext | undefined);
}

/**
 * Resolves the Cloudflare Workers OIDC service binding (`VOICETT_OIDC`), which is a non-string
 * host object and therefore retrieved via `getHostBinding()` rather than `@vite-hub/env`.
 */
export function getOidcTokenBinding(eventOrRequest?: object): OidcTokenBinding | undefined {
    const [error, binding] = getHostBinding<unknown>("VOICETT_OIDC", eventOrRequest);
    if (error || typeof binding !== "object" || binding === null) {
        return undefined;
    }
    if (typeof Reflect.get(binding, "getToken") !== "function") {
        return undefined;
    }
    return binding as OidcTokenBinding;
}

function setDefined(out: EnvRecord, key: string, value: unknown): void {
    if (value !== undefined) {
        out[key] = value;
    }
}

/**
 * Projects `appEnv.useServerEnv(event)` plus the `VOICETT_OIDC` Worker binding into a memoized
 * `EnvRecord` for request handlers, MCP tools, and Auth hooks (DB bindings are resolved natively
 * through `vite-hub/database` via `resolveAppDatabase()` / `resolveRawD1Binding()`).
 */
export function getRuntimeEnv(eventOrRequest?: object): EnvRecord {
    if (eventOrRequest) {
        const cached = envByCarrier.get(eventOrRequest);
        if (cached) {
            return cached;
        }
    }

    const s = getServerEnv(eventOrRequest);
    const out: EnvRecord = {};

    setDefined(out, "VOICETT_OIDC", getOidcTokenBinding(eventOrRequest));
    setDefined(out, "NODE_ENV", s.nodeEnv);
    setDefined(out, "VOICETT_ENV", s.voicettEnv);
    setDefined(out, "PUBLIC_BASE_URL", s.publicBaseUrl);
    setDefined(out, "OWNER_USER_IDS", s.ownerUserIds);

    setDefined(out, "CF_ACCESS_TEAM_DOMAIN", s.preview.accessTeamDomain);
    setDefined(out, "CF_ACCESS_PREVIEW_AUD", s.preview.accessAud);
    setDefined(out, "CF_ACCESS_PREVIEW_ALLOWED_EMAILS", s.preview.allowedEmails);

    setDefined(out, "VOICETT_API_BASE_URL", s.voicett.apiBaseUrl);
    setDefined(out, "VOICETT_OBS_WS_URL", s.voicett.obsWsUrl);
    setDefined(out, "OIDC_AUDIENCE", s.voicett.oidcAudience);
    setDefined(out, "DEV_LOCAL_BEARER_TOKEN", s.voicett.devLocalBearerToken);

    setDefined(out, "AUTH_DISCORD_CLIENT_ID", s.discord.clientId);
    setDefined(out, "AUTH_DISCORD_CLIENT_SECRET", s.discord.clientSecret);
    setDefined(out, "VITEHUB_SECRET", s.auth.vitehubSecret);

    setDefined(out, "RAILWAY_API_TOKEN", s.railway.apiToken);
    setDefined(out, "RAILWAY_PROJECT_ID", s.railway.projectId);
    setDefined(out, "RAILWAY_ENVIRONMENT_ID", s.railway.environmentId);
    setDefined(out, "RAILWAY_SERVICE_ID", s.railway.serviceId);
    setDefined(out, "RAILWAY_VOLUME_ID", s.railway.volumeId);

    setDefined(out, "CLOUDFLARE_API_TOKEN", s.cloudflare.apiToken);
    setDefined(out, "CLOUDFLARE_ACCOUNT_ID", s.cloudflare.accountId);
    setDefined(out, "CLOUDFLARE_WORKERS_SCRIPT_NAME", s.cloudflare.workersScriptName);
    setDefined(out, "CLOUDFLARE_D1_DATABASE_ID", s.cloudflare.d1DatabaseId);
    setDefined(out, "CLOUDFLARE_WORKERS_PLAN", s.cloudflare.workersPlan);

    setDefined(out, "FORGES_GITHUB_APP_ID", s.github.appId);
    setDefined(out, "FORGES_GITHUB_PRIVATE_KEY", s.github.privateKey);
    setDefined(out, "FORGES_GITHUB_INSTALLATION_ID", s.github.installationId);
    setDefined(out, "FORGES_GITHUB_REPO", s.github.repo);
    setDefined(out, "FORGES_GITHUB_REPOS", s.github.repos);
    setDefined(out, "FORGES_GITHUB_READ_ONLY", s.github.readOnly);

    setDefined(out, "SECURITY_WEBHOOK_URL", s.security.webhookUrl);
    setDefined(out, "SECURITY_ALERT_MIN_SEVERITY", s.security.alertMinSeverity);
    setDefined(
        out,
        "SECURITY_RAILWAY_MONTHLY_USD_THRESHOLD",
        s.security.railwayMonthlyUsdThreshold,
    );
    setDefined(out, "SECURITY_RAILWAY_MEMORY_PRESSURE_MIB", s.security.railwayMemoryPressureMib);
    setDefined(out, "SECURITY_ALLOWED_COUNTRIES", s.security.allowedCountries);

    setDefined(out, "GITHUB_ACTIONS_OIDC_AUDIENCE", s.githubActionsOidc.audience);
    setDefined(out, "GITHUB_ACTIONS_ALLOWED_REPO", s.githubActionsOidc.allowedRepo);
    setDefined(out, "GITHUB_ACTIONS_WORKFLOW_REF", s.githubActionsOidc.workflowRef);
    setDefined(out, "BOT_SYNC_PUBLIC_KEY", s.botSync.publicKey);

    if (eventOrRequest) {
        envByCarrier.set(eventOrRequest, out);
    }

    return out;
}

/**
 * Schedules a non-blocking background task (such as edge cache population) on Cloudflare Workers'
 * `waitUntil()` lifecycle when available, or detaches safely in local/test runtimes.
 */
export function scheduleWaitUntil(
    eventOrRequest: object | undefined,
    promise: Promise<unknown>,
): void {
    const safePromise = promise.catch(() => undefined);
    if (eventOrRequest) {
        const carrier = eventOrRequest as {
            waitUntil?: (p: Promise<unknown>) => void;
        };
        if (typeof carrier.waitUntil === "function") {
            carrier.waitUntil(safePromise);
            return;
        }
        try {
            getRuntimeContext(eventOrRequest as ViteHubContext).waitUntil(safePromise);
            return;
        } catch {
            // Fall through when Standard Context is unavailable.
        }
    }
    void safePromise;
}

/**
 * Returns a reusable `waitUntil` callback bound to the given request or event.
 */
export function createWaitUntil(eventOrRequest?: object): (promise: Promise<unknown>) => void {
    return (promise: Promise<unknown>) => scheduleWaitUntil(eventOrRequest, promise);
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
