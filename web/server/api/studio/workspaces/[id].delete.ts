import { getRouterParam } from "vite-hub/server";

import { defineStudioApiHandler, parseStudioWorkspaceId } from "../../../utils/studio-api";
import { requestVoicettStudioJson } from "../../../utils/studio-delegation";

export default defineStudioApiHandler<{ deleted: boolean; workspace_id: string }>(
    async ({ event, env, user }) => {
        const wsId = parseStudioWorkspaceId(getRouterParam(event, "id"));
        return requestVoicettStudioJson<{ deleted: boolean; workspace_id: string }>(
            env,
            `/v1/studio/workspaces/${wsId}`,
            { sub: user.id, workspaceId: wsId, scope: "studio:write" },
            { method: "DELETE" },
        );
    },
    {
        error: "studio_workspace_delete_failed",
        message: "Unable to delete workspace.",
    },
);
