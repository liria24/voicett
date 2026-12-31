import { getRouterParam } from "vite-hub/server";

import type { LiveWorkspace } from "../../../../shared/types/live";
import { defineLiveApiHandler, parseLiveWorkspaceId } from "../../../utils/live-api";
import { requestVoicettLiveJson } from "../../../utils/live-delegation";

export default defineLiveApiHandler<LiveWorkspace>(
    async ({ event, env, user }) => {
        const wsId = parseLiveWorkspaceId(getRouterParam(event, "id"));
        return requestVoicettLiveJson<LiveWorkspace>(
            env,
            `/v1/live/workspaces/${wsId}`,
            { sub: user.id, workspaceId: wsId, scope: "live:read" },
            { method: "GET" },
        );
    },
    {
        error: "live_workspace_get_failed",
        message: "Unable to load workspace.",
    },
);
