import { createAdminHttpError, defineAdminApiHandler } from "../../../../utils/admin-api";
import { requireOwnedRailwayDeploymentId } from "../../../../utils/railway/infra-snapshot";
import {
    normalizeInfraLogType,
    normalizeLogFilter,
    normalizeOptionalIsoDate,
    validateDeploymentId,
} from "../../../../utils/railway/logs-snapshot";
import { createRailwayLogSseResponse } from "../../../../utils/railway/logs-stream";

export default defineAdminApiHandler<Response>(
    async ({ event, env, query }) => {
        const deploymentId = await requireOwnedRailwayDeploymentId(
            env,
            query.get("deploymentId"),
            validateDeploymentId,
            createAdminHttpError,
        );

        return createRailwayLogSseResponse(env, {
            deploymentId,
            type: normalizeInfraLogType(query.get("type")),
            filter: normalizeLogFilter(query.get("filter")),
            since: normalizeOptionalIsoDate(query.get("since")),
            requestSignal: event.req.signal,
        });
    },
    {
        error: "infra_stream_failed",
        message: "Failed to open live log stream.",
    },
);
