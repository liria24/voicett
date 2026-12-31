import { getRouterParam } from "vite-hub/server";

import type { LiveSession } from "../../../../../shared/types/live";
import { defineLiveApiHandler, parseLiveWorkspaceId } from "../../../../utils/live-api";
import { requestVoicettLiveJson } from "../../../../utils/live-delegation";

export default defineLiveApiHandler<{ sessions: LiveSession[] }>(
    async ({ event, env, user }) => {
        const wsId = parseLiveWorkspaceId(getRouterParam(event, "id"));
        return requestVoicettLiveJson<{ sessions: LiveSession[] }>(
            env,
            `/v1/live/workspaces/${wsId}/sessions`,
            { sub: user.id, workspaceId: wsId, scope: "live:read" },
            { method: "GET" },
        );
    },
    {
        error: "live_sessions_list_failed",
        message: "Unable to list OBS sessions.",
    },
);
