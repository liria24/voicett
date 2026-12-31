import { getRouterParam } from "vite-hub/server";

import type { LiveWorkspaceStatus } from "../../../../../shared/types/live";
import { defineLiveApiHandler, parseLiveWorkspaceId } from "../../../../utils/live-api";
import { requestVoicettLiveJson } from "../../../../utils/live-delegation";

export default defineLiveApiHandler<LiveWorkspaceStatus>(
    async ({ event, env, user }) => {
        const wsId = parseLiveWorkspaceId(getRouterParam(event, "id"));
        return requestVoicettLiveJson<LiveWorkspaceStatus>(
            env,
            `/v1/live/workspaces/${wsId}/status`,
            { sub: user.id, workspaceId: wsId, scope: "live:read" },
            { method: "GET" },
        );
    },
    {
        error: "live_status_failed",
        message: "Unable to load live status.",
    },
);
