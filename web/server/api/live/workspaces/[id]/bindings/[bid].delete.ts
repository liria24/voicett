import { getRouterParam } from "vite-hub/server";

import { requirePositiveSafeInt } from "../../../../../utils/admin-api";
import { defineLiveApiHandler, parseLiveWorkspaceId } from "../../../../../utils/live-api";
import { requestVoicettLiveJson } from "../../../../../utils/live-delegation";

export default defineLiveApiHandler<{ deleted: boolean; binding_id: number }>(
    async ({ event, env, user }) => {
        const wsId = parseLiveWorkspaceId(getRouterParam(event, "id"));
        const bid = requirePositiveSafeInt(
            getRouterParam(event, "bid"),
            "invalid_binding_id",
            "Binding ID must be a positive integer.",
        );
        return requestVoicettLiveJson<{ deleted: boolean; binding_id: number }>(
            env,
            `/v1/live/workspaces/${wsId}/bindings/${bid}`,
            { sub: user.id, workspaceId: wsId, scope: "live:write" },
            { method: "DELETE" },
        );
    },
    {
        error: "live_binding_delete_failed",
        message: "Unable to delete workspace binding.",
    },
);
