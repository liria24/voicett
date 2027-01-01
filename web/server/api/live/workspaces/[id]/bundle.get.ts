import { getRouterParam } from "vite-hub/server";

import type { LiveWorkspaceBundle } from "../../../../../shared/types/live";
import {
    defineLiveApiHandler,
    loadLiveWorkspaceBundle,
    parseLiveWorkspaceId,
} from "../../../../utils/live-api";

export default defineLiveApiHandler<LiveWorkspaceBundle>(
    async ({ event, env, user }) => {
        const wsId = parseLiveWorkspaceId(getRouterParam(event, "id"));
        return loadLiveWorkspaceBundle(env, user.id, wsId);
    },
    {
        error: "live_workspace_bundle_failed",
        message: "Unable to load workspace details.",
    },
);
