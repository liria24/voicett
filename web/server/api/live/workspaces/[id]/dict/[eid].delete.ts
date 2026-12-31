import { getRouterParam } from "vite-hub/server";

import { requirePositiveSafeInt } from "../../../../../utils/admin-api";
import { defineLiveApiHandler, parseLiveWorkspaceId } from "../../../../../utils/live-api";
import { requestVoicettLiveJson } from "../../../../../utils/live-delegation";

export default defineLiveApiHandler<{ deleted: boolean; entry_id: number }>(
    async ({ event, env, user }) => {
        const wsId = parseLiveWorkspaceId(getRouterParam(event, "id"));
        const eid = requirePositiveSafeInt(
            getRouterParam(event, "eid"),
            "invalid_entry_id",
            "Dictionary entry ID must be a positive integer.",
        );
        return requestVoicettLiveJson<{ deleted: boolean; entry_id: number }>(
            env,
            `/v1/live/workspaces/${wsId}/dict/${eid}`,
            { sub: user.id, workspaceId: wsId, scope: "live:write" },
            { method: "DELETE" },
        );
    },
    {
        error: "live_dict_delete_failed",
        message: "Unable to delete dictionary entry.",
    },
);
