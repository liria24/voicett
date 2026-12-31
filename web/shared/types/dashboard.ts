import type { AdminOverviewResponse, HealthResponse } from "./voicett";

export interface OwnerProfile {
    id: string;
    discordId: string;
    discordUsername?: string | null;
    name: string;
    image: string | null;
}

export interface OverviewEnvelope {
    online: boolean;
    latency_ms: number;
    checked_at: string;
    error?: string;
    health: HealthResponse | null;
    overview: AdminOverviewResponse | null;
}

export type InviteCallbackCode =
    | "added"
    | "cancelled"
    | "oauth_error"
    | "session_expired"
    | "missing_code";

export interface InviteCallbackProps {
    status: "success" | "cancelled" | "error";
    code?: InviteCallbackCode;
    heading: string;
    message: string;
    guildName?: string;
    guildId?: string;
    guildIconUrl?: string;
    discordServerUrl?: string;
}

export type ChartKpiTone = "default" | "ok" | "warn" | "error";

export interface ChartKpiItem {
    id: string;
    label: string;
    value: string;
    sub?: string;
    dotColor?: string;
    tone?: ChartKpiTone;
}

export interface ChartReferenceLine {
    id: string;
    value: number;
    label?: string;
    color?: string;
    labelColor?: string;
    yAxis?: "left" | "right";
}

export interface ChartPointHighlight {
    id: string;
    x: number;
    y: number;
    color: string;
    yAxis?: "left" | "right";
}

export interface ChartTooltipNote {
    label?: string;
    value: string;
    dotColor?: string;
    tone?: ChartKpiTone;
}

export interface ChartSeries {
    id: string;
    label: string;
    color: string;
    values: Array<number | null>;
    fill?: boolean;
    dashed?: boolean;
    yAxis?: "left" | "right";
    unit?: string;
    unitPrefix?: string;
    legendDetail?: string;
}

export interface StackedBarSeries {
    id: string;
    label: string;
    color: string;
    values: number[];
}

export interface ChartVerticalMarker {
    id: string;
    x: number;
    label: string;
    detail?: string;
}

export interface SegmentedOption<V extends string = string> {
    value: V;
    label: string;
    count?: number | string | null;
    dotClass?: string;
}

export interface AdminTabItem<V extends string = string> {
    id: V;
    label: string;
    count?: number | string | null;
    dotClass?: string;
}

export interface AdminNavBadgesResponse {
    timestamp: string;
    feedback_open: number | null;
    security_open: number | null;
    security_open_high_plus: number | null;
    daily_burn_usd: number | null;
}
