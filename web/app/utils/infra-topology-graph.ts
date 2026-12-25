import type {
    CloudflareInfraSnapshot,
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

import { deploymentStatusDotClass } from "~/utils/infra-styles";

export type TopologyNodeId = "edge" | "cron" | "worker" | "d1" | "core" | "volume" | "integrations";

export type TopologyPlatform = "core" | "web" | "shared";

export type TopologyPortSide = "left" | "right" | "top" | "bottom";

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

export const TOPOLOGY_NODE_WIDTH = 216;
export const TOPOLOGY_NODE_HEIGHT = 76;

const NODE_POSITIONS: Record<TopologyNodeId, { x: number; y: number }> = {
    edge: { x: 24, y: 28 },
    cron: { x: 24, y: 148 },
    worker: { x: 304, y: 88 },
    d1: { x: 304, y: 248 },
    core: { x: 584, y: 28 },
    volume: { x: 584, y: 148 },
    integrations: { x: 584, y: 268 },
};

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

    if (fromSide === "bottom" && toSide === "top") {
        const midY = (start.y + end.y) / 2;
        const path = `M ${start.x} ${start.y} C ${start.x} ${midY}, ${end.x} ${midY}, ${end.x} ${end.y}`;
        return {
            path,
            labelX: (start.x + end.x) / 2,
            labelY: midY,
        };
    }

    const dx = Math.max(36, Math.abs(end.x - start.x) * 0.45);
    const c1x = fromSide === "right" ? start.x + dx : start.x - dx;
    const c2x = toSide === "left" ? end.x - dx : end.x + dx;
    const path = `M ${start.x} ${start.y} C ${c1x} ${start.y}, ${c2x} ${end.y}, ${end.x} ${end.y}`;
    return {
        path,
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
    scope: InfraScope;
    snapshotNowMs?: number;
}): TopologyGraph {
    const { core, web, scope, snapshotNowMs } = params;

    const webConfigured = Boolean(web?.configured);
    const webDot = !web
        ? "bg-neutral-300 dark:bg-neutral-700"
        : web.error && !web.available
          ? "bg-amber-500"
          : "bg-emerald-500";

    const workerMetric = (() => {
        if (!web) {
            return "Loading...";
        }
        if (web.worker_summary) {
            return `${formatCompactNumber(web.worker_summary.requests)} req · p50 ${web.worker_summary.cpu_p50_ms.toFixed(1)} ms`;
        }
        const plan = web.plan === "paid" ? "Paid" : "Free";
        const placement =
            web.placement_mode === "smart" ? "Smart Placement" : (web.placement_mode ?? "Edge");
        return `${plan} · ${placement}`;
    })();

    const cronSchedule =
        web && web.cron_schedules.length > 0 ? web.cron_schedules.join(", ") : "* * * * *";

    const d1Ratio = web?.d1 ? Math.min(1, Math.max(0, web.d1.usage_ratio)) : undefined;
    const d1Metric = web?.d1
        ? `${formatBytes(web.d1.database_size_bytes)} / ${formatBytes(web.d1.storage_limit_bytes)}`
        : webConfigured
          ? "Metrics unavailable"
          : "Bound · API unset";

    const coreDot = !core
        ? "bg-neutral-300 dark:bg-neutral-700"
        : !core.configured
          ? "bg-neutral-300 dark:bg-neutral-700"
          : core.error && !core.available
            ? "bg-amber-500"
            : deploymentStatusDotClass(core.latest_deployment?.status);

    const coreSubtitle = core?.service?.service_name
        ? `Railway · ${core.service.service_name}`
        : "Railway · Go Bot";

    const coreMetric = (() => {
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
            parts.push(formatRelativeTime(core.latest_deployment.created_at, snapshotNowMs));
        }
        return parts.join(" · ") || "Connected";
    })();

    const volRatio = core?.volume ? Math.min(1, Math.max(0, core.volume.usage_ratio)) : undefined;
    const volMount = core?.volume?.mount_path ?? "/data";
    const volMetric = core?.volume
        ? `${formatNumber(core.volume.current_size_mb)} / ${formatNumber(core.volume.size_mb)} MB (${formatPercent(core.volume.usage_ratio)})`
        : core && !core.configured
          ? "Not configured"
          : "Unavailable";

    const integrationsList = web?.integrations ?? [];
    const activeIntegrations = integrationsList.filter((i) => i.configured).length;
    const integrationsDot =
        integrationsList.length === 0
            ? "bg-neutral-300 dark:bg-neutral-700"
            : activeIntegrations === integrationsList.length
              ? "bg-emerald-500"
              : activeIntegrations > 0
                ? "bg-amber-500"
                : "bg-neutral-400 dark:bg-neutral-600";

    const coreApiIntegration = integrationsList.find((i) => i.id === "voicett_api");
    const coreEdgeLabel = coreApiIntegration?.detail === "OIDC" ? "OIDC" : "HTTPS";

    const nodes: TopologyNode[] = [
        {
            id: "edge",
            platform: "web",
            title: "Cloudflare Edge",
            subtitle: "voicett.liria.me",
            icon: "i-ph-globe",
            metric: "Public & Admin HTTPS",
            statusDotClass: webDot,
            ...NODE_POSITIONS.edge,
            width: TOPOLOGY_NODE_WIDTH,
            height: TOPOLOGY_NODE_HEIGHT,
            dimmed: isNodeDimmed("web", scope),
        },
        {
            id: "cron",
            platform: "web",
            title: "Cron Trigger",
            subtitle: cronSchedule,
            icon: "i-ph-clock",
            metric: "Uptime & security sweep",
            statusDotClass: webDot,
            ...NODE_POSITIONS.cron,
            width: TOPOLOGY_NODE_WIDTH,
            height: TOPOLOGY_NODE_HEIGHT,
            dimmed: isNodeDimmed("web", scope),
        },
        {
            id: "worker",
            platform: "web",
            title: web?.script_name ?? "voicett-web",
            subtitle: "Cloudflare Workers",
            icon: "i-ph-cloud",
            metric: workerMetric,
            statusDotClass: webDot,
            ...NODE_POSITIONS.worker,
            width: TOPOLOGY_NODE_WIDTH,
            height: TOPOLOGY_NODE_HEIGHT,
            dimmed: isNodeDimmed("web", scope),
        },
        {
            id: "d1",
            platform: "web",
            title: "D1 Database",
            subtitle: "SQLite · DB binding",
            icon: "i-ph-database",
            metric: d1Metric,
            statusDotClass: web?.d1
                ? "bg-emerald-500"
                : webConfigured
                  ? "bg-amber-500"
                  : "bg-neutral-400 dark:bg-neutral-600",
            ...NODE_POSITIONS.d1,
            width: TOPOLOGY_NODE_WIDTH,
            height: TOPOLOGY_NODE_HEIGHT,
            dimmed: isNodeDimmed("web", scope),
            ...(d1Ratio !== undefined ? { usageRatio: d1Ratio } : {}),
        },
        {
            id: "core",
            platform: "core",
            title: "Core Service",
            subtitle: coreSubtitle,
            icon: "i-ph-cpu",
            metric: coreMetric,
            statusDotClass: coreDot,
            ...NODE_POSITIONS.core,
            width: TOPOLOGY_NODE_WIDTH,
            height: TOPOLOGY_NODE_HEIGHT,
            dimmed: isNodeDimmed("core", scope),
        },
        {
            id: "volume",
            platform: "core",
            title: "Persistent Volume",
            subtitle: volMount,
            icon: "i-ph-hard-drive",
            metric: volMetric,
            statusDotClass: core?.volume
                ? core.volume.usage_ratio > 0.85
                    ? "bg-amber-500"
                    : "bg-emerald-500"
                : "bg-neutral-300 dark:bg-neutral-700",
            ...NODE_POSITIONS.volume,
            width: TOPOLOGY_NODE_WIDTH,
            height: TOPOLOGY_NODE_HEIGHT,
            dimmed: isNodeDimmed("core", scope),
            ...(volRatio !== undefined
                ? { usageRatio: volRatio, usageWarning: volRatio > 0.85 }
                : {}),
        },
        {
            id: "integrations",
            platform: "shared",
            title: "External APIs",
            subtitle: "GitHub · Discord · APIs",
            icon: "i-ph-plugs-connected",
            metric:
                integrationsList.length > 0
                    ? `${activeIntegrations} / ${integrationsList.length} configured`
                    : "Loading...",
            statusDotClass: integrationsDot,
            ...NODE_POSITIONS.integrations,
            width: TOPOLOGY_NODE_WIDTH,
            height: TOPOLOGY_NODE_HEIGHT,
            dimmed: isNodeDimmed("shared", scope),
        },
    ];

    const byId = new Map<TopologyNodeId, TopologyNode>();
    for (const node of nodes) {
        byId.set(node.id, node);
    }

    const edgeSpecs: Array<{
        id: string;
        from: TopologyNodeId;
        to: TopologyNodeId;
        fromSide: TopologyPortSide;
        toSide: TopologyPortSide;
        label: string;
        dashed?: boolean;
    }> = [
        {
            id: "edge-worker",
            from: "edge",
            to: "worker",
            fromSide: "right",
            toSide: "left",
            label: "HTTPS",
        },
        {
            id: "cron-worker",
            from: "cron",
            to: "worker",
            fromSide: "right",
            toSide: "left",
            label: "Schedule",
            dashed: true,
        },
        {
            id: "worker-d1",
            from: "worker",
            to: "d1",
            fromSide: "bottom",
            toSide: "top",
            label: "DB",
        },
        {
            id: "worker-core",
            from: "worker",
            to: "core",
            fromSide: "right",
            toSide: "left",
            label: coreEdgeLabel,
        },
        {
            id: "core-volume",
            from: "core",
            to: "volume",
            fromSide: "bottom",
            toSide: "top",
            label: volMount,
        },
        {
            id: "worker-integrations",
            from: "worker",
            to: "integrations",
            fromSide: "right",
            toSide: "left",
            label: "API",
            dashed: true,
        },
    ];

    const edges: TopologyEdge[] = edgeSpecs.map((spec) => {
        const fromNode = byId.get(spec.from)!;
        const toNode = byId.get(spec.to)!;
        const geom = buildEdgeGeometry(fromNode, toNode, spec.fromSide, spec.toSide);
        return {
            ...spec,
            ...geom,
            dimmed: fromNode.dimmed || toNode.dimmed,
        };
    });

    const bounds = computeBounds(nodes);
    const activeNodes = nodes.filter((n) => !n.dimmed);
    const focusBounds = computeBounds(activeNodes.length > 0 ? activeNodes : nodes);

    return { nodes, edges, bounds, focusBounds };
}
