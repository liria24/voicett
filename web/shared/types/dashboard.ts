import type { AdminOverviewResponse, HealthResponse } from "./voicett";

export interface OwnerProfile {
    id: string;
    discordId: string;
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

export interface ChartSeries {
    id: string;
    label: string;
    color: string;
    values: Array<number | null>;
    fill?: boolean;
    dashed?: boolean;
    yAxis?: "left" | "right";
    unit?: string;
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

export interface AdminNavBadgesResponse {
    timestamp: string;
    feedback_open: number | null;
    security_open: number | null;
    security_open_high_plus: number | null;
}
