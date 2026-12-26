import type { CostRange } from "./railway";

export type CloudflareWorkersPlan = "paid" | "free";

export interface CloudflareCostBreakdownItem {
    key: string;
    label: string;
    current_value: number;
    display_usage: string;
    included_quota: string;
    estimated_usd: number;
    usage_ratio?: number;
}

export interface CloudflareMetricPoint {
    ts: number;
    requests: number;
    errors: number;
    cpu_p50_ms: number;
    cpu_p99_ms?: number;
}

export interface CloudflareDeploymentInfo {
    id: string;
    created_at: string;
    source?: string;
    triggered_by?: string;
    version_id?: string;
}

export interface CloudflareD1Stats {
    database_size_bytes: number;
    storage_limit_bytes: number;
    usage_ratio: number;
    read_queries: number;
    write_queries: number;
    rows_read: number;
    rows_written: number;
}

export interface CloudflareWorkerSummary {
    requests: number;
    errors: number;
    subrequests: number;
    cpu_p25_ms?: number;
    cpu_p50_ms: number;
    cpu_p75_ms?: number;
    cpu_p90_ms?: number;
    cpu_p99_ms: number;
    cpu_p999_ms?: number;
    estimated_cpu_mean_ms?: number;
}

export interface CloudflareBillingWindow {
    start: string;
    end: string;
    observed_hours: number;
}

export interface CloudflareCostSnapshot {
    configured: boolean;
    available: boolean;
    fetched_at: string;
    cached: boolean;
    error?: string;
    range: CostRange;
    plan: CloudflareWorkersPlan;
    script_name: string;
    estimated_monthly_usd: number;
    current_cycle_usd: number;
    base_plan_usd: number;
    overage_monthly_usd: number;
    overage_cycle_usd: number;
    billing_window?: CloudflareBillingWindow;
    breakdown: CloudflareCostBreakdownItem[];
    worker_summary: CloudflareWorkerSummary | null;
    d1: CloudflareD1Stats | null;
    metrics: CloudflareMetricPoint[];
    deployments: CloudflareDeploymentInfo[];
    latest_deployment: CloudflareDeploymentInfo | null;
}
