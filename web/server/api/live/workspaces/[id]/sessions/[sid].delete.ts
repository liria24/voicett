import { getRouterParam } from "vite-hub/server";

import {
    defineLiveApiHandler,
    parseLiveSessionId,
    parseLiveWorkspaceId,
} from "../../../../../utils/live-api";
import { requestVoicettLiveJson } from "../../../../../utils/live-delegation";

export default defineLiveApiHandler<{ deleted: boolean; session_id: string }>(
    async ({ event, env, user }) => {
        const wsId = parseLiveWorkspaceId(getRouterParam(event, "id"));
        const sid = parseLiveSessionId(getRouterParam(event, "sid"));
        return requestVoicettLiveJson<{ deleted: boolean; session_id: string }>(
            env,
            `/v1/live/workspaces/${wsId}/sessions/${sid}`,
            { sub: user.id, workspaceId: wsId, scope: "live:write" },
            { method: "DELETE" },
        );
    },
    {
        error: "live_session_delete_failed",
        message: "Unable to delete OBS session.",
    },
);
