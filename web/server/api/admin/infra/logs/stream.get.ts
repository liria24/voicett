import { HTTPError } from "vite-hub/server";

import { defineAdminApiHandler } from "../../../../utils/admin-api";
import {
    createRailwayLogSseResponse,
    normalizeInfraLogType,
    normalizeLogFilter,
    normalizeOptionalIsoDate,
    validateDeploymentId,
    verifyRailwayDeploymentOwnership,
} from "../../../../utils/infra/railway-infra";

export default defineAdminApiHandler<Response>(
    async ({ event, env, query }) => {
        const deploymentId = validateDeploymentId(query.get("deploymentId"));
        if (!deploymentId) {
            throw new HTTPError({
                status: 400,
                message: "A valid deploymentId is required.",
                data: {
                    error: "invalid_deployment_id",
                    message: "A valid deploymentId is required.",
                },
            });
        }

        const ownership = await verifyRailwayDeploymentOwnership(env, deploymentId);
        if (!ownership.ok) {
            if (ownership.reason === "unconfigured") {
                throw new HTTPError({
                    status: 503,
                    message: "Railway API is not configured.",
                    data: {
                        error: "railway_unconfigured",
                        message: "Railway API is not configured.",
                    },
                });
            }
            if (ownership.reason === "forbidden") {
                throw new HTTPError({
                    status: 404,
                    message: "Deployment was not found for the configured Railway service.",
                    data: {
                        error: "deployment_not_found",
                        message: "Deployment was not found for the configured Railway service.",
                    },
                });
            }
            throw new HTTPError({
                status: 502,
                message: "Unable to verify Railway deployment ownership.",
                data: {
                    error: "deployment_check_failed",
                    message: "Unable to verify Railway deployment ownership.",
                },
            });
        }

        const type = normalizeInfraLogType(query.get("type"));
        const filter = normalizeLogFilter(query.get("filter"));
        const since = normalizeOptionalIsoDate(query.get("since"));

        return createRailwayLogSseResponse(env, {
            deploymentId,
            type,
            filter,
            since,
            requestSignal: event.req.signal,
        });
    },
    {
        error: "infra_stream_failed",
        message: "Failed to open live log stream.",
    },
);
