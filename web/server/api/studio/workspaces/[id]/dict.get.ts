import { getRouterParam } from "vite-hub/server";

import type { StudioDictEntry } from "../../../../../shared/types/studio";
import { defineStudioApiHandler, parseStudioWorkspaceId } from "../../../../utils/studio-api";
import { requestVoicettStudioJson } from "../../../../utils/studio-delegation";

export default defineStudioApiHandler<{ entries: StudioDictEntry[] }>(
    async ({ event, env, user }) => {
        const wsId = parseStudioWorkspaceId(getRouterParam(event, "id"));
        return requestVoicettStudioJson<{ entries: StudioDictEntry[] }>(
            env,
            `/v1/studio/workspaces/${wsId}/dict`,
            { sub: user.id, workspaceId: wsId, scope: "studio:read" },
            { method: "GET" },
        );
    },
    {
        error: "studio_dict_list_failed",
        message: "Unable to load reading dictionary.",
    },
);
