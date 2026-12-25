import type {
    CloudflareD1Stats,
    CloudflareDeploymentInfo,
    CloudflareWorkerSummary,
    CloudflareWorkersPlan,
} from "./cloudflare";

export type InfraScope = "all" | "core" | "web";
export type InfraWorkspaceTab = "resources" | "logs" | "deployments";
export type InfraLogType = "runtime" | "build" | "http";
export type InfraLogLevel = "error" | "warn" | "info" | "debug";
export type InfraHttpStatusClass = "all" | "2xx" | "3xx" | "4xx" | "5xx";

export interface RailwayDomainEntry {
    id: string;
    domain: string;
    target_port: number | null;
    sync_status: string | null;
    custom: boolean;
}

export interface RailwayDeploymentInstanceInfo {
    id: string;
    region: string | null;
    status: string;
}

export interface RailwayDeploymentDetail {
    id: string;
    status: string;
    created_at: string;
    updated_at: string | null;
    static_url: string | null;
    commit_hash: string | null;
    commit_message: string | null;
    commit_author: string | null;
    branch: string | null;
    repo: string | null;
    commit_url: string | null;
    reason: string | null;
    creator_name: string | null;
    instances: RailwayDeploymentInstanceInfo[];
}

export interface RailwayServiceConfig {
    id: string;
    service_name: string;
    region: string | null;
    builder: string | null;
    dockerfile_path: string | null;
    build_command: string | null;
    start_command: string | null;
    root_directory: string | null;
    watch_patterns: string[];
    healthcheck_path: string | null;
    healthcheck_timeout: number | null;
    draining_seconds: number | null;
    overlap_seconds: number | null;
    sleep_application: boolean | null;
    restart_policy_type: string | null;
    restart_policy_max_retries: number | null;
    uses_config_as_code: boolean;
    railway_config_file: string | null;
    source_repo: string | null;
    source_image: string | null;
    configured_replicas: number | null;
    configured_regions: string[];
    running_instances: RailwayDeploymentInstanceInfo[];
    domains: RailwayDomainEntry[];
}

export interface RailwayVolumeDetail {
    id: string;
    name: string | null;
    mount_path: string | null;
    region: string | null;
    state: string | null;
    current_size_mb: number;
    size_mb: number;
    usage_ratio: number;
}

export interface RailwayEnvKeysSnapshot {
    available: boolean;
    error?: string;
    total_count: number;
    keys: string[];
}

export interface RailwayInfraSnapshot {
    configured: boolean;
    available: boolean;
    fetched_at: string;
    cached: boolean;
    error?: string;
    project_id: string | null;
    environment_id: string | null;
    service_id: string | null;
    dashboard_url: string | null;
    service: RailwayServiceConfig | null;
    volume: RailwayVolumeDetail | null;
    volume_error?: string;
    latest_deployment: RailwayDeploymentDetail | null;
    deployments: RailwayDeploymentDetail[];
    env_keys: RailwayEnvKeysSnapshot;
}

export interface CloudflareWorkerBindingSummary {
    name: string;
    type: string;
    detail?: string;
}

export interface CloudflareIntegrationStatus {
    id: string;
    label: string;
    configured: boolean;
    detail?: string;
}

export interface CloudflareInfraSnapshot {
    configured: boolean;
    available: boolean;
    fetched_at: string;
    cached: boolean;
    error?: string;
    account_id: string | null;
    script_name: string;
    plan: CloudflareWorkersPlan;
    dashboard_url: string | null;
    settings_available: boolean;
    settings_error?: string;
    compatibility_date: string | null;
    compatibility_flags: string[];
    placement_mode: string | null;
    cron_schedules: string[];
    bindings: CloudflareWorkerBindingSummary[];
    worker_summary: CloudflareWorkerSummary | null;
    d1: CloudflareD1Stats | null;
    latest_deployment: CloudflareDeploymentInfo | null;
    deployments: CloudflareDeploymentInfo[];
    integrations: CloudflareIntegrationStatus[];
}

export interface InfraSnapshot {
    fetched_at: string;
    core: RailwayInfraSnapshot;
    web: CloudflareInfraSnapshot;
}

export interface InfraLogAttribute {
    key: string;
    value: string;
}

export interface InfraLogEntry {
    id: string;
    timestamp: string;
    level: InfraLogLevel;
    message: string;
    attributes: InfraLogAttribute[];
}

export interface InfraHttpLogEntry {
    id: string;
    timestamp: string;
    request_id: string;
    method: string;
    path: string;
    host: string | null;
    http_status: number;
    status_class: Exclude<InfraHttpStatusClass, "all"> | "other";
    total_duration_ms: number | null;
    upstream_duration_ms: number | null;
    tx_bytes: number | null;
    rx_bytes: number | null;
    edge_region: string | null;
    src_ip: string | null;
    client_ua: string | null;
    upstream_errors: string | null;
    response_details: string | null;
}

export interface InfraLogsResponse {
    deployment_id: string;
    type: InfraLogType;
    fetched_at: string;
    filter: string;
    entries: InfraLogEntry[];
    http_entries: InfraHttpLogEntry[];
    cursor: string | null;
    error?: string;
}

export type InfraLogStreamMode = "idle" | "connecting" | "sse" | "polling";

export interface InfraLogSseReadyPayload {
    mode: "ws";
    deployment_id: string;
    type: InfraLogType;
}

export interface InfraLogSseLogsPayload {
    entries?: InfraLogEntry[];
    http_entries?: InfraHttpLogEntry[];
    cursor: string | null;
}

export interface InfraLogSseReconnectPayload {
    reason: string;
    cursor: string | null;
}

export interface InfraLogSseErrorPayload {
    message: string;
    fallback?: "poll";
}
