import { getRouterParam } from "vite-hub/server";

import { requirePositiveSafeInt } from "../../../../../utils/admin-api";
import { defineStudioApiHandler, parseStudioWorkspaceId } from "../../../../../utils/studio-api";
import { requestVoicettStudioJson } from "../../../../../utils/studio-delegation";

export default defineStudioApiHandler<{ deleted: boolean; entry_id: number }>(
    async ({ event, env, user }) => {
        const wsId = parseStudioWorkspaceId(getRouterParam(event, "id"));
        const eid = requirePositiveSafeInt(
            getRouterParam(event, "eid"),
            "invalid_entry_id",
            "Dictionary entry ID must be a positive integer.",
        );
        return requestVoicettStudioJson<{ deleted: boolean; entry_id: number }>(
            env,
            `/v1/studio/workspaces/${wsId}/dict/${eid}`,
            { sub: user.id, workspaceId: wsId, scope: "studio:write" },
            { method: "DELETE" },
        );
    },
    {
        error: "studio_dict_delete_failed",
        message: "Unable to delete dictionary entry.",
    },
);
