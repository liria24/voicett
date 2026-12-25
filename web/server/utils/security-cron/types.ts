import type { GoAdminSecurityResponse } from "../../../shared/types/security";
import type {
    SourceControlPackagesSnapshot,
    SourceControlSnapshot,
} from "../../../shared/types/source-control";
import type { EnvRecord } from "../env";
import type { ReportEventMeta, SecurityIncidentInput } from "../security-store";
import type { RunUptimeCronResult } from "../uptime-monitor";
import type { FetchLike } from "../voicett/transport";

export const GO_POLL_INTERVAL_SEC = 5 * 60;
export const INFRA_CHECK_INTERVAL_SEC = 15 * 60;
export const SC_CHECK_INTERVAL_SEC = 30 * 60;
export const RESTART_LOOP_WINDOW_SEC = 30 * 60;
export const RESTART_LOOP_THRESHOLD = 3;
export const MAX_NOTIFICATIONS_PER_TICK = 5;

export interface RunSecurityCronOptions {
    scheduledTimeMs?: number;
    nowFn?: () => number;
    uptimeResult?: RunUptimeCronResult;
    fetchImpl?: FetchLike;
    waitUntil?: (promise: Promise<unknown>) => void;
    botSecurityLoader?: (env: EnvRecord) => Promise<GoAdminSecurityResponse>;
    sourceControlSnapshot?: SourceControlSnapshot;
    packagesSnapshot?: SourceControlPackagesSnapshot;
}

export interface RunSecurityCronResult {
    ran: boolean;
    skipped?: "no_db";
    incidentsTriggered: number;
    incidentsResolved: number;
}

export type TriggerFn = (input: SecurityIncidentInput, eventMeta: ReportEventMeta) => Promise<void>;
