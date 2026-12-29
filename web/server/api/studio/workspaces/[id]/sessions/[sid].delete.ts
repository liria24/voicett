import { getRouterParam } from "vite-hub/server";

import {
    defineStudioApiHandler,
    parseStudioSessionId,
    parseStudioWorkspaceId,
} from "../../../../../utils/studio-api";
import { requestVoicettStudioJson } from "../../../../../utils/studio-delegation";

export default defineStudioApiHandler<{ deleted: boolean; session_id: string }>(
    async ({ event, env, user }) => {
        const wsId = parseStudioWorkspaceId(getRouterParam(event, "id"));
        const sid = parseStudioSessionId(getRouterParam(event, "sid"));
        return requestVoicettStudioJson<{ deleted: boolean; session_id: string }>(
            env,
            `/v1/studio/workspaces/${wsId}/sessions/${sid}`,
            { sub: user.id, workspaceId: wsId, scope: "studio:write" },
            { method: "DELETE" },
        );
    },
    {
        error: "studio_session_delete_failed",
        message: "Unable to delete OBS session.",
    },
);
