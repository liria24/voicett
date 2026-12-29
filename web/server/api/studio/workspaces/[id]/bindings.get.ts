import { getRouterParam } from "vite-hub/server";

import type { StudioBinding } from "../../../../../shared/types/studio";
import { defineStudioApiHandler, parseStudioWorkspaceId } from "../../../../utils/studio-api";
import { requestVoicettStudioJson } from "../../../../utils/studio-delegation";

export default defineStudioApiHandler<{ bindings: StudioBinding[] }>(
    async ({ event, env, user }) => {
        const wsId = parseStudioWorkspaceId(getRouterParam(event, "id"));
        return requestVoicettStudioJson<{ bindings: StudioBinding[] }>(
            env,
            `/v1/studio/workspaces/${wsId}/bindings`,
            { sub: user.id, workspaceId: wsId, scope: "studio:read" },
            { method: "GET" },
        );
    },
    {
        error: "studio_bindings_list_failed",
        message: "Unable to list workspace bindings.",
    },
);
