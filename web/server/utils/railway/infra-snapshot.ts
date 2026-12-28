import type {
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
    redactLogText,
    stripAnsiAndControl,
} from "../../../shared/utils/infra-logs";
import { createTwoTierCache, getEdgeCache } from "../edge-cache";
import { isRecord, readEnvString } from "../env";
import type { EnvRecord } from "../env";
import type { FetchLike } from "../http-client";
import { executeRailwayGraphQL, formatRailwayGraphQLFailure, hasAuthGraphQLError } from "./graphql";

const RAILWAY_INFRA_CACHE_PREFIX = "/__internal-cache/railway-infra-v1";
const RAILWAY_INFRA_CACHE_TTL_MS = 120_000;
export const RAILWAY_INFRA_DEGRADED_CACHE_TTL_MS = 20_000;
const MAX_INFRA_CACHE_ENTRIES = 32;

const infraCache = createTwoTierCache<RailwayInfraSnapshot>({
    prefix: RAILWAY_INFRA_CACHE_PREFIX,
    namespace: "snapshot",
    maxEntries: MAX_INFRA_CACHE_ENTRIES,
});

// Isolate-memory-only ownership verification cache (no Edge Cache writes).
const ownershipCache = createTwoTierCache<boolean>({
    prefix: RAILWAY_INFRA_CACHE_PREFIX,
    namespace: "ownership",
    maxEntries: MAX_INFRA_CACHE_ENTRIES,
});

export function resetRailwayInfraCacheForTest(): void {
    infraCache.clear();
    ownershipCache.clear();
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
        const cached = await infraCache.read(edgeCache, cacheKey, nowMs);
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
            coreErrors.push(formatRailwayGraphQLFailure(err, "Railway service query failed."));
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
                  volumeError = formatRailwayGraphQLFailure(err, "Volume status unavailable.");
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
            envError = formatRailwayGraphQLFailure(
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
    const ownershipExpiry = nowMs + RAILWAY_INFRA_CACHE_TTL_MS;
    for (const dep of deployments) {
        ownershipCache.writeMemory(
            `${projectId}:${environmentId}:${serviceId}:${dep.id}`,
            true,
            ownershipExpiry,
            nowMs,
        );
    }
    if (latestDeployment) {
        ownershipCache.writeMemory(
            `${projectId}:${environmentId}:${serviceId}:${latestDeployment.id}`,
            true,
            ownershipExpiry,
            nowMs,
        );
    }

    if (available) {
        const ttlMs = snapshot.error
            ? RAILWAY_INFRA_DEGRADED_CACHE_TTL_MS
            : RAILWAY_INFRA_CACHE_TTL_MS;
        infraCache.write(edgeCache, cacheKey, snapshot, ttlMs, nowMs, options?.waitUntil);
    }

    return snapshot;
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
    const hit = ownershipCache.readMemory(ownerKey, nowMs);
    if (hit !== null) {
        return hit ? { ok: true } : { ok: false, reason: "forbidden" };
    }

    // Check warm infra snapshot cache before issuing an upstream GraphQL lookup.
    const volumeId = readEnvString(env, "RAILWAY_VOLUME_ID") ?? "";
    const snapHit = infraCache.readMemory(
        `${projectId}:${environmentId}:${serviceId}:${volumeId}`,
        nowMs,
    );
    if (snapHit) {
        const listed =
            snapHit.latest_deployment?.id === deploymentId ||
            snapHit.deployments.some((d) => d.id === deploymentId);
        if (listed) {
            ownershipCache.writeMemory(ownerKey, true, nowMs + RAILWAY_INFRA_CACHE_TTL_MS, nowMs);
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
        ownershipCache.writeMemory(
            ownerKey,
            belongs,
            nowMs + (belongs ? RAILWAY_INFRA_CACHE_TTL_MS : 30_000),
            nowMs,
        );
        return belongs ? { ok: true } : { ok: false, reason: "forbidden" };
    } catch (err) {
        console.warn("[railway-infra] deployment ownership check failed", err);
        return { ok: false, reason: "error" };
    }
}

/**
 * Validates `rawDeploymentId` and verifies Railway project/environment/service ownership,
 * throwing standardized admin `HTTPError` responses (400 / 503 / 404 / 502) on failure.
 */
export async function requireOwnedRailwayDeploymentId(
    env: EnvRecord,
    rawDeploymentId: string | null | undefined,
    validateId: (raw: string | null | undefined) => string | null,
    createError: (status: number, error: string, message: string) => Error,
): Promise<string> {
    const deploymentId = validateId(rawDeploymentId);
    if (!deploymentId) {
        throw createError(400, "invalid_deployment_id", "A valid deploymentId is required.");
    }
    const ownership = await verifyRailwayDeploymentOwnership(env, deploymentId);
    if (!ownership.ok) {
        if (ownership.reason === "unconfigured") {
            throw createError(503, "railway_unconfigured", "Railway API is not configured.");
        }
        if (ownership.reason === "forbidden") {
            // Return 404 (not 403) to avoid cross-project existence oracle and auth-403 collision.
            throw createError(
                404,
                "deployment_not_found",
                "Deployment was not found for the configured Railway service.",
            );
        }
        throw createError(
            502,
            "deployment_check_failed",
            "Unable to verify Railway deployment ownership.",
        );
    }
    return deploymentId;
}
