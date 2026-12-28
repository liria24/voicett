import { createAdminHttpError, defineAdminApiHandler } from "../../../utils/admin-api";
import { requireOwnedRailwayDeploymentId } from "../../../utils/railway/infra-snapshot";
import {
    fetchRailwayLogsSnapshot,
    normalizeInfraLogType,
    normalizeLogFilter,
    normalizeLogLimit,
    normalizeOptionalIsoDate,
    validateDeploymentId,
} from "../../../utils/railway/logs-snapshot";

export default defineAdminApiHandler<Response>(
    async ({ env, query }) => {
        const deploymentId = await requireOwnedRailwayDeploymentId(
            env,
            query.get("deploymentId"),
            validateDeploymentId,
            createAdminHttpError,
        );

        const payload = await fetchRailwayLogsSnapshot(env, {
            deploymentId,
            type: normalizeInfraLogType(query.get("type")),
            limit: normalizeLogLimit(query.get("limit")),
            filter: normalizeLogFilter(query.get("filter")),
            startDate: normalizeOptionalIsoDate(query.get("startDate")),
            endDate: normalizeOptionalIsoDate(query.get("endDate")),
            beforeDate: normalizeOptionalIsoDate(query.get("beforeDate")),
            afterDate: normalizeOptionalIsoDate(query.get("afterDate")),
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
