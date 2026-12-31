import { getRouterParam } from "vite-hub/server";

import type { LiveSession } from "../../../../../shared/types/live";
import { readJsonObjectBody } from "../../../../utils/admin-api";
import { defineLiveApiHandler, parseLiveWorkspaceId } from "../../../../utils/live-api";
import { requestVoicettLiveJson } from "../../../../utils/live-delegation";

export default defineLiveApiHandler<LiveSession>(
    async ({ event, env, user }) => {
        const wsId = parseLiveWorkspaceId(getRouterParam(event, "id"));
        const body = await readJsonObjectBody(event);
        return requestVoicettLiveJson<LiveSession>(
            env,
            `/v1/live/workspaces/${wsId}/sessions`,
            { sub: user.id, workspaceId: wsId, scope: "live:write" },
            { method: "POST", body },
        );
    },
    {
        error: "live_session_create_failed",
        message: "Unable to create OBS session.",
    },
);
