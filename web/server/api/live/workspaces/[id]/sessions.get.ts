import { getRouterParam } from "vite-hub/server";

import type { LiveSession } from "../../../../../shared/types/live";
import {
    defineLiveApiHandler,
    parseLiveWorkspaceId,
    stripObsTokensFromSessions,
} from "../../../../utils/live-api";
import { requestVoicettLiveJson } from "../../../../utils/live-delegation";

export default defineLiveApiHandler<{ sessions: LiveSession[] }>(
    async ({ event, env, user }) => {
        const wsId = parseLiveWorkspaceId(getRouterParam(event, "id"));
        const res = await requestVoicettLiveJson<{ sessions: LiveSession[] }>(
            env,
            `/v1/live/workspaces/${wsId}/sessions`,
            { sub: user.id, workspaceId: wsId, scope: "live:read" },
            { method: "GET" },
        );
        return {
            sessions: stripObsTokensFromSessions(res.sessions),
        };
    },
    {
        error: "live_sessions_list_failed",
        message: "Unable to list OBS sessions.",
    },
);
