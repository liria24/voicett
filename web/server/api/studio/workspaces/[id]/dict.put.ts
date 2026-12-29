import { getRouterParam } from "vite-hub/server";

import type { StudioDictEntry } from "../../../../../shared/types/studio";
import { readJsonObjectBody } from "../../../../utils/admin-api";
import { defineStudioApiHandler, parseStudioWorkspaceId } from "../../../../utils/studio-api";
import { requestVoicettStudioJson } from "../../../../utils/studio-delegation";

export default defineStudioApiHandler<StudioDictEntry>(
    async ({ event, env, user }) => {
        const wsId = parseStudioWorkspaceId(getRouterParam(event, "id"));
        const body = await readJsonObjectBody(event);
        return requestVoicettStudioJson<StudioDictEntry>(
            env,
            `/v1/studio/workspaces/${wsId}/dict`,
            { sub: user.id, workspaceId: wsId, scope: "studio:write" },
            { method: "PUT", body },
        );
    },
    {
        error: "studio_dict_save_failed",
        message: "Unable to save dictionary entry.",
    },
);
