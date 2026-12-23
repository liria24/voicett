import { ref } from "vue";
import type { OverviewEnvelope } from "../types/dashboard";
import type { RailwayCostSnapshot } from "../types/railway";
import type {
    AdminDailyActivityResponse,
    AdminFeedbackListResponse,
    AdminGuildsResponse,
    AdminTimeSeriesResponse,
    AdminUptimeResponse,
    FeedbackFilter,
    TimeRange,
    UptimeWindow,
} from "../types/voicett";

const AUTO_REFRESH_STORAGE_KEY = "voicett:auto-refresh";

/**
 * Shared client-side SWR cache so revisited admin tabs render immediately at 0ms
 * while Void streams fresh deferred snapshots in the background.
 */
interface AdminClientCache {
    overview: OverviewEnvelope | null;
    seriesByRange: Partial<Record<TimeRange, AdminTimeSeriesResponse>>;
    guildsByRange: Partial<Record<TimeRange, AdminGuildsResponse>>;
    uptimeByWindow: Partial<Record<UptimeWindow, AdminUptimeResponse>>;
    dailyActivity: AdminDailyActivityResponse | null;
    railwayByRange: Partial<Record<"24h" | "7d", RailwayCostSnapshot>>;
    feedbackByFilter: Partial<Record<FeedbackFilter, AdminFeedbackListResponse>>;
    selectedUptimeWindow: UptimeWindow;
}

export const adminClientCache: AdminClientCache = {
    overview: null,
    seriesByRange: {},
    guildsByRange: {},
    uptimeByWindow: {},
    dailyActivity: null,
    railwayByRange: {},
    feedbackByFilter: {},
    selectedUptimeWindow: "72h",
};

const autoRefreshState = ref<boolean>(true);
let autoRefreshHydrated = false;

export function useAutoRefreshState() {
    if (!autoRefreshHydrated && typeof window !== "undefined") {
        autoRefreshHydrated = true;
        try {
            const raw = window.localStorage.getItem(AUTO_REFRESH_STORAGE_KEY);
            if (raw === "0" || raw === "false") {
                autoRefreshState.value = false;
            } else if (raw === "1" || raw === "true") {
                autoRefreshState.value = true;
            }
        } catch {
            // Ignore restricted storage environments.
        }
    }

    function setAutoRefresh(next: boolean): void {
        autoRefreshState.value = next;
        if (typeof window !== "undefined") {
            try {
                window.localStorage.setItem(AUTO_REFRESH_STORAGE_KEY, next ? "1" : "0");
            } catch {
                // Ignore restricted storage environments.
            }
        }
    }

    return {
        autoRefresh: autoRefreshState,
        setAutoRefresh,
    };
}
