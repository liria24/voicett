import { getRouterParam } from "vite-hub/server";

import type { LiveSession } from "../../../../../../shared/types/live";
import { readJsonObjectBody } from "../../../../../utils/admin-api";
import {
    defineLiveApiHandler,
    parseLiveSessionId,
    parseLiveWorkspaceId,
} from "../../../../../utils/live-api";
import { requestVoicettLiveJson } from "../../../../../utils/live-delegation";

export default defineLiveApiHandler<LiveSession>(
    async ({ event, env, user }) => {
        const wsId = parseLiveWorkspaceId(getRouterParam(event, "id"));
        const sid = parseLiveSessionId(getRouterParam(event, "sid"));
        const body = await readJsonObjectBody(event);
        return requestVoicettLiveJson<LiveSession>(
            env,
            `/v1/live/workspaces/${wsId}/sessions/${sid}`,
            { sub: user.id, workspaceId: wsId, scope: "live:write" },
            { method: "PATCH", body },
        );
    },
    {
        error: "live_session_update_failed",
        message: "Unable to update OBS session.",
    },
);
