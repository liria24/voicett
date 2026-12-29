import { getRouterParam } from "vite-hub/server";

import type { StudioSession } from "../../../../../shared/types/studio";
import { defineStudioApiHandler, parseStudioWorkspaceId } from "../../../../utils/studio-api";
import { requestVoicettStudioJson } from "../../../../utils/studio-delegation";

export default defineStudioApiHandler<{ sessions: StudioSession[] }>(
    async ({ event, env, user }) => {
        const wsId = parseStudioWorkspaceId(getRouterParam(event, "id"));
        return requestVoicettStudioJson<{ sessions: StudioSession[] }>(
            env,
            `/v1/studio/workspaces/${wsId}/sessions`,
            { sub: user.id, workspaceId: wsId, scope: "studio:read" },
            { method: "GET" },
        );
    },
    {
        error: "studio_sessions_list_failed",
        message: "Unable to list OBS sessions.",
    },
);
