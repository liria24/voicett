import { getRouterParam } from "vite-hub/server";

import type { StudioWorkspaceStatus } from "../../../../../shared/types/studio";
import { defineStudioApiHandler, parseStudioWorkspaceId } from "../../../../utils/studio-api";
import { requestVoicettStudioJson } from "../../../../utils/studio-delegation";

export default defineStudioApiHandler<StudioWorkspaceStatus>(
    async ({ event, env, user }) => {
        const wsId = parseStudioWorkspaceId(getRouterParam(event, "id"));
        return requestVoicettStudioJson<StudioWorkspaceStatus>(
            env,
            `/v1/studio/workspaces/${wsId}/status`,
            { sub: user.id, workspaceId: wsId, scope: "studio:read" },
            { method: "GET" },
        );
    },
    {
        error: "studio_status_failed",
        message: "Unable to load live status.",
    },
);
