import { HTTPError } from "vite-hub/server";

import { defineAdminApiHandler } from "../../../utils/admin-api";
import {
    fetchRailwayLogsSnapshot,
    normalizeInfraLogType,
    normalizeLogFilter,
    normalizeLogLimit,
    normalizeOptionalIsoDate,
    validateDeploymentId,
    verifyRailwayDeploymentOwnership,
} from "../../../utils/infra/railway-infra";

export default defineAdminApiHandler<Response>(
    async ({ env, query }) => {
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
                // Return 404 (not 403) to avoid cross-project existence oracle and auth-403 collision.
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
        const limit = normalizeLogLimit(query.get("limit"));
        const filter = normalizeLogFilter(query.get("filter"));
        const startDate = normalizeOptionalIsoDate(query.get("startDate"));
        const endDate = normalizeOptionalIsoDate(query.get("endDate"));
        const beforeDate = normalizeOptionalIsoDate(query.get("beforeDate"));
        const afterDate = normalizeOptionalIsoDate(query.get("afterDate"));

        const payload = await fetchRailwayLogsSnapshot(env, {
            deploymentId,
            type,
            limit,
            filter,
            startDate,
            endDate,
            beforeDate,
            afterDate,
        });

        // Return a raw Response so logs bypass weak ETag hashing and never cache on disk.
        return new Response(JSON.stringify(payload), {
            status: 200,
            headers: {
                "Content-Type": "application/json; charset=utf-8",
                "Cache-Control": "private, no-store",
            },
        });
    },
    {
        error: "infra_logs_failed",
        message: "Failed to load Railway deployment logs.",
    },
);
