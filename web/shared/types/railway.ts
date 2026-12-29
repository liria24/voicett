export const COST_RANGES = ["1h", "6h", "24h", "3d", "7d", "30d"] as const;
export type CostRange = (typeof COST_RANGES)[number];

export type RailwayMetricMeasurement =
    | "CPU_USAGE"
    | "MEMORY_USAGE_GB"
    | "DISK_USAGE_GB"
    | "NETWORK_TX_GB"
    | "NETWORK_RX_GB";

export interface RailwayCostBreakdownItem {
    measurement: string;
    label: string;
    estimated_usd: number;
    current_value: number;
    unit: string;
}

export interface RailwayMetricPoint {
    ts: number;
    value: number;
}

export interface RailwayMetricSeries {
    measurement: string;
    points: RailwayMetricPoint[];
}

export interface RailwayVolumeStatus {
    id: string;
    current_size_mb: number;
    size_mb: number;
    usage_ratio: number;
}

export interface RailwayDeploymentInfo {
    id: string;
    status: string;
    created_at: string;
    region?: string;
}

export interface RailwayBillingMeta {
    plan: string | null;
    base_plan_usd: number;
    included_credit_usd: number | null;
    cycle_start: string | null;
    cycle_end: string | null;
    cycle_days: number;
    project_created_at: string | null;
    observed_hours: number;
    cycle_forecast_usd: number;
    metered_cycle_forecast_usd: number;
    metered_24h_usd?: number;
    daily_burn_24h_usd?: number;
    daily_burn_7d_usd?: number;
    observed_24h_hours?: number;
}

export interface RailwayDailyCostItem {
    day: string;
    cpu_usd: number;
    memory_usd: number;
    disk_usd: number;
    egress_usd: number;
    total_usd: number;
}

export interface RailwayCostSnapshot {
    configured: boolean;
    available: boolean;
    fetched_at: string;
    cached: boolean;
    error?: string;
    range: CostRange;
    base_plan_usd: number;
    metered_monthly_usd: number;
    metered_cycle_usd: number;
    overage_monthly_usd: number;
    overage_cycle_usd: number;
    estimated_monthly_usd: number;
    current_cycle_usd: number;
    billing?: RailwayBillingMeta;
    breakdown: RailwayCostBreakdownItem[];
    metrics: RailwayMetricSeries[];
    daily_costs?: RailwayDailyCostItem[];
    volume: RailwayVolumeStatus | null;
    latest_deployment: RailwayDeploymentInfo | null;
    deployments?: RailwayDeploymentInfo[];
}
