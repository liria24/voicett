import type { OverviewEnvelope } from "~~/shared/types/dashboard";
import type {
    CloudflareInfraSnapshot,
    InfraLogType,
    InfraScope,
    RailwayInfraSnapshot,
} from "~~/shared/types/infra";
import {
    formatBytes,
    formatCompactNumber,
    formatDeploymentStatus,
    formatNumber,
    formatPercent,
    formatRelativeTime,
} from "~~/shared/utils/format";

import {
    deploymentStatusDotClass,
    formatBuilderLabel,
    formatRestartPolicy,
} from "~/utils/infra-styles";

export type TopologyNodeId =
    | "edge"
    | "cron"
    | "worker"
    | "d1"
    | "core"
    | "volume"
    | "discord"
    | "integrations";

export type TopologyPlatform = "core" | "web" | "shared";

export type TopologyPortSide = "left" | "right" | "top" | "bottom";

export interface TopologyInspectorRow {
    label: string;
    value: string;
    mono?: boolean;
    title?: string;
    tone?: "default" | "error";
}

export interface TopologyInspectorMeter {
    label: string;
    percentText: string;
    valueText: string;
    unitText: string;
    ratio: number;
    warning?: boolean;
}

export interface TopologyInspectorListItem {
    label: string;
    detail: string;
    mono?: boolean;
    dotClass?: string;
}

export interface TopologyInspectorList {
    title: string;
    countLabel?: string;
    items: readonly TopologyInspectorListItem[];
}

export interface TopologyInspectorBanner {
    statusDotClass: string;
    statusLabel: string;
    action?: {
        label: string;
        icon: string;
        deploymentId: string;
        logType: InfraLogType;
    };
}

export interface TopologyInspectorData {
    externalLink?: {
        label: string;
        url: string;
    };
    banner?: TopologyInspectorBanner;
    meter?: TopologyInspectorMeter;
    rows?: readonly TopologyInspectorRow[];
    list?: TopologyInspectorList;
    note?: string;
    emptyMessage?: string;
    showCoreEnvKeys?: boolean;
}

export interface TopologyNode {
    id: TopologyNodeId;
    platform: TopologyPlatform;
    title: string;
    subtitle: string;
    icon: string;
    metric: string;
    statusDotClass: string;
    x: number;
    y: number;
    width: number;
    height: number;
    dimmed: boolean;
    usageRatio?: number;
    usageWarning?: boolean;
    inspector: TopologyInspectorData;
}

export interface TopologyEdge {
    id: string;
    from: TopologyNodeId;
    to: TopologyNodeId;
    fromSide: TopologyPortSide;
    toSide: TopologyPortSide;
    label: string;
    path: string;
    labelX: number;
    labelY: number;
    dimmed: boolean;
    dashed?: boolean;
    bidirectional?: boolean;
}

export interface TopologyBounds {
    left: number;
    top: number;
    right: number;
    bottom: number;
}

export interface TopologyGraph {
    nodes: readonly TopologyNode[];
    edges: readonly TopologyEdge[];
    bounds: TopologyBounds;
    focusBounds: TopologyBounds;
}

export interface TopologyBuildContext {
    core: RailwayInfraSnapshot | null;
    web: CloudflareInfraSnapshot | null;
    overview: OverviewEnvelope | null;
    snapshotNowMs?: number;
}

interface TopologyBuiltNodeContent {
    title: string;
    subtitle: string;
    metric: string;
    statusDotClass: string;
    usageRatio?: number;
    usageWarning?: boolean;
    inspector: TopologyInspectorData;
}

/**
 * Declarative blueprint for a single infrastructure node.
 * Adding or removing infrastructure only requires editing `TOPOLOGY_BLUEPRINT` below;
 * coordinates, port sides, SVG curves, and inspector layouts are computed automatically.
 */
interface TopologyNodeBlueprint {
    id: TopologyNodeId;
    platform: TopologyPlatform;
    column: number;
    attachBelow?: TopologyNodeId;
    icon: string;
    build: (ctx: TopologyBuildContext) => TopologyBuiltNodeContent;
}

interface TopologyEdgeBlueprint {
    id: string;
    from: TopologyNodeId;
    to: TopologyNodeId;
    label: string | ((ctx: TopologyBuildContext) => string);
    dashed?: boolean;
    bidirectional?: boolean;
}

export const TOPOLOGY_NODE_WIDTH = 216;
export const TOPOLOGY_NODE_HEIGHT = 76;
const COLUMN_GAP_X = 104;
const ROW_GAP_Y = 44;
const ATTACH_GAP_Y = 48;
const CANVAS_ORIGIN_X = 24;
const CANVAS_ORIGIN_Y = 24;

function formatReplicaSummary(core: RailwayInfraSnapshot | null): string {
    const svc = core?.service;
    if (!svc) {
        return "-";
    }
    const running = svc.running_instances.filter(
        (i) => i.status.toUpperCase() === "RUNNING",
    ).length;
    const total = svc.running_instances.length;
    if (total > 0 && svc.configured_replicas !== null) {
        return `${running} running / ${svc.configured_replicas} configured`;
    }
    if (total > 0) {
        return `${running} / ${total} running`;
    }
    if (svc.configured_replicas !== null) {
        return `${svc.configured_replicas} configured`;
    }
    return "-";
}

function formatRolloutSummary(core: RailwayInfraSnapshot | null): string {
    const svc = core?.service;
    if (!svc) {
        return "-";
    }
    const parts: string[] = [];
    if (svc.draining_seconds !== null) {
        parts.push(`${svc.draining_seconds}s drain`);
    }
    if (svc.overlap_seconds !== null) {
        parts.push(`${svc.overlap_seconds}s overlap`);
    }
    return parts.join(" · ") || "Default";
}

function formatHealthcheckSummary(core: RailwayInfraSnapshot | null): string {
    const svc = core?.service;
    if (!svc?.healthcheck_path) {
        return "None";
    }
    if (svc.healthcheck_timeout !== null) {
        return `${svc.healthcheck_path} (${svc.healthcheck_timeout}s)`;
    }
    return svc.healthcheck_path;
}

function resolveWebStatusDot(web: CloudflareInfraSnapshot | null): string {
    if (!web) {
        return "bg-neutral-300 dark:bg-neutral-700";
    }
    if (web.error && !web.available) {
        return "bg-amber-500";
    }
    return "bg-emerald-500";
}

function resolveCoreStatusDot(core: RailwayInfraSnapshot | null): string {
    if (!core || !core.configured) {
        return "bg-neutral-300 dark:bg-neutral-700";
    }
    if (core.error && !core.available) {
        return "bg-amber-500";
    }
    return deploymentStatusDotClass(core.latest_deployment?.status);
}

/**
 * Single source of truth for the Infrastructure topology graph.
 * Columns flow left-to-right:
 *   0: Ingress & triggers (Cloudflare Edge, Cron)
 *   1: Edge compute & storage (voicett-web + attached D1)
 *   2: Core bot runtime & storage (Core Service + attached Volume, plus External APIs)
 *   3: Downstream platform (Discord Gateway / Voice)
 */
const TOPOLOGY_BLUEPRINT: {
    nodes: readonly TopologyNodeBlueprint[];
    edges: readonly TopologyEdgeBlueprint[];
} = {
    nodes: [
        {
            id: "edge",
            platform: "web",
            column: 0,
            icon: "i-ph-globe",
            build: ({ web }) => ({
                title: "Cloudflare Edge",
                subtitle: "voicett.liria.me",
                metric: "Public & Admin HTTPS",
                statusDotClass: resolveWebStatusDot(web),
                inspector: {
                    ...(web?.dashboard_url
                        ? { externalLink: { label: "Cloudflare", url: web.dashboard_url } }
                        : {}),
                    rows: [
                        { label: "Custom domain", value: "voicett.liria.me", mono: true },
                        {
                            label: "Target worker",
                            value: web?.script_name ?? "voicett-web",
                            mono: true,
                        },
                        { label: "Public routes", value: "/uptime, /changelog", mono: true },
                        { label: "Admin & MCP", value: "Discord OAuth + OIDC" },
                    ],
                },
            }),
        },
        {
            id: "cron",
            platform: "web",
            column: 0,
            icon: "i-ph-clock",
            build: ({ web }) => {
                const schedule =
                    web && web.cron_schedules.length > 0
                        ? web.cron_schedules.join(", ")
                        : "* * * * *";
                return {
                    title: "Cron Trigger",
                    subtitle: schedule,
                    metric: "Uptime & security sweep",
                    statusDotClass: resolveWebStatusDot(web),
                    inspector: {
                        ...(web?.dashboard_url
                            ? { externalLink: { label: "Cloudflare", url: web.dashboard_url } }
                            : {}),
                        rows: [
                            { label: "Schedule", value: schedule, mono: true },
                            { label: "Tasks", value: "Uptime probe · Security audit" },
                            { label: "Sleep-Safe", value: "No TTS wake on probe" },
                        ],
                    },
                };
            },
        },
        {
            id: "worker",
            platform: "web",
            column: 1,
            icon: "i-ph-cloud",
            build: ({ web, snapshotNowMs }) => {
                const metric = (() => {
                    if (!web) {
                        return "Loading...";
                    }
                    if (web.worker_summary) {
                        return `${formatCompactNumber(web.worker_summary.requests)} req · p50 ${web.worker_summary.cpu_p50_ms.toFixed(1)} ms`;
                    }
                    const plan = web.plan === "paid" ? "Paid" : "Free";
                    const placement =
                        web.placement_mode === "smart"
                            ? "Smart Placement"
                            : (web.placement_mode ?? "Edge");
                    return `${plan} · ${placement}`;
                })();

                const rows: TopologyInspectorRow[] = web
                    ? [
                          {
                              label: "Plan",
                              value: web.plan === "paid" ? "Workers Paid" : "Workers Free",
                          },
                          {
                              label: "Placement",
                              value:
                                  web.placement_mode === "smart"
                                      ? "Smart Placement"
                                      : (web.placement_mode ?? "Smart Placement"),
                          },
                          ...(web.compatibility_date
                              ? [
                                    {
                                        label: "Compatibility",
                                        value: web.compatibility_date,
                                        mono: true,
                                    },
                                ]
                              : []),
                          ...(web.worker_summary
                              ? [
                                    {
                                        label: "CPU (month)",
                                        value: `p50 ${web.worker_summary.cpu_p50_ms.toFixed(1)} ms · p99 ${web.worker_summary.cpu_p99_ms.toFixed(1)} ms`,
                                    },
                                    {
                                        label: "Requests (month)",
                                        value:
                                            web.worker_summary.errors > 0
                                                ? `${formatCompactNumber(web.worker_summary.requests)} · ${formatNumber(web.worker_summary.errors)} err`
                                                : formatCompactNumber(web.worker_summary.requests),
                                        tone:
                                            web.worker_summary.errors > 0
                                                ? ("error" as const)
                                                : ("default" as const),
                                    },
                                ]
                              : []),
                          ...(web.latest_deployment
                              ? [
                                    {
                                        label: "Last deploy",
                                        value: formatRelativeTime(
                                            web.latest_deployment.created_at,
                                            snapshotNowMs,
                                        ),
                                    },
                                ]
                              : []),
                      ]
                    : [];

                return {
                    title: web?.script_name ?? "voicett-web",
                    subtitle: "Cloudflare Workers",
                    metric,
                    statusDotClass: resolveWebStatusDot(web),
                    inspector: {
                        ...(web?.dashboard_url
                            ? { externalLink: { label: "Cloudflare", url: web.dashboard_url } }
                            : {}),
                        ...(web
                            ? {
                                  rows,
                                  ...(web.settings_error ? { note: web.settings_error } : {}),
                                  ...(web.bindings.length > 0
                                      ? {
                                            list: {
                                                title: "Bindings",
                                                countLabel: formatNumber(web.bindings.length),
                                                items: web.bindings.map((b) => ({
                                                    label: b.name,
                                                    detail: b.detail ?? b.type,
                                                    mono: true,
                                                })),
                                            },
                                        }
                                      : {}),
                              }
                            : { emptyMessage: "Web Worker telemetry is currently unavailable." }),
                    },
                };
            },
        },
        {
            id: "d1",
            platform: "web",
            column: 1,
            attachBelow: "worker",
            icon: "i-ph-database",
            build: ({ web }) => {
                const ratio = web?.d1 ? Math.min(1, Math.max(0, web.d1.usage_ratio)) : undefined;
                const metric = web?.d1
                    ? `${formatBytes(web.d1.database_size_bytes)} / ${formatBytes(web.d1.storage_limit_bytes)}`
                    : web?.configured
                      ? "Metrics unavailable"
                      : "Bound · API unset";

                return {
                    title: "D1 Database",
                    subtitle: "SQLite · DB binding",
                    metric,
                    statusDotClass: web?.d1
                        ? "bg-emerald-500"
                        : web?.configured
                          ? "bg-amber-500"
                          : "bg-neutral-400 dark:bg-neutral-600",
                    ...(ratio !== undefined ? { usageRatio: ratio } : {}),
                    inspector: {
                        ...(web?.dashboard_url
                            ? { externalLink: { label: "Cloudflare", url: web.dashboard_url } }
                            : {}),
                        ...(web?.d1
                            ? {
                                  meter: {
                                      label: "Storage",
                                      percentText: formatPercent(web.d1.usage_ratio, 2),
                                      valueText: formatBytes(web.d1.database_size_bytes),
                                      unitText: `/ ${formatBytes(web.d1.storage_limit_bytes)}`,
                                      ratio: Math.min(
                                          100,
                                          Math.round(web.d1.usage_ratio * 1000) / 10,
                                      ),
                                  },
                                  rows: [
                                      {
                                          label: "Read queries",
                                          value: formatCompactNumber(web.d1.read_queries),
                                      },
                                      {
                                          label: "Write queries",
                                          value: formatCompactNumber(web.d1.write_queries),
                                      },
                                  ],
                              }
                            : {
                                  emptyMessage: web?.configured
                                      ? "D1 storage metrics unavailable."
                                      : "Configure CLOUDFLARE_API_TOKEN and CLOUDFLARE_ACCOUNT_ID to inspect D1 storage metrics.",
                              }),
                    },
                };
            },
        },
        {
            id: "core",
            platform: "core",
            column: 2,
            icon: "i-ph-cpu",
            build: ({ core, snapshotNowMs }) => {
                const metric = (() => {
                    if (!core) {
                        return "Loading...";
                    }
                    if (!core.configured) {
                        return "Not configured";
                    }
                    if (core.error && !core.available) {
                        return "Unavailable";
                    }
                    const parts: string[] = [];
                    if (core.latest_deployment) {
                        parts.push(formatDeploymentStatus(core.latest_deployment.status));
                    }
                    if (core.latest_deployment?.commit_hash) {
                        parts.push(core.latest_deployment.commit_hash.slice(0, 7));
                    }
                    if (core.latest_deployment?.created_at) {
                        parts.push(
                            formatRelativeTime(core.latest_deployment.created_at, snapshotNowMs),
                        );
                    }
                    return parts.join(" · ") || "Connected";
                })();

                const rows: TopologyInspectorRow[] = core?.service
                    ? [
                          {
                              label: "Source",
                              value: core.service.source_repo ?? core.service.source_image ?? "-",
                              mono: true,
                              title:
                                  core.service.source_repo ??
                                  core.service.source_image ??
                                  undefined,
                          },
                          {
                              label: "Builder",
                              value: formatBuilderLabel(
                                  core.service.builder,
                                  core.service.dockerfile_path,
                              ),
                          },
                          {
                              label: "Region",
                              value:
                                  core.service.configured_regions.length > 0
                                      ? core.service.configured_regions.join(", ")
                                      : (core.service.region ?? "-"),
                              mono: true,
                          },
                          { label: "Replicas", value: formatReplicaSummary(core) },
                          {
                              label: "Healthcheck",
                              value: formatHealthcheckSummary(core),
                              mono: true,
                          },
                          { label: "Handoff", value: formatRolloutSummary(core) },
                          {
                              label: "Restart",
                              value: formatRestartPolicy(
                                  core.service.restart_policy_type,
                                  core.service.restart_policy_max_retries,
                              ),
                          },
                          {
                              label: "App sleep",
                              value:
                                  core.service.sleep_application === null
                                      ? "Unknown"
                                      : core.service.sleep_application
                                        ? "Enabled"
                                        : "Disabled",
                          },
                      ]
                    : [];

                return {
                    title: "Core Service",
                    subtitle: core?.service?.service_name
                        ? `Railway · ${core.service.service_name}`
                        : "Railway · Go Bot",
                    metric,
                    statusDotClass: resolveCoreStatusDot(core),
                    inspector: {
                        ...(core?.dashboard_url
                            ? { externalLink: { label: "Railway", url: core.dashboard_url } }
                            : {}),
                        ...(core && !core.configured
                            ? {
                                  emptyMessage:
                                      "Configure Railway credentials (RAILWAY_API_TOKEN, project, environment, and service IDs) to inspect Core configuration.",
                              }
                            : core
                              ? {
                                    ...(core.latest_deployment
                                        ? {
                                              banner: {
                                                  statusDotClass: deploymentStatusDotClass(
                                                      core.latest_deployment.status,
                                                  ),
                                                  statusLabel: formatDeploymentStatus(
                                                      core.latest_deployment.status,
                                                  ),
                                                  action: {
                                                      label: "Runtime logs",
                                                      icon: "i-ph-terminal-window",
                                                      deploymentId: core.latest_deployment.id,
                                                      logType: "runtime" as const,
                                                  },
                                              },
                                          }
                                        : {}),
                                    ...(core.service
                                        ? { rows }
                                        : {
                                              note:
                                                  core.error ??
                                                  "Service configuration unavailable.",
                                          }),
                                    showCoreEnvKeys: true,
                                }
                              : { emptyMessage: "Core service details unavailable." }),
                    },
                };
            },
        },
        {
            id: "volume",
            platform: "core",
            column: 2,
            attachBelow: "core",
            icon: "i-ph-hard-drive",
            build: ({ core }) => {
                const ratio = core?.volume
                    ? Math.min(1, Math.max(0, core.volume.usage_ratio))
                    : undefined;
                const mount = core?.volume?.mount_path ?? "/data";
                const metric = core?.volume
                    ? `${formatNumber(core.volume.current_size_mb)} / ${formatNumber(core.volume.size_mb)} MB (${formatPercent(core.volume.usage_ratio)})`
                    : core && !core.configured
                      ? "Not configured"
                      : "Unavailable";

                const rows: TopologyInspectorRow[] = core?.volume
                    ? [
                          ...(core.volume.mount_path
                              ? [{ label: "Mount path", value: core.volume.mount_path, mono: true }]
                              : []),
                          ...(core.volume.name
                              ? [{ label: "Name", value: core.volume.name, mono: true }]
                              : []),
                          ...(core.volume.region
                              ? [{ label: "Region", value: core.volume.region, mono: true }]
                              : []),
                          ...(core.volume.state
                              ? [{ label: "State", value: core.volume.state }]
                              : []),
                      ]
                    : [];

                return {
                    title: "Persistent Volume",
                    subtitle: mount,
                    metric,
                    statusDotClass: core?.volume
                        ? core.volume.usage_ratio > 0.85
                            ? "bg-amber-500"
                            : "bg-emerald-500"
                        : "bg-neutral-300 dark:bg-neutral-700",
                    ...(ratio !== undefined
                        ? { usageRatio: ratio, usageWarning: ratio > 0.85 }
                        : {}),
                    inspector: {
                        ...(core?.dashboard_url
                            ? { externalLink: { label: "Railway", url: core.dashboard_url } }
                            : {}),
                        ...(core?.volume
                            ? {
                                  meter: {
                                      label: "Usage",
                                      percentText: formatPercent(core.volume.usage_ratio),
                                      valueText: formatNumber(core.volume.current_size_mb),
                                      unitText: `/ ${formatNumber(core.volume.size_mb)} MB`,
                                      ratio: Math.min(
                                          100,
                                          Math.round(core.volume.usage_ratio * 1000) / 10,
                                      ),
                                      warning: core.volume.usage_ratio > 0.85,
                                  },
                                  rows,
                              }
                            : { emptyMessage: core?.volume_error ?? "Volume not configured." }),
                    },
                };
            },
        },
        {
            id: "integrations",
            platform: "shared",
            column: 2,
            icon: "i-ph-plugs-connected",
            build: ({ web }) => {
                const list = web?.integrations ?? [];
                const activeCount = list.filter((i) => i.configured).length;
                const statusDotClass =
                    list.length === 0
                        ? "bg-neutral-300 dark:bg-neutral-700"
                        : activeCount === list.length
                          ? "bg-emerald-500"
                          : activeCount > 0
                            ? "bg-amber-500"
                            : "bg-neutral-400 dark:bg-neutral-600";

                return {
                    title: "External APIs",
                    subtitle: "GitHub · Cloudflare · Railway",
                    metric:
                        list.length > 0
                            ? `${activeCount} / ${list.length} configured`
                            : "Loading...",
                    statusDotClass,
                    inspector:
                        list.length > 0
                            ? {
                                  list: {
                                      title: "Integrations",
                                      countLabel: `${activeCount} / ${list.length}`,
                                      items: list.map((item) => ({
                                          label: item.label,
                                          detail:
                                              item.detail ?? (item.configured ? "Set" : "Unset"),
                                          dotClass: item.configured
                                              ? "bg-emerald-500"
                                              : "bg-neutral-300 dark:bg-neutral-700",
                                      })),
                                  },
                              }
                            : { emptyMessage: "Integration status unavailable." },
                };
            },
        },
        {
            id: "discord",
            platform: "core",
            column: 3,
            icon: "i-ph-discord-logo",
            build: ({ core, overview }) => {
                const ov = overview?.overview ?? null;
                const hasCachedOverview = overview !== null;

                const statusDotClass = hasCachedOverview
                    ? ov?.discord_connected
                        ? "bg-emerald-500"
                        : overview.online
                          ? "bg-amber-500"
                          : "bg-rose-500"
                    : resolveCoreStatusDot(core);

                const metric = (() => {
                    if (ov?.discord_connected) {
                        const activeVcs = ov.active_sessions.length;
                        return activeVcs > 0
                            ? `Connected · ${formatNumber(activeVcs)} VC · ${formatNumber(ov.total_guilds)} guilds`
                            : `Connected · ${formatNumber(ov.total_guilds)} guilds`;
                    }
                    if (hasCachedOverview) {
                        return overview.online ? "Standby" : "Disconnected";
                    }
                    return "Gateway & Voice UDP";
                })();

                const rows: TopologyInspectorRow[] = [
                    {
                        label: "Gateway",
                        value: hasCachedOverview
                            ? ov?.discord_connected
                                ? "Connected"
                                : overview.online
                                  ? "Standby"
                                  : "Offline"
                            : "Managed by Core",
                    },
                    { label: "Transport", value: "Gateway WS · Voice UDP" },
                    { label: "Interactions", value: "Slash commands · Components" },
                    ...(ov
                        ? [
                              {
                                  label: "Active VCs",
                                  value: formatNumber(ov.active_sessions.length),
                              },
                              {
                                  label: "Guilds",
                                  value: `${formatNumber(ov.total_guilds)} total · ${formatNumber(ov.active_guilds_7d)} active (7d)`,
                              },
                          ]
                        : []),
                ];

                return {
                    title: "Discord",
                    subtitle: "Gateway · Voice · REST",
                    metric,
                    statusDotClass,
                    inspector: {
                        rows,
                        ...(!hasCachedOverview
                            ? {
                                  note: "Uses cached Overview state when available (no background fetch).",
                              }
                            : {}),
                    },
                };
            },
        },
    ],
    edges: [
        { id: "edge-worker", from: "edge", to: "worker", label: "HTTPS" },
        { id: "cron-worker", from: "cron", to: "worker", label: "Schedule", dashed: true },
        { id: "worker-d1", from: "worker", to: "d1", label: "DB" },
        {
            id: "worker-core",
            from: "worker",
            to: "core",
            label: ({ web }) => {
                const coreApi = web?.integrations.find((i) => i.id === "voicett_api");
                return coreApi?.detail === "OIDC" ? "OIDC" : "HTTPS";
            },
        },
        {
            id: "core-volume",
            from: "core",
            to: "volume",
            label: ({ core }) => core?.volume?.mount_path ?? "/data",
        },
        {
            id: "core-discord",
            from: "core",
            to: "discord",
            label: "WS / Voice",
            bidirectional: true,
        },
        {
            id: "worker-integrations",
            from: "worker",
            to: "integrations",
            label: "API",
            dashed: true,
        },
    ],
};

function computeAutoPositions(
    blueprints: readonly TopologyNodeBlueprint[],
): Map<TopologyNodeId, { x: number; y: number }> {
    const attachedMap = new Map<TopologyNodeId, TopologyNodeBlueprint[]>();
    const topLevelByCol = new Map<number, TopologyNodeBlueprint[]>();

    for (const bp of blueprints) {
        if (bp.attachBelow) {
            const list = attachedMap.get(bp.attachBelow) ?? [];
            list.push(bp);
            attachedMap.set(bp.attachBelow, list);
        } else {
            const list = topLevelByCol.get(bp.column) ?? [];
            list.push(bp);
            topLevelByCol.set(bp.column, list);
        }
    }

    const colIndices = [...topLevelByCol.keys()].sort((a, b) => a - b);
    const columnStacks = new Map<
        number,
        { totalHeight: number; items: Array<{ id: TopologyNodeId; offsetY: number }> }
    >();

    let maxStackHeight = 0;
    for (const col of colIndices) {
        const roots = topLevelByCol.get(col) ?? [];
        const items: Array<{ id: TopologyNodeId; offsetY: number }> = [];
        let cursorY = 0;
        for (let i = 0; i < roots.length; i++) {
            const root = roots[i]!;
            if (i > 0) {
                cursorY += ROW_GAP_Y;
            }
            items.push({ id: root.id, offsetY: cursorY });
            cursorY += TOPOLOGY_NODE_HEIGHT;

            const children = attachedMap.get(root.id) ?? [];
            for (const child of children) {
                cursorY += ATTACH_GAP_Y;
                items.push({ id: child.id, offsetY: cursorY });
                cursorY += TOPOLOGY_NODE_HEIGHT;
            }
        }
        columnStacks.set(col, { totalHeight: cursorY, items });
        maxStackHeight = Math.max(maxStackHeight, cursorY);
    }

    const positions = new Map<TopologyNodeId, { x: number; y: number }>();
    for (let colPos = 0; colPos < colIndices.length; colPos++) {
        const col = colIndices[colPos]!;
        const stack = columnStacks.get(col)!;
        const x = CANVAS_ORIGIN_X + colPos * (TOPOLOGY_NODE_WIDTH + COLUMN_GAP_X);
        const startY = CANVAS_ORIGIN_Y + Math.round((maxStackHeight - stack.totalHeight) / 2);
        for (const item of stack.items) {
            positions.set(item.id, { x, y: startY + item.offsetY });
        }
    }

    // Align single-node downstream columns vertically with their primary upstream node (e.g. Discord beside Core).
    const corePos = positions.get("core");
    const discordPos = positions.get("discord");
    if (corePos && discordPos && (topLevelByCol.get(3)?.length ?? 0) === 1) {
        positions.set("discord", { x: discordPos.x, y: corePos.y });
    }

    return positions;
}

function inferPortSides(
    fromNode: TopologyNode,
    toNode: TopologyNode,
): { fromSide: TopologyPortSide; toSide: TopologyPortSide } {
    if (Math.abs(fromNode.x - toNode.x) < TOPOLOGY_NODE_WIDTH / 2) {
        return toNode.y >= fromNode.y
            ? { fromSide: "bottom", toSide: "top" }
            : { fromSide: "top", toSide: "bottom" };
    }
    return toNode.x >= fromNode.x
        ? { fromSide: "right", toSide: "left" }
        : { fromSide: "left", toSide: "right" };
}

function portPoint(
    node: { x: number; y: number; width: number; height: number },
    side: TopologyPortSide,
): { x: number; y: number } {
    switch (side) {
        case "left":
            return { x: node.x, y: node.y + node.height / 2 };
        case "right":
            return { x: node.x + node.width, y: node.y + node.height / 2 };
        case "top":
            return { x: node.x + node.width / 2, y: node.y };
        case "bottom":
            return { x: node.x + node.width / 2, y: node.y + node.height };
    }
}

function buildEdgeGeometry(
    fromNode: TopologyNode,
    toNode: TopologyNode,
    fromSide: TopologyPortSide,
    toSide: TopologyPortSide,
): { path: string; labelX: number; labelY: number } {
    const start = portPoint(fromNode, fromSide);
    const end = portPoint(toNode, toSide);

    if (
        (fromSide === "bottom" && toSide === "top") ||
        (fromSide === "top" && toSide === "bottom")
    ) {
        const midY = (start.y + end.y) / 2;
        return {
            path: `M ${start.x} ${start.y} C ${start.x} ${midY}, ${end.x} ${midY}, ${end.x} ${end.y}`,
            labelX: (start.x + end.x) / 2,
            labelY: midY,
        };
    }

    const dx = Math.max(36, Math.abs(end.x - start.x) * 0.45);
    const c1x = fromSide === "right" ? start.x + dx : start.x - dx;
    const c2x = toSide === "left" ? end.x - dx : end.x + dx;
    return {
        path: `M ${start.x} ${start.y} C ${c1x} ${start.y}, ${c2x} ${end.y}, ${end.x} ${end.y}`,
        labelX: (start.x + end.x) / 2,
        labelY: (start.y + end.y) / 2,
    };
}

function isNodeDimmed(platform: TopologyPlatform, scope: InfraScope): boolean {
    if (scope === "all") {
        return false;
    }
    if (scope === "core") {
        return platform !== "core";
    }
    return platform === "core";
}

function computeBounds(nodes: readonly TopologyNode[]): TopologyBounds {
    if (nodes.length === 0) {
        return { left: 0, top: 0, right: 800, bottom: 360 };
    }
    let left = Number.POSITIVE_INFINITY;
    let top = Number.POSITIVE_INFINITY;
    let right = Number.NEGATIVE_INFINITY;
    let bottom = Number.NEGATIVE_INFINITY;
    for (const node of nodes) {
        left = Math.min(left, node.x);
        top = Math.min(top, node.y);
        right = Math.max(right, node.x + node.width);
        bottom = Math.max(bottom, node.y + node.height);
    }
    return { left, top, right, bottom };
}

export function defaultTopologyNodeForScope(scope: InfraScope): TopologyNodeId {
    return scope === "core" ? "core" : "worker";
}

export function buildInfraTopologyGraph(params: {
    core: RailwayInfraSnapshot | null;
    web: CloudflareInfraSnapshot | null;
    overview?: OverviewEnvelope | null;
    scope: InfraScope;
    snapshotNowMs?: number;
}): TopologyGraph {
    const ctx: TopologyBuildContext = {
        core: params.core,
        web: params.web,
        overview: params.overview ?? null,
        snapshotNowMs: params.snapshotNowMs,
    };
    const positions = computeAutoPositions(TOPOLOGY_BLUEPRINT.nodes);

    const nodes: TopologyNode[] = TOPOLOGY_BLUEPRINT.nodes.map((bp) => {
        const pos = positions.get(bp.id) ?? { x: CANVAS_ORIGIN_X, y: CANVAS_ORIGIN_Y };
        const built = bp.build(ctx);
        return {
            id: bp.id,
            platform: bp.platform,
            icon: bp.icon,
            ...built,
            x: pos.x,
            y: pos.y,
            width: TOPOLOGY_NODE_WIDTH,
            height: TOPOLOGY_NODE_HEIGHT,
            dimmed: isNodeDimmed(bp.platform, params.scope),
        };
    });

    const byId = new Map<TopologyNodeId, TopologyNode>();
    for (const node of nodes) {
        byId.set(node.id, node);
    }

    const edges: TopologyEdge[] = TOPOLOGY_BLUEPRINT.edges.map((spec) => {
        const fromNode = byId.get(spec.from)!;
        const toNode = byId.get(spec.to)!;
        const { fromSide, toSide } = inferPortSides(fromNode, toNode);
        const geom = buildEdgeGeometry(fromNode, toNode, fromSide, toSide);
        const label = typeof spec.label === "function" ? spec.label(ctx) : spec.label;
        return {
            id: spec.id,
            from: spec.from,
            to: spec.to,
            fromSide,
            toSide,
            label,
            ...geom,
            dimmed: fromNode.dimmed || toNode.dimmed,
            ...(spec.dashed ? { dashed: true } : {}),
            ...(spec.bidirectional ? { bidirectional: true } : {}),
        };
    });

    const bounds = computeBounds(nodes);
    const activeNodes = nodes.filter((n) => !n.dimmed);
    const focusBounds = computeBounds(activeNodes.length > 0 ? activeNodes : nodes);

    return { nodes, edges, bounds, focusBounds };
}
