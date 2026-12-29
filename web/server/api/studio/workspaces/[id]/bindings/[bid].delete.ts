import { getRouterParam } from "vite-hub/server";

import { requirePositiveSafeInt } from "../../../../../utils/admin-api";
import { defineStudioApiHandler, parseStudioWorkspaceId } from "../../../../../utils/studio-api";
import { requestVoicettStudioJson } from "../../../../../utils/studio-delegation";

export default defineStudioApiHandler<{ deleted: boolean; binding_id: number }>(
    async ({ event, env, user }) => {
        const wsId = parseStudioWorkspaceId(getRouterParam(event, "id"));
        const bid = requirePositiveSafeInt(
            getRouterParam(event, "bid"),
            "invalid_binding_id",
            "Binding ID must be a positive integer.",
        );
        return requestVoicettStudioJson<{ deleted: boolean; binding_id: number }>(
            env,
            `/v1/studio/workspaces/${wsId}/bindings/${bid}`,
            { sub: user.id, workspaceId: wsId, scope: "studio:write" },
            { method: "DELETE" },
        );
    },
    {
        error: "studio_binding_delete_failed",
        message: "Unable to delete workspace binding.",
    },
);
