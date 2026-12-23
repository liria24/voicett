import type { AdminOverviewResponse, HealthResponse } from "./voicett";

export interface OwnerProfile {
    id: string;
    discordId: string;
    name: string;
    image: string | null;
}

export interface AdminSharedData {
    owner?: OwnerProfile;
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

declare module "void" {
    interface CloudContextVariables {
        shared: AdminSharedData;
    }
}
