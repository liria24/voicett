import { getRouterParam } from "vite-hub/server";

import type { StudioWorkspace } from "../../../../shared/types/studio";
import { readJsonObjectBody } from "../../../utils/admin-api";
import { defineStudioApiHandler, parseStudioWorkspaceId } from "../../../utils/studio-api";
import { requestVoicettStudioJson } from "../../../utils/studio-delegation";

export default defineStudioApiHandler<StudioWorkspace>(
    async ({ event, env, user }) => {
        const wsId = parseStudioWorkspaceId(getRouterParam(event, "id"));
        const body = await readJsonObjectBody(event);
        return requestVoicettStudioJson<StudioWorkspace>(
            env,
            `/v1/studio/workspaces/${wsId}`,
            { sub: user.id, workspaceId: wsId, scope: "studio:write" },
            { method: "PATCH", body },
        );
    },
    {
        error: "studio_workspace_update_failed",
        message: "Unable to update workspace settings.",
    },
);
