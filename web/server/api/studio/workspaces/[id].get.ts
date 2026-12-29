import { getRouterParam } from "vite-hub/server";

import type { StudioWorkspace } from "../../../../shared/types/studio";
import { defineStudioApiHandler, parseStudioWorkspaceId } from "../../../utils/studio-api";
import { requestVoicettStudioJson } from "../../../utils/studio-delegation";

export default defineStudioApiHandler<StudioWorkspace>(
    async ({ event, env, user }) => {
        const wsId = parseStudioWorkspaceId(getRouterParam(event, "id"));
        return requestVoicettStudioJson<StudioWorkspace>(
            env,
            `/v1/studio/workspaces/${wsId}`,
            { sub: user.id, workspaceId: wsId, scope: "studio:read" },
            { method: "GET" },
        );
    },
    {
        error: "studio_workspace_get_failed",
        message: "Unable to load workspace.",
    },
);
