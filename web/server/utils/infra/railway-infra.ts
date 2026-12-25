import type {
    InfraHttpLogEntry,
    InfraLogEntry,
    InfraLogsResponse,
    InfraLogSseErrorPayload,
    InfraLogSseLogsPayload,
    InfraLogSseReadyPayload,
    InfraLogSseReconnectPayload,
    InfraLogType,
    RailwayDeploymentDetail,
    RailwayDeploymentInstanceInfo,
    RailwayDomainEntry,
    RailwayEnvKeysSnapshot,
    RailwayInfraSnapshot,
    RailwayServiceConfig,
    RailwayVolumeDetail,
} from "../../../shared/types/infra";
import {
    buildSafeCommitUrl,
    dedupAndSortLogs,
    isNewerTimestamp,
    normalizeHttpLog,
    parseBuildLogLine,
    parseRuntimeLogLine,
    redactLogText,
    stripAnsiAndControl,
} from "../../../shared/utils/infra-logs";
import {
    edgeCacheRequest,
    getEdgeCache,
    setBoundedMapEntry,
    touchLruMapEntry,
    writeEdgeJsonCache,
} from "../edge-cache";
import { isRecord, readEnvString } from "../env";
import type { EnvRecord } from "../env";
import { cancelResponseBody, fetchJsonWithTimeout } from "../http-client";
import type { FetchLike } from "../voicett/transport";

const RAILWAY_GRAPHQL_ENDPOINT = "https://backboard.railway.com/graphql/v2";
const RAILWAY_WS_ENDPOINT = "wss://backboard.railway.com/graphql/v2";
const RAILWAY_INFRA_CACHE_PREFIX = "/__internal-cache/railway-infra-v1";
const RAILWAY_TIMEOUT_MS = 8_000;
const RAILWAY_INFRA_CACHE_TTL_MS = 120_000;
export const RAILWAY_INFRA_DEGRADED_CACHE_TTL_MS = 20_000;
const MAX_INFRA_CACHE_ENTRIES = 32;
const DEPLOYMENT_ID_RE = /^[a-zA-Z0-9_-]{8,64}$/;
const MAX_LOG_LIMIT = 500;
const DEFAULT_LOG_LIMIT = 200;
const MAX_FILTER_CHARS = 200;
const STREAM_WS_ACK_TIMEOUT_MS = 8_000;
const STREAM_SSE_HEARTBEAT_MS = 20_000;
const STREAM_WS_PING_INTERVAL_MS = 30_000;
const STREAM_WS_PONG_TIMEOUT_MS = 10_000;
const STREAM_MAX_LIFETIME_MS = 5 * 60_000;
const STREAM_MAX_EVENTS = 2_000;
const STREAM_SEEN_IDS_LIMIT = 4_000;
const STREAM_SUBSCRIPTION_OVERLAP_LIMIT = 50;

const SSE_TEXT_ENCODER = new TextEncoder();
const WS_TEXT_DECODER = new TextDecoder();
const SSE_PING_COMMENT_BYTES = SSE_TEXT_ENCODER.encode(": ping\n\n");

interface MemoryCacheEntry<T> {
    value: T;
    expiresAt: number;
}

const infraMemoryCache = new Map<string, MemoryCacheEntry<RailwayInfraSnapshot>>();
const ownershipMemoryCache = new Map<string, MemoryCacheEntry<boolean>>();

function infraEdgeRequest(namespace: string, cacheKey: string): Request {
    return edgeCacheRequest(RAILWAY_INFRA_CACHE_PREFIX, namespace, cacheKey);
}

function setBoundedCache<T>(
    map: Map<string, MemoryCacheEntry<T>>,
    key: string,
    entry: MemoryCacheEntry<T>,
    nowMs: number,
): void {
    setBoundedMapEntry(map, key, entry, MAX_INFRA_CACHE_ENTRIES, {
        nowMs,
        getExpiresAt: (item) => item.expiresAt,
    });
}

async function readInfraCache(
    edgeCache: Cache | null,
    cacheKey: string,
    nowMs: number,
): Promise<RailwayInfraSnapshot | null> {
    const mem = infraMemoryCache.get(cacheKey);
    if (mem) {
        if (mem.expiresAt > nowMs) {
            touchLruMapEntry(infraMemoryCache, cacheKey, mem);
            return mem.value;
        }
        infraMemoryCache.delete(cacheKey);
    }
    if (edgeCache) {
        try {
            const cachedRes = await edgeCache.match(infraEdgeRequest("snapshot", cacheKey));
            if (cachedRes) {
                const raw: unknown = await cachedRes.json();
                if (
                    isRecord(raw) &&
                    "value" in raw &&
                    typeof raw.expiresAt === "number" &&
                    raw.expiresAt > nowMs
                ) {
                    const value = raw.value as RailwayInfraSnapshot;
                    setBoundedCache(
                        infraMemoryCache,
                        cacheKey,
                        { value, expiresAt: raw.expiresAt },
                        nowMs,
                    );
                    return value;
                }
            }
        } catch {
            // Fall through to live fetch on edge cache read errors.
        }
    }
    return null;
}

function writeInfraCache(
    edgeCache: Cache | null,
    cacheKey: string,
    value: RailwayInfraSnapshot,
    ttlMs: number,
    nowMs: number,
    waitUntil?: (promise: Promise<unknown>) => void,
): void {
    const expiresAt = nowMs + ttlMs;
    setBoundedCache(infraMemoryCache, cacheKey, { value, expiresAt }, nowMs);
    writeEdgeJsonCache(
        edgeCache,
        infraEdgeRequest("snapshot", cacheKey),
        { value, expiresAt },
        Math.max(1, Math.floor(ttlMs / 1000)),
        waitUntil,
    );
}

export function resetRailwayInfraCacheForTest(): void {
    infraMemoryCache.clear();
    ownershipMemoryCache.clear();
}

interface GraphQLResult {
    data?: Record<string, unknown>;
    errors?: Array<{ message: string }>;
}

async function executeRailwayGraphQL(
    token: string,
    query: string,
    variables: Record<string, unknown>,
    fetchImpl: FetchLike,
): Promise<GraphQLResult> {
    const res = await fetchJsonWithTimeout(
        fetchImpl,
        RAILWAY_GRAPHQL_ENDPOINT,
        {
            method: "POST",
            headers: {
                "Content-Type": "application/json",
                Accept: "application/json",
                Authorization: `Bearer ${token}`,
            },
            body: JSON.stringify({ query, variables }),
        },
        RAILWAY_TIMEOUT_MS,
    );
    if (!res.ok) {
        throw new Error(`Railway GraphQL HTTP ${res.status}`);
    }
    if (!isRecord(res.data)) {
        throw new Error("Railway GraphQL returned non-object response");
    }
    const result: GraphQLResult = {};
    if (isRecord(res.data.data)) {
        result.data = res.data.data;
    }
    if (Array.isArray(res.data.errors)) {
        result.errors = res.data.errors
            .filter((item): item is Record<string, unknown> => isRecord(item))
            .map((item) => ({
                message: typeof item.message === "string" ? item.message : "unknown graphql error",
            }));
    }
    return result;
}

function hasAuthGraphQLError(errors?: Array<{ message: string }>): boolean {
    if (!errors || errors.length === 0) {
        return false;
    }
    return errors.some((e) => /\b(?:not authorized|unauthorized|forbidden)\b/i.test(e.message));
}

function formatGraphQLFailure(err: unknown, fallback: string): string {
    if (err instanceof Error) {
        const match = /^Railway GraphQL HTTP (\d+)$/.exec(err.message);
        if (match) {
            return `Railway API returned HTTP ${match[1]}.`;
        }
    }
    return fallback;
}

const RAILWAY_INFRA_CORE_QUERY = `
query RailwayInfraCore($projectId: String!, $environmentId: String!, $serviceId: String!) {
  serviceInstance(serviceId: $serviceId, environmentId: $environmentId) {
    id
    serviceName
    region
    builder
    buildCommand
    dockerfilePath
    rootDirectory
    startCommand
    watchPatterns
    healthcheckPath
    healthcheckTimeout
    drainingSeconds
    overlapSeconds
    sleepApplication
    restartPolicyType
    restartPolicyMaxRetries
    usesConfigAsCode
    railwayConfigFile
    source {
      repo
      image
    }
    domains {
      serviceDomains {
        id
        domain
        targetPort
        syncStatus
      }
      customDomains {
        id
        domain
        targetPort
        syncStatus
      }
    }
    latestDeployment {
      id
      status
      createdAt
      updatedAt
      statusUpdatedAt
      staticUrl
      url
      meta
      instances {
        id
        region
        status
      }
      creator {
        name
      }
    }
  }
  deployments(first: 20, input: { projectId: $projectId, environmentId: $environmentId, serviceId: $serviceId }) {
    edges {
      node {
        id
        status
        createdAt
        updatedAt
        staticUrl
        meta
        instances {
          id
          region
          status
        }
        creator {
          name
        }
      }
    }
  }
}`;

const RAILWAY_INFRA_VOLUME_QUERY = `
query RailwayInfraVolume($volumeId: String!) {
  volumeInstance(id: $volumeId) {
    id
    mountPath
    region
    state
    currentSizeMB
    sizeMB
    volume {
      name
    }
  }
}`;

const RAILWAY_INFRA_VARIABLES_QUERY = `
query RailwayInfraVariables($projectId: String!, $environmentId: String!, $serviceId: String!) {
  variables(projectId: $projectId, environmentId: $environmentId, serviceId: $serviceId, unrendered: true)
}`;

const RAILWAY_DEPLOYMENT_OWNER_QUERY = `
query RailwayDeploymentOwner($id: String!) {
  deployment(id: $id) {
    id
    projectId
    environmentId
    serviceId
  }
}`;

const RAILWAY_DEPLOYMENT_LOGS_QUERY = `
query RailwayDeploymentLogs($deploymentId: String!, $limit: Int, $filter: String, $startDate: DateTime, $endDate: DateTime) {
  deploymentLogs(deploymentId: $deploymentId, limit: $limit, filter: $filter, startDate: $startDate, endDate: $endDate) {
    timestamp
    message
    severity
    attributes {
      key
      value
    }
  }
}`;

const RAILWAY_BUILD_LOGS_QUERY = `
query RailwayBuildLogs($deploymentId: String!, $limit: Int, $filter: String, $startDate: DateTime, $endDate: DateTime) {
  buildLogs(deploymentId: $deploymentId, limit: $limit, filter: $filter, startDate: $startDate, endDate: $endDate) {
    timestamp
    message
    severity
    attributes {
      key
      value
    }
  }
}`;

const RAILWAY_HTTP_LOGS_QUERY = `
query RailwayHttpLogs($deploymentId: String!, $limit: Int, $filter: String, $beforeDate: String, $afterDate: String) {
  httpLogs(deploymentId: $deploymentId, limit: $limit, filter: $filter, beforeDate: $beforeDate, afterDate: $afterDate) {
    timestamp
    requestId
    method
    path
    host
    httpStatus
    totalDuration
    upstreamRqDuration
    txBytes
    rxBytes
    edgeRegion
    srcIp
    clientUa
    upstreamErrors
    responseDetails
  }
}`;

const RAILWAY_SUB_DEPLOYMENT_LOGS = `
subscription SubDeploymentLogs($deploymentId: String!, $filter: String, $limit: Int) {
  deploymentLogs(deploymentId: $deploymentId, filter: $filter, limit: $limit) {
    timestamp
    message
    severity
    attributes {
      key
      value
    }
  }
}`;

const RAILWAY_SUB_BUILD_LOGS = `
subscription SubBuildLogs($deploymentId: String!, $filter: String, $limit: Int) {
  buildLogs(deploymentId: $deploymentId, filter: $filter, limit: $limit) {
    timestamp
    message
    severity
    attributes {
      key
      value
    }
  }
}`;

const RAILWAY_SUB_HTTP_LOGS = `
subscription SubHttpLogs($deploymentId: String!, $filter: String, $afterDate: String, $beforeLimit: Int) {
  httpLogs(deploymentId: $deploymentId, filter: $filter, afterDate: $afterDate, beforeLimit: $beforeLimit) {
    timestamp
    requestId
    method
    path
    host
    httpStatus
    totalDuration
    upstreamRqDuration
    txBytes
    rxBytes
    edgeRegion
    srcIp
    clientUa
    upstreamErrors
    responseDetails
  }
}`;

function readOptString(val: unknown): string | null {
    if (typeof val !== "string") {
        return null;
    }
    const trimmed = val.trim();
    return trimmed.length > 0 ? trimmed : null;
}

function readSanitizedOptString(val: unknown, maxChars: number): string | null {
    const raw = readOptString(val);
    if (!raw) {
        return null;
    }
    const cleaned = redactLogText(stripAnsiAndControl(raw)).trim();
    if (!cleaned) {
        return null;
    }
    return cleaned.length <= maxChars ? cleaned : `${cleaned.slice(0, maxChars - 1)}…`;
}

function readOptNumber(val: unknown): number | null {
    return typeof val === "number" && Number.isFinite(val) ? val : null;
}

function readOptBoolean(val: unknown): boolean | null {
    return typeof val === "boolean" ? val : null;
}

function parseDeploymentInstances(raw: unknown): RailwayDeploymentInstanceInfo[] {
    if (!Array.isArray(raw)) {
        return [];
    }
    const out: RailwayDeploymentInstanceInfo[] = [];
    for (const item of raw) {
        if (!isRecord(item) || typeof item.id !== "string") {
            continue;
        }
        out.push({
            id: item.id,
            region: readOptString(item.region),
            status: readOptString(item.status) ?? "UNKNOWN",
        });
    }
    return out;
}

interface ParsedDeploymentMeta {
    commitHash: string | null;
    commitMessage: string | null;
    commitAuthor: string | null;
    branch: string | null;
    repo: string | null;
    reason: string | null;
    configuredReplicas: number | null;
    configuredRegions: string[];
}

/**
 * Strictly allowlists safe commit & deploy-topology scalars from Railway's opaque
 * `DeploymentMeta` JSON object, discarding all other fields so arbitrary build metadata
 * never enters caches or responses.
 */
function parseDeploymentMeta(raw: unknown): ParsedDeploymentMeta {
    if (!isRecord(raw)) {
        return {
            commitHash: null,
            commitMessage: null,
            commitAuthor: null,
            branch: null,
            repo: null,
            reason: null,
            configuredReplicas: null,
            configuredRegions: [],
        };
    }

    const commitMessageRaw = readSanitizedOptString(raw.commitMessage, 240);
    const firstLineMessage = commitMessageRaw
        ? (commitMessageRaw.split("\n")[0]?.trim() ?? commitMessageRaw)
        : null;

    let configuredReplicas: number | null = null;
    const configuredRegions: string[] = [];

    const serviceManifest = isRecord(raw.serviceManifest) ? raw.serviceManifest : null;
    const deploySpec =
        serviceManifest && isRecord(serviceManifest.deploy) ? serviceManifest.deploy : null;
    if (deploySpec) {
        const multiRegion = isRecord(deploySpec.multiRegionConfig)
            ? deploySpec.multiRegionConfig
            : null;
        if (multiRegion) {
            let total = 0;
            for (const [regionKey, regionCfg] of Object.entries(multiRegion)) {
                const cleanRegion = readOptString(regionKey);
                if (cleanRegion) {
                    configuredRegions.push(cleanRegion);
                }
                if (isRecord(regionCfg)) {
                    const count = readOptNumber(regionCfg.numReplicas);
                    if (count !== null && count >= 0) {
                        total += count;
                    }
                }
            }
            if (configuredRegions.length > 0) {
                configuredReplicas = total > 0 ? total : configuredRegions.length;
            }
        }
        if (configuredReplicas === null) {
            const directReplicas = readOptNumber(deploySpec.numReplicas);
            if (directReplicas !== null && directReplicas >= 0) {
                configuredReplicas = directReplicas;
            }
        }
    }

    return {
        commitHash: readOptString(raw.commitHash),
        commitMessage: firstLineMessage,
        commitAuthor: readSanitizedOptString(raw.commitAuthor, 96),
        branch: readSanitizedOptString(raw.branch, 96),
        repo: readOptString(raw.repo),
        reason: readSanitizedOptString(raw.reason, 96),
        configuredReplicas,
        configuredRegions,
    };
}

function parseDeploymentNode(
    raw: unknown,
    fallbackRepo: string | null,
): RailwayDeploymentDetail | null {
    if (!isRecord(raw) || typeof raw.id !== "string" || typeof raw.status !== "string") {
        return null;
    }
    const meta = parseDeploymentMeta(raw.meta);
    const repo = meta.repo ?? fallbackRepo;
    const creatorObj = isRecord(raw.creator) ? raw.creator : null;

    return {
        id: raw.id,
        status: raw.status,
        created_at: readOptString(raw.createdAt) ?? "",
        updated_at: readOptString(raw.updatedAt),
        static_url: readOptString(raw.staticUrl) ?? readOptString(raw.url),
        commit_hash: meta.commitHash,
        commit_message: meta.commitMessage,
        commit_author: meta.commitAuthor,
        branch: meta.branch,
        repo,
        commit_url: buildSafeCommitUrl(repo, meta.commitHash),
        reason: meta.reason,
        creator_name: creatorObj ? readSanitizedOptString(creatorObj.name, 96) : null,
        instances: parseDeploymentInstances(raw.instances),
    };
}

function parseDomains(raw: unknown): RailwayDomainEntry[] {
    if (!isRecord(raw)) {
        return [];
    }
    const out: RailwayDomainEntry[] = [];
    const appendList = (list: unknown, custom: boolean): void => {
        if (!Array.isArray(list)) {
            return;
        }
        for (const item of list) {
            if (!isRecord(item) || typeof item.id !== "string") {
                continue;
            }
            const domain = readOptString(item.domain);
            if (!domain) {
                continue;
            }
            out.push({
                id: item.id,
                domain,
                target_port: readOptNumber(item.targetPort),
                sync_status: readOptString(item.syncStatus),
                custom,
            });
        }
    };
    appendList(raw.customDomains, true);
    appendList(raw.serviceDomains, false);
    return out;
}

function parseServiceInstance(raw: unknown): {
    service: RailwayServiceConfig | null;
    latestDeployment: RailwayDeploymentDetail | null;
    sourceRepo: string | null;
} {
    if (!isRecord(raw) || typeof raw.id !== "string") {
        return { service: null, latestDeployment: null, sourceRepo: null };
    }
    const source = isRecord(raw.source) ? raw.source : null;
    const sourceRepo = source ? readOptString(source.repo) : null;
    const sourceImage = source ? readOptString(source.image) : null;
    const latestMeta = isRecord(raw.latestDeployment)
        ? parseDeploymentMeta(raw.latestDeployment.meta)
        : null;
    const latestDeployment = parseDeploymentNode(raw.latestDeployment, sourceRepo);
    const watchPatterns = Array.isArray(raw.watchPatterns)
        ? raw.watchPatterns.filter((p): p is string => typeof p === "string" && p.trim().length > 0)
        : [];

    const service: RailwayServiceConfig = {
        id: raw.id,
        service_name: readOptString(raw.serviceName) ?? "voicett",
        region: readOptString(raw.region) ?? latestMeta?.configuredRegions[0] ?? null,
        builder: readOptString(raw.builder),
        dockerfile_path: readOptString(raw.dockerfilePath),
        build_command: readOptString(raw.buildCommand),
        start_command: readOptString(raw.startCommand),
        root_directory: readOptString(raw.rootDirectory),
        watch_patterns: watchPatterns,
        healthcheck_path: readOptString(raw.healthcheckPath),
        healthcheck_timeout: readOptNumber(raw.healthcheckTimeout),
        draining_seconds: readOptNumber(raw.drainingSeconds),
        overlap_seconds: readOptNumber(raw.overlapSeconds),
        sleep_application: readOptBoolean(raw.sleepApplication),
        restart_policy_type: readOptString(raw.restartPolicyType),
        restart_policy_max_retries: readOptNumber(raw.restartPolicyMaxRetries),
        uses_config_as_code: raw.usesConfigAsCode === true,
        railway_config_file: readOptString(raw.railwayConfigFile),
        source_repo: sourceRepo,
        source_image: sourceImage,
        configured_replicas: latestMeta?.configuredReplicas ?? null,
        configured_regions: latestMeta?.configuredRegions ?? [],
        running_instances: latestDeployment?.instances ?? [],
        domains: parseDomains(raw.domains),
    };

    return { service, latestDeployment, sourceRepo };
}

function parseVolumeDetail(raw: unknown): RailwayVolumeDetail | null {
    if (!isRecord(raw) || typeof raw.id !== "string") {
        return null;
    }
    const currentSize = readOptNumber(raw.currentSizeMB) ?? 0;
    const size = readOptNumber(raw.sizeMB) ?? 0;
    const usageRatio = size > 0 ? Math.round((currentSize / size) * 1000) / 1000 : 0;
    const volumeObj = isRecord(raw.volume) ? raw.volume : null;

    return {
        id: raw.id,
        name: volumeObj ? readOptString(volumeObj.name) : null,
        mount_path: readOptString(raw.mountPath),
        region: readOptString(raw.region),
        state: readOptString(raw.state),
        current_size_mb: Math.round(currentSize * 10) / 10,
        size_mb: Math.round(size * 10) / 10,
        usage_ratio: usageRatio,
    };
}

/**
 * Extracts ONLY sorted environment variable key names from Railway's `variables` map.
 * Values are immediately discarded and never retained in memory, caches, or responses.
 */
function parseEnvKeyNamesOnly(raw: unknown): string[] | null {
    if (!isRecord(raw)) {
        return null;
    }
    const keys: string[] = [];
    for (const key of Object.keys(raw)) {
        const clean = key.trim();
        if (clean.length > 0) {
            keys.push(clean);
        }
    }
    keys.sort((a, b) => a.localeCompare(b));
    return keys;
}

function buildRailwayDashboardUrl(
    projectId: string | null,
    serviceId: string | null,
    environmentId: string | null,
): string | null {
    if (!projectId) {
        return null;
    }
    if (serviceId) {
        const envSuffix = environmentId ? `?id=${encodeURIComponent(environmentId)}` : "";
        return `https://railway.com/project/${encodeURIComponent(projectId)}/service/${encodeURIComponent(serviceId)}${envSuffix}`;
    }
    return `https://railway.com/project/${encodeURIComponent(projectId)}`;
}

export async function fetchRailwayInfraSnapshot(
    env: EnvRecord,
    options?: {
        refresh?: boolean;
        nowMs?: number;
        fetchImpl?: FetchLike;
        waitUntil?: (promise: Promise<unknown>) => void;
    },
): Promise<RailwayInfraSnapshot> {
    const nowMs = options?.nowMs ?? Date.now();
    const fetchedAt = new Date(nowMs).toISOString();

    const token = readEnvString(env, "RAILWAY_API_TOKEN");
    const projectId = readEnvString(env, "RAILWAY_PROJECT_ID") ?? null;
    const environmentId = readEnvString(env, "RAILWAY_ENVIRONMENT_ID") ?? null;
    const serviceId = readEnvString(env, "RAILWAY_SERVICE_ID") ?? null;
    const volumeId = readEnvString(env, "RAILWAY_VOLUME_ID") ?? null;
    const dashboardUrl = buildRailwayDashboardUrl(projectId, serviceId, environmentId);

    if (!token || !projectId || !environmentId || !serviceId) {
        return {
            configured: false,
            available: false,
            fetched_at: fetchedAt,
            cached: false,
            error: "Set RAILWAY_API_TOKEN, RAILWAY_PROJECT_ID, RAILWAY_ENVIRONMENT_ID, and RAILWAY_SERVICE_ID to inspect Core infrastructure.",
            project_id: projectId,
            environment_id: environmentId,
            service_id: serviceId,
            dashboard_url: dashboardUrl,
            service: null,
            volume: null,
            latest_deployment: null,
            deployments: [],
            env_keys: {
                available: false,
                total_count: 0,
                keys: [],
            },
        };
    }

    const cacheKey = `${projectId}:${environmentId}:${serviceId}:${volumeId ?? ""}`;
    const edgeCache = options?.fetchImpl ? null : getEdgeCache();

    if (!options?.refresh) {
        const cached = await readInfraCache(edgeCache, cacheKey, nowMs);
        if (cached) {
            return { ...cached, cached: true };
        }
    }

    const fetchImpl = options?.fetchImpl ?? fetch;

    const coreErrors: string[] = [];
    let volumeError: string | undefined;
    let envError: string | undefined;

    // Run Core, Volume, and Variables in separate parallel GraphQL POSTs so a Non-Null
    // permission error on `variables` or `volumeInstance` never nulls out `serviceInstance`.
    const [coreRes, volumeRes, varsRes] = await Promise.all([
        executeRailwayGraphQL(
            token,
            RAILWAY_INFRA_CORE_QUERY,
            { projectId, environmentId, serviceId },
            fetchImpl,
        ).catch((err: unknown) => {
            console.warn("[railway-infra] core GraphQL failed", err);
            coreErrors.push(formatGraphQLFailure(err, "Railway service query failed."));
            return null;
        }),
        volumeId
            ? executeRailwayGraphQL(
                  token,
                  RAILWAY_INFRA_VOLUME_QUERY,
                  { volumeId },
                  fetchImpl,
              ).catch((err: unknown) => {
                  console.warn("[railway-infra] volume GraphQL failed", err);
                  volumeError = formatGraphQLFailure(err, "Volume status unavailable.");
                  return null;
              })
            : Promise.resolve(null),
        executeRailwayGraphQL(
            token,
            RAILWAY_INFRA_VARIABLES_QUERY,
            { projectId, environmentId, serviceId },
            fetchImpl,
        ).catch((err: unknown) => {
            console.warn("[railway-infra] variables GraphQL failed", err);
            envError = formatGraphQLFailure(
                err,
                "Environment variable keys unavailable with current token.",
            );
            return null;
        }),
    ]);

    if (coreRes?.errors && coreRes.errors.length > 0) {
        console.warn("[railway-infra] core GraphQL errors", coreRes.errors);
        coreErrors.push(
            hasAuthGraphQLError(coreRes.errors)
                ? "Not Authorized"
                : "Railway service API returned an error.",
        );
    }
    if (volumeRes?.errors && volumeRes.errors.length > 0) {
        volumeError = hasAuthGraphQLError(volumeRes.errors)
            ? "Volume metadata not authorized."
            : "Volume status unavailable.";
    }
    if (varsRes?.errors && varsRes.errors.length > 0) {
        envError = hasAuthGraphQLError(varsRes.errors)
            ? "Environment variable keys require higher token scope."
            : "Environment variable keys unavailable.";
    }

    const {
        service,
        latestDeployment: serviceLatest,
        sourceRepo,
    } = parseServiceInstance(coreRes?.data?.serviceInstance);

    const seenDeployIds = new Set<string>();
    const deployments: RailwayDeploymentDetail[] = [];
    const deploymentsConn = coreRes?.data?.deployments;
    if (isRecord(deploymentsConn) && Array.isArray(deploymentsConn.edges)) {
        for (const edge of deploymentsConn.edges) {
            if (!isRecord(edge)) {
                continue;
            }
            const parsed = parseDeploymentNode(edge.node, sourceRepo);
            if (parsed && !seenDeployIds.has(parsed.id)) {
                seenDeployIds.add(parsed.id);
                deployments.push(parsed);
            }
        }
    }

    if (serviceLatest && !seenDeployIds.has(serviceLatest.id)) {
        seenDeployIds.add(serviceLatest.id);
        deployments.unshift(serviceLatest);
    }

    const latestDeployment = serviceLatest ?? deployments[0] ?? null;
    if (service && latestDeployment && service.running_instances.length === 0) {
        service.running_instances = latestDeployment.instances;
    }

    const volume = parseVolumeDetail(volumeRes?.data?.volumeInstance);
    const parsedKeys = parseEnvKeyNamesOnly(varsRes?.data?.variables);
    const envKeys: RailwayEnvKeysSnapshot = parsedKeys
        ? {
              available: true,
              total_count: parsedKeys.length,
              keys: parsedKeys,
          }
        : {
              available: false,
              ...(envError ? { error: envError } : {}),
              total_count: 0,
              keys: [],
          };

    const available = Boolean(service || deployments.length > 0 || volume);
    const snapshot: RailwayInfraSnapshot = {
        configured: true,
        available,
        fetched_at: fetchedAt,
        cached: false,
        ...(coreErrors.length > 0 ? { error: coreErrors[0] } : {}),
        project_id: projectId,
        environment_id: environmentId,
        service_id: serviceId,
        dashboard_url: dashboardUrl,
        service,
        volume,
        ...(volumeError ? { volume_error: volumeError } : {}),
        latest_deployment: latestDeployment,
        deployments,
        env_keys: envKeys,
    };

    // Seed ownership cache for all listed deployments in this project/environment/service.
    for (const dep of deployments) {
        setBoundedCache(
            ownershipMemoryCache,
            `${projectId}:${environmentId}:${serviceId}:${dep.id}`,
            { value: true, expiresAt: nowMs + RAILWAY_INFRA_CACHE_TTL_MS },
            nowMs,
        );
    }
    if (latestDeployment) {
        setBoundedCache(
            ownershipMemoryCache,
            `${projectId}:${environmentId}:${serviceId}:${latestDeployment.id}`,
            { value: true, expiresAt: nowMs + RAILWAY_INFRA_CACHE_TTL_MS },
            nowMs,
        );
    }

    if (available) {
        const ttlMs = snapshot.error
            ? RAILWAY_INFRA_DEGRADED_CACHE_TTL_MS
            : RAILWAY_INFRA_CACHE_TTL_MS;
        writeInfraCache(edgeCache, cacheKey, snapshot, ttlMs, nowMs, options?.waitUntil);
    }

    return snapshot;
}

export function normalizeInfraLogType(raw: string | null | undefined): InfraLogType {
    switch ((raw ?? "").trim().toLowerCase()) {
        case "build":
            return "build";
        case "http":
            return "http";
        default:
            return "runtime";
    }
}

export function validateDeploymentId(raw: string | null | undefined): string | null {
    const trimmed = raw?.trim() ?? "";
    return DEPLOYMENT_ID_RE.test(trimmed) ? trimmed : null;
}

export function normalizeLogLimit(raw: string | null | undefined): number {
    if (!raw) {
        return DEFAULT_LOG_LIMIT;
    }
    const parsed = Number.parseInt(raw.trim(), 10);
    if (!Number.isFinite(parsed) || parsed <= 0) {
        return DEFAULT_LOG_LIMIT;
    }
    return Math.min(MAX_LOG_LIMIT, Math.max(1, parsed));
}

export function normalizeLogFilter(raw: string | null | undefined): string {
    if (!raw) {
        return "";
    }
    const cleaned = stripAnsiAndControl(raw).trim();
    return cleaned.length > MAX_FILTER_CHARS ? cleaned.slice(0, MAX_FILTER_CHARS) : cleaned;
}

export function normalizeOptionalIsoDate(raw: string | null | undefined): string | undefined {
    const trimmed = raw?.trim() ?? "";
    if (!trimmed) {
        return undefined;
    }
    const ts = Date.parse(trimmed);
    if (!Number.isFinite(ts)) {
        return undefined;
    }
    return new Date(ts).toISOString();
}

/**
 * Verifies that `deploymentId` belongs to the configured Railway project, environment,
 * and service before exposing runtime/build/HTTP logs (prevents cross-project/env IDOR).
 */
export async function verifyRailwayDeploymentOwnership(
    env: EnvRecord,
    deploymentId: string,
    options?: { nowMs?: number; fetchImpl?: FetchLike },
): Promise<{ ok: boolean; reason?: "unconfigured" | "forbidden" | "error" }> {
    const nowMs = options?.nowMs ?? Date.now();
    const token = readEnvString(env, "RAILWAY_API_TOKEN");
    const projectId = readEnvString(env, "RAILWAY_PROJECT_ID");
    const environmentId = readEnvString(env, "RAILWAY_ENVIRONMENT_ID") ?? "";
    const serviceId = readEnvString(env, "RAILWAY_SERVICE_ID");
    if (!token || !projectId || !serviceId) {
        return { ok: false, reason: "unconfigured" };
    }

    const ownerKey = `${projectId}:${environmentId}:${serviceId}:${deploymentId}`;
    const hit = ownershipMemoryCache.get(ownerKey);
    if (hit && hit.expiresAt > nowMs) {
        return hit.value ? { ok: true } : { ok: false, reason: "forbidden" };
    }

    // Check warm infra snapshot cache before issuing an upstream GraphQL lookup.
    const volumeId = readEnvString(env, "RAILWAY_VOLUME_ID") ?? "";
    const snapHit = infraMemoryCache.get(`${projectId}:${environmentId}:${serviceId}:${volumeId}`);
    if (snapHit && snapHit.expiresAt > nowMs) {
        const listed =
            snapHit.value.latest_deployment?.id === deploymentId ||
            snapHit.value.deployments.some((d) => d.id === deploymentId);
        if (listed) {
            setBoundedCache(
                ownershipMemoryCache,
                ownerKey,
                { value: true, expiresAt: nowMs + RAILWAY_INFRA_CACHE_TTL_MS },
                nowMs,
            );
            return { ok: true };
        }
    }

    const fetchImpl = options?.fetchImpl ?? fetch;
    try {
        const res = await executeRailwayGraphQL(
            token,
            RAILWAY_DEPLOYMENT_OWNER_QUERY,
            { id: deploymentId },
            fetchImpl,
        );
        const dep = res.data?.deployment;
        if (!isRecord(dep)) {
            if (res.errors && res.errors.length > 0) {
                const isNotFound = res.errors.some((e) => /\bnot\s+found\b/i.test(e.message));
                if (!isNotFound) {
                    return { ok: false, reason: "error" };
                }
            }
            return { ok: false, reason: "forbidden" };
        }
        const envMatches = !environmentId || dep.environmentId === environmentId;
        const belongs = dep.projectId === projectId && dep.serviceId === serviceId && envMatches;
        setBoundedCache(
            ownershipMemoryCache,
            ownerKey,
            {
                value: belongs,
                expiresAt: nowMs + (belongs ? RAILWAY_INFRA_CACHE_TTL_MS : 30_000),
            },
            nowMs,
        );
        return belongs ? { ok: true } : { ok: false, reason: "forbidden" };
    } catch (err) {
        console.warn("[railway-infra] deployment ownership check failed", err);
        return { ok: false, reason: "error" };
    }
}

export async function fetchRailwayLogsSnapshot(
    env: EnvRecord,
    params: {
        deploymentId: string;
        type: InfraLogType;
        limit?: number;
        filter?: string;
        startDate?: string;
        endDate?: string;
        beforeDate?: string;
        afterDate?: string;
        nowMs?: number;
        fetchImpl?: FetchLike;
    },
): Promise<InfraLogsResponse> {
    const nowMs = params.nowMs ?? Date.now();
    const fetchedAt = new Date(nowMs).toISOString();
    const token = readEnvString(env, "RAILWAY_API_TOKEN");
    const filter = normalizeLogFilter(params.filter);
    const limit = Math.min(MAX_LOG_LIMIT, Math.max(1, params.limit ?? DEFAULT_LOG_LIMIT));

    if (!token) {
        return {
            deployment_id: params.deploymentId,
            type: params.type,
            fetched_at: fetchedAt,
            filter,
            entries: [],
            http_entries: [],
            cursor: null,
            error: "RAILWAY_API_TOKEN is not configured.",
        };
    }

    const fetchImpl = params.fetchImpl ?? fetch;
    const query =
        params.type === "build"
            ? RAILWAY_BUILD_LOGS_QUERY
            : params.type === "http"
              ? RAILWAY_HTTP_LOGS_QUERY
              : RAILWAY_DEPLOYMENT_LOGS_QUERY;

    const variables: Record<string, unknown> = {
        deploymentId: params.deploymentId,
        limit,
    };
    if (filter) {
        variables.filter = filter;
    }
    if (params.type === "http") {
        if (params.beforeDate) {
            variables.beforeDate = params.beforeDate;
        }
        if (params.afterDate) {
            variables.afterDate = params.afterDate;
        }
    } else {
        if (params.startDate) {
            variables.startDate = params.startDate;
        }
        if (params.endDate) {
            variables.endDate = params.endDate;
        }
    }

    let gqlRes: GraphQLResult;
    try {
        gqlRes = await executeRailwayGraphQL(token, query, variables, fetchImpl);
    } catch (err) {
        console.warn("[railway-infra] logs query failed", err);
        return {
            deployment_id: params.deploymentId,
            type: params.type,
            fetched_at: fetchedAt,
            filter,
            entries: [],
            http_entries: [],
            cursor: null,
            error: formatGraphQLFailure(err, "Failed to load Railway logs."),
        };
    }

    const errorMessage =
        gqlRes.errors && gqlRes.errors.length > 0
            ? hasAuthGraphQLError(gqlRes.errors)
                ? "Not Authorized to read these logs."
                : "Railway logs API returned an error."
            : undefined;

    if (params.type === "http") {
        const rawList = Array.isArray(gqlRes.data?.httpLogs) ? gqlRes.data.httpLogs : [];
        const parsed: InfraHttpLogEntry[] = [];
        for (const item of rawList) {
            if (!isRecord(item)) {
                continue;
            }
            const normalized = normalizeHttpLog(item);
            if (normalized) {
                parsed.push(normalized);
            }
        }
        const sorted = dedupAndSortLogs([], parsed, MAX_LOG_LIMIT);
        const cursor = sorted.at(-1)?.timestamp ?? null;
        return {
            deployment_id: params.deploymentId,
            type: params.type,
            fetched_at: fetchedAt,
            filter,
            entries: [],
            http_entries: sorted,
            cursor,
            ...(errorMessage ? { error: errorMessage } : {}),
        };
    }

    const fieldName = params.type === "build" ? "buildLogs" : "deploymentLogs";
    const rawList = Array.isArray(gqlRes.data?.[fieldName]) ? gqlRes.data[fieldName] : [];
    const parsed: InfraLogEntry[] = [];
    for (const item of rawList) {
        if (!isRecord(item)) {
            continue;
        }
        const entry = params.type === "build" ? parseBuildLogLine(item) : parseRuntimeLogLine(item);
        if (entry) {
            parsed.push(entry);
        }
    }
    const sorted = dedupAndSortLogs([], parsed, MAX_LOG_LIMIT);
    const cursor = sorted.at(-1)?.timestamp ?? null;

    return {
        deployment_id: params.deploymentId,
        type: params.type,
        fetched_at: fetchedAt,
        filter,
        entries: sorted,
        http_entries: [],
        cursor,
        ...(errorMessage ? { error: errorMessage } : {}),
    };
}

export interface RailwayWebSocketLike {
    send(data: string): void;
    close(code?: number, reason?: string): void;
    addEventListener(type: "message", listener: (ev: { data: unknown }) => void): void;
    addEventListener(
        type: "close",
        listener: (ev: { code?: number; reason?: string }) => void,
    ): void;
    addEventListener(type: "error", listener: () => void): void;
    addEventListener(type: "open", listener: () => void): void;
    removeEventListener(type: "message", listener: (ev: { data: unknown }) => void): void;
    removeEventListener(
        type: "close",
        listener: (ev: { code?: number; reason?: string }) => void,
    ): void;
    removeEventListener(type: "error", listener: () => void): void;
    removeEventListener(type: "open", listener: () => void): void;
}

export type RailwayWsConnector = (
    token: string,
    timeoutMs: number,
    signal?: AbortSignal,
) => Promise<RailwayWebSocketLike>;

async function defaultOpenRailwayWebSocket(
    token: string,
    timeoutMs: number,
    requestSignal?: AbortSignal,
): Promise<RailwayWebSocketLike> {
    if (requestSignal?.aborted) {
        throw new Error("Client aborted before WebSocket connect.");
    }
    const isWorkerd = (globalThis as { WebSocketPair?: unknown }).WebSocketPair !== undefined;
    if (isWorkerd) {
        const controller = new AbortController();
        const timer = setTimeout(() => controller.abort(), timeoutMs);
        const onCallerAbort = (): void => controller.abort();
        requestSignal?.addEventListener("abort", onCallerAbort, { once: true });
        try {
            const res = await fetch(RAILWAY_GRAPHQL_ENDPOINT, {
                headers: {
                    Upgrade: "websocket",
                    "Sec-WebSocket-Protocol": "graphql-transport-ws",
                    Authorization: `Bearer ${token}`,
                },
                signal: controller.signal,
            });
            const ws = (
                res as unknown as {
                    webSocket?: (RailwayWebSocketLike & { accept: () => void }) | null;
                }
            ).webSocket;
            if (!ws) {
                await cancelResponseBody(res);
                throw new Error(`Railway WebSocket upgrade failed (HTTP ${res.status})`);
            }
            ws.accept();
            return ws;
        } finally {
            clearTimeout(timer);
            requestSignal?.removeEventListener("abort", onCallerAbort);
        }
    }

    if (typeof WebSocket === "undefined") {
        throw new Error("WebSocket client is unavailable in this runtime.");
    }

    const ws = new WebSocket(RAILWAY_WS_ENDPOINT, [
        "graphql-transport-ws",
    ]) as unknown as RailwayWebSocketLike;
    await new Promise<void>((resolve, reject) => {
        const timer = setTimeout(() => {
            cleanup();
            try {
                ws.close(1000, "connect timeout");
            } catch {
                // Ignore close errors.
            }
            reject(new Error("Railway WebSocket open timed out."));
        }, timeoutMs);

        const onOpen = (): void => {
            cleanup();
            resolve();
        };
        const onError = (): void => {
            cleanup();
            reject(new Error("Railway WebSocket failed to connect."));
        };
        const onClose = (): void => {
            cleanup();
            reject(new Error("Railway WebSocket closed before open."));
        };
        const onAbort = (): void => {
            cleanup();
            try {
                ws.close(1000, "client aborted");
            } catch {
                // Ignore close errors.
            }
            reject(new Error("Client aborted during WebSocket open."));
        };
        const cleanup = (): void => {
            clearTimeout(timer);
            ws.removeEventListener("open", onOpen);
            ws.removeEventListener("error", onError);
            ws.removeEventListener("close", onClose);
            requestSignal?.removeEventListener("abort", onAbort);
        };

        ws.addEventListener("open", onOpen);
        ws.addEventListener("error", onError);
        ws.addEventListener("close", onClose);
        if (requestSignal?.aborted) {
            onAbort();
            return;
        }
        requestSignal?.addEventListener("abort", onAbort, { once: true });
    });

    return ws;
}

function decodeWsMessageData(data: unknown): string | null {
    if (typeof data === "string") {
        return data;
    }
    if (data instanceof ArrayBuffer) {
        return WS_TEXT_DECODER.decode(data);
    }
    if (ArrayBuffer.isView(data)) {
        return WS_TEXT_DECODER.decode(data);
    }
    return null;
}

function formatSseFrame(eventName: string, payload: unknown): Uint8Array {
    return SSE_TEXT_ENCODER.encode(`event: ${eventName}\ndata: ${JSON.stringify(payload)}\n\n`);
}

function createStreamErrorResponse(message: string): Response {
    const body: InfraLogSseErrorPayload = {
        message,
        fallback: "poll",
    };
    return new Response(JSON.stringify({ error: "stream_unavailable", ...body }), {
        status: 502,
        headers: {
            "Content-Type": "application/json; charset=utf-8",
            "Cache-Control": "private, no-store",
        },
    });
}

/**
 * Opens an authenticated `graphql-transport-ws` subscription to Railway BEFORE returning an
 * SSE `Response`. If the handshake or `connection_ack` fails, returns HTTP 502 JSON with
 * `fallback: "poll"` so the client immediately falls back to HTTP short-polling.
 */
export async function createRailwayLogSseResponse(
    env: EnvRecord,
    params: {
        deploymentId: string;
        type: InfraLogType;
        filter?: string;
        since?: string;
        requestSignal?: AbortSignal;
        connectWebSocket?: RailwayWsConnector;
        ackTimeoutMs?: number;
        heartbeatMs?: number;
        wsPingIntervalMs?: number;
        wsPongTimeoutMs?: number;
        maxLifetimeMs?: number;
        maxEvents?: number;
    },
): Promise<Response> {
    const token = readEnvString(env, "RAILWAY_API_TOKEN");
    if (!token) {
        return createStreamErrorResponse("RAILWAY_API_TOKEN is not configured.");
    }

    const filter = normalizeLogFilter(params.filter);
    const since = normalizeOptionalIsoDate(params.since);
    const sinceMs = since ? Date.parse(since) : Number.NaN;
    const ackTimeoutMs = params.ackTimeoutMs ?? STREAM_WS_ACK_TIMEOUT_MS;
    const heartbeatMs = params.heartbeatMs ?? STREAM_SSE_HEARTBEAT_MS;
    const wsPingIntervalMs = params.wsPingIntervalMs ?? STREAM_WS_PING_INTERVAL_MS;
    const wsPongTimeoutMs = params.wsPongTimeoutMs ?? STREAM_WS_PONG_TIMEOUT_MS;
    const maxLifetimeMs = params.maxLifetimeMs ?? STREAM_MAX_LIFETIME_MS;
    const maxEvents = params.maxEvents ?? STREAM_MAX_EVENTS;
    const connector = params.connectWebSocket ?? defaultOpenRailwayWebSocket;

    if (params.requestSignal?.aborted) {
        return new Response(null, { status: 499 });
    }

    let ws: RailwayWebSocketLike;
    try {
        ws = await connector(token, ackTimeoutMs, params.requestSignal);
    } catch (err) {
        console.warn("[railway-infra] WebSocket connect failed", err);
        return createStreamErrorResponse("Live stream connection failed. Switched to polling.");
    }

    // Complete graphql-transport-ws connection_init -> connection_ack handshake before
    // committing to a 200 text/event-stream response.
    const ackOk = await new Promise<boolean>((resolve) => {
        let settled = false;
        const finish = (ok: boolean): void => {
            if (settled) {
                return;
            }
            settled = true;
            clearTimeout(timer);
            ws.removeEventListener("message", onMessage);
            ws.removeEventListener("error", onFail);
            ws.removeEventListener("close", onFail);
            params.requestSignal?.removeEventListener("abort", onFail);
            resolve(ok);
        };
        const timer = setTimeout(() => finish(false), ackTimeoutMs);
        const onFail = (): void => finish(false);
        const onMessage = (ev: { data: unknown }): void => {
            const text = decodeWsMessageData(ev.data);
            if (!text) {
                return;
            }
            let frame: unknown;
            try {
                frame = JSON.parse(text);
            } catch {
                return;
            }
            if (!isRecord(frame) || typeof frame.type !== "string") {
                return;
            }
            if (frame.type === "connection_ack") {
                finish(true);
            } else if (frame.type === "ping") {
                try {
                    ws.send(JSON.stringify({ type: "pong" }));
                } catch {
                    finish(false);
                }
            } else if (frame.type === "error" || frame.type === "connection_error") {
                finish(false);
            }
        };

        ws.addEventListener("message", onMessage);
        ws.addEventListener("error", onFail);
        ws.addEventListener("close", onFail);
        if (params.requestSignal?.aborted) {
            finish(false);
            return;
        }
        params.requestSignal?.addEventListener("abort", onFail, { once: true });

        try {
            ws.send(
                JSON.stringify({
                    type: "connection_init",
                    payload: {
                        headers: { Authorization: `Bearer ${token}` },
                        Authorization: `Bearer ${token}`,
                    },
                }),
            );
        } catch {
            finish(false);
        }
    });

    if (!ackOk) {
        try {
            ws.close(1000, "handshake failed");
        } catch {
            // Ignore close errors.
        }
        return createStreamErrorResponse("Live stream handshake failed. Switched to polling.");
    }

    const seenIds = new Set<string>();
    let lastCursor: string | null = since ?? null;
    let sentCount = 0;
    let closed = false;

    const recordSeen = (id: string): boolean => {
        if (seenIds.has(id)) {
            return false;
        }
        if (seenIds.size >= STREAM_SEEN_IDS_LIMIT) {
            const oldest = seenIds.values().next().value;
            if (oldest !== undefined) {
                seenIds.delete(oldest);
            }
        }
        seenIds.add(id);
        return true;
    };

    const subscriptionQuery =
        params.type === "build"
            ? RAILWAY_SUB_BUILD_LOGS
            : params.type === "http"
              ? RAILWAY_SUB_HTTP_LOGS
              : RAILWAY_SUB_DEPLOYMENT_LOGS;

    const subscriptionVariables: Record<string, unknown> = {
        deploymentId: params.deploymentId,
    };
    if (filter) {
        subscriptionVariables.filter = filter;
    }
    if (params.type === "http") {
        if (since) {
            subscriptionVariables.afterDate = since;
        } else {
            subscriptionVariables.beforeLimit = STREAM_SUBSCRIPTION_OVERLAP_LIMIT;
        }
    } else {
        subscriptionVariables.limit = STREAM_SUBSCRIPTION_OVERLAP_LIMIT;
    }

    const fieldName =
        params.type === "build"
            ? "buildLogs"
            : params.type === "http"
              ? "httpLogs"
              : "deploymentLogs";

    let heartbeatTimer: ReturnType<typeof setInterval> | null = null;
    let wsPingTimer: ReturnType<typeof setInterval> | null = null;
    let wsPongWatchdog: ReturnType<typeof setTimeout> | null = null;
    let lifetimeTimer: ReturnType<typeof setTimeout> | null = null;
    let streamController: ReadableStreamDefaultController<Uint8Array> | null = null;

    const enqueueSafe = (bytes: Uint8Array): void => {
        if (closed || !streamController) {
            return;
        }
        try {
            streamController.enqueue(bytes);
        } catch {
            cleanup(false);
        }
    };

    const onMessage = (ev: { data: unknown }): void => {
        if (closed) {
            return;
        }
        const text = decodeWsMessageData(ev.data);
        if (!text) {
            return;
        }
        let frame: unknown;
        try {
            frame = JSON.parse(text);
        } catch {
            return;
        }
        if (!isRecord(frame) || typeof frame.type !== "string") {
            return;
        }

        if (frame.type === "ping") {
            try {
                ws.send(JSON.stringify({ type: "pong" }));
            } catch {
                emitReconnectAndClose("upstream_write_failed");
            }
            return;
        }

        if (frame.type === "pong") {
            if (wsPongWatchdog !== null) {
                clearTimeout(wsPongWatchdog);
                wsPongWatchdog = null;
            }
            return;
        }

        if (frame.type === "complete") {
            emitReconnectAndClose("upstream_complete");
            return;
        }

        if (frame.type === "error") {
            emitErrorAndClose("Railway rejected the log subscription.");
            return;
        }

        if (frame.type !== "next" || !isRecord(frame.payload)) {
            return;
        }

        if (
            !isRecord(frame.payload.data) &&
            Array.isArray(frame.payload.errors) &&
            frame.payload.errors.length > 0
        ) {
            emitErrorAndClose("Railway log stream returned an error.");
            return;
        }
        if (!isRecord(frame.payload.data)) {
            return;
        }

        const rawItems = frame.payload.data[fieldName];
        const batch = Array.isArray(rawItems) ? rawItems : isRecord(rawItems) ? [rawItems] : [];
        if (batch.length === 0) {
            return;
        }

        if (params.type === "http") {
            const out: InfraHttpLogEntry[] = [];
            for (const item of batch) {
                if (!isRecord(item)) {
                    continue;
                }
                const normalized = normalizeHttpLog(item);
                if (!normalized) {
                    continue;
                }
                const itemMs = Date.parse(normalized.timestamp);
                if (Number.isFinite(sinceMs) && Number.isFinite(itemMs) && itemMs < sinceMs) {
                    continue;
                }
                if (!recordSeen(normalized.id)) {
                    continue;
                }
                out.push(normalized);
                if (isNewerTimestamp(normalized.timestamp, lastCursor)) {
                    lastCursor = normalized.timestamp;
                }
            }
            if (out.length > 0) {
                sentCount += out.length;
                const payload: InfraLogSseLogsPayload = {
                    http_entries: out,
                    cursor: lastCursor,
                };
                enqueueSafe(formatSseFrame("logs", payload));
            }
        } else {
            const out: InfraLogEntry[] = [];
            for (const item of batch) {
                if (!isRecord(item)) {
                    continue;
                }
                const parsed =
                    params.type === "build" ? parseBuildLogLine(item) : parseRuntimeLogLine(item);
                if (!parsed) {
                    continue;
                }
                const itemMs = Date.parse(parsed.timestamp);
                if (Number.isFinite(sinceMs) && Number.isFinite(itemMs) && itemMs < sinceMs) {
                    continue;
                }
                if (!recordSeen(parsed.id)) {
                    continue;
                }
                out.push(parsed);
                if (isNewerTimestamp(parsed.timestamp, lastCursor)) {
                    lastCursor = parsed.timestamp;
                }
            }
            if (out.length > 0) {
                sentCount += out.length;
                const payload: InfraLogSseLogsPayload = {
                    entries: out,
                    cursor: lastCursor,
                };
                enqueueSafe(formatSseFrame("logs", payload));
            }
        }

        if (sentCount >= maxEvents) {
            emitReconnectAndClose("event_limit");
        }
    };

    const onWsClose = (): void => {
        emitReconnectAndClose("upstream_closed");
    };

    const onWsError = (): void => {
        emitErrorAndClose("Upstream WebSocket error.");
    };

    const onRequestAbort = (): void => {
        cleanup(true);
    };

    function emitErrorAndClose(message: string): void {
        if (closed) {
            return;
        }
        const payload: InfraLogSseErrorPayload = {
            message,
            fallback: "poll",
        };
        enqueueSafe(formatSseFrame("error", payload));
        cleanup(true);
    }

    function emitReconnectAndClose(reason: string): void {
        if (closed) {
            return;
        }
        const payload: InfraLogSseReconnectPayload = {
            reason,
            cursor: lastCursor,
        };
        enqueueSafe(formatSseFrame("reconnect", payload));
        cleanup(true);
    }

    function cleanup(closeStream: boolean): void {
        if (closed) {
            return;
        }
        closed = true;
        if (heartbeatTimer !== null) {
            clearInterval(heartbeatTimer);
            heartbeatTimer = null;
        }
        if (wsPingTimer !== null) {
            clearInterval(wsPingTimer);
            wsPingTimer = null;
        }
        if (wsPongWatchdog !== null) {
            clearTimeout(wsPongWatchdog);
            wsPongWatchdog = null;
        }
        if (lifetimeTimer !== null) {
            clearTimeout(lifetimeTimer);
            lifetimeTimer = null;
        }
        ws.removeEventListener("message", onMessage);
        ws.removeEventListener("close", onWsClose);
        ws.removeEventListener("error", onWsError);
        params.requestSignal?.removeEventListener("abort", onRequestAbort);
        try {
            ws.send(JSON.stringify({ id: "1", type: "complete" }));
        } catch {
            // Ignore write errors during teardown.
        }
        try {
            ws.close(1000, "stream closed");
        } catch {
            // Ignore close errors during teardown.
        }
        if (closeStream && streamController) {
            try {
                streamController.close();
            } catch {
                // Ignore if already closed.
            }
        }
        streamController = null;
    }

    const stream = new ReadableStream<Uint8Array>({
        start(controller) {
            streamController = controller;
            ws.addEventListener("message", onMessage);
            ws.addEventListener("close", onWsClose);
            ws.addEventListener("error", onWsError);
            if (params.requestSignal) {
                if (params.requestSignal.aborted) {
                    cleanup(true);
                    return;
                }
                params.requestSignal.addEventListener("abort", onRequestAbort, { once: true });
            }

            // Send `subscribe` before emitting `ready` so a write error fails immediately.
            try {
                ws.send(
                    JSON.stringify({
                        id: "1",
                        type: "subscribe",
                        payload: {
                            query: subscriptionQuery,
                            variables: subscriptionVariables,
                        },
                    }),
                );
            } catch {
                emitErrorAndClose("Failed to subscribe to Railway log stream.");
                return;
            }

            const readyPayload: InfraLogSseReadyPayload = {
                mode: "ws",
                deployment_id: params.deploymentId,
                type: params.type,
            };
            enqueueSafe(formatSseFrame("ready", readyPayload));

            heartbeatTimer = setInterval(() => {
                enqueueSafe(SSE_PING_COMMENT_BYTES);
            }, heartbeatMs);

            wsPingTimer = setInterval(() => {
                if (closed) {
                    return;
                }
                try {
                    ws.send(JSON.stringify({ type: "ping" }));
                } catch {
                    emitReconnectAndClose("ws_ping_failed");
                    return;
                }
                if (wsPongWatchdog !== null) {
                    clearTimeout(wsPongWatchdog);
                }
                wsPongWatchdog = setTimeout(() => {
                    emitReconnectAndClose("pong_timeout");
                }, wsPongTimeoutMs);
            }, wsPingIntervalMs);

            lifetimeTimer = setTimeout(() => {
                emitReconnectAndClose("max_duration");
            }, maxLifetimeMs);
        },
        cancel() {
            cleanup(false);
        },
    });

    return new Response(stream, {
        status: 200,
        headers: {
            "Content-Type": "text/event-stream; charset=utf-8",
            "Cache-Control": "private, no-cache, no-store, no-transform",
            "Content-Encoding": "identity",
            "X-Accel-Buffering": "no",
        },
    });
}
