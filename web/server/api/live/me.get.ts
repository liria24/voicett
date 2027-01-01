import type { LiveMeResponse } from "../../../shared/types/live";
import { defineLiveApiHandler, loadLiveProfile } from "../../utils/live-api";

export default defineLiveApiHandler<LiveMeResponse>(
    async ({ env, user }) => loadLiveProfile(env, user),
    {
        error: "live_me_failed",
        message: "Unable to load live profile.",
    },
);
