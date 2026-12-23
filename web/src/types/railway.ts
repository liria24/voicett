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

export interface RailwayCostSnapshot {
    configured: boolean;
    available: boolean;
    fetched_at: string;
    cached: boolean;
    error?: string;
    range: "24h" | "7d";
    estimated_monthly_usd: number;
    current_cycle_usd: number;
    breakdown: RailwayCostBreakdownItem[];
    metrics: RailwayMetricSeries[];
    volume: RailwayVolumeStatus | null;
    latest_deployment: RailwayDeploymentInfo | null;
}
