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

export interface InviteCallbackProps {
    status: "success" | "cancelled" | "error";
    heading: string;
    message: string;
    guildName?: string;
    guildId?: string;
    guildIconUrl?: string;
    discordServerUrl?: string;
}
