import type { InfraLogLevel } from "~~/shared/types/infra";

export function deploymentStatusDotClass(status: string | null | undefined): string {
    switch ((status ?? "").toUpperCase()) {
        case "SUCCESS":
        case "ACTIVE":
        case "RUNNING":
            return "bg-emerald-500";
        case "DEPLOYING":
        case "BUILDING":
        case "INITIALIZING":
        case "QUEUED":
        case "WAITING":
            return "bg-amber-500";
        case "FAILED":
        case "CRASHED":
            return "bg-rose-500";
        default:
            return "bg-neutral-300 dark:bg-neutral-700";
    }
}

export function isDeploymentActiveOrPending(status: string | null | undefined): boolean {
    switch ((status ?? "").toUpperCase()) {
        case "SUCCESS":
        case "DEPLOYING":
        case "BUILDING":
        case "INITIALIZING":
        case "QUEUED":
        case "WAITING":
            return true;
        default:
            return false;
    }
}

export function logLevelTextClass(level: InfraLogLevel): string {
    switch (level) {
        case "error":
            return "text-rose-700 dark:text-rose-400";
        case "warn":
            return "text-amber-700 dark:text-amber-400";
        case "debug":
            return "text-neutral-500 dark:text-neutral-400";
        default:
            return "text-neutral-600 dark:text-neutral-400";
    }
}

export function logLevelLabel(level: InfraLogLevel): string {
    switch (level) {
        case "error":
            return "ERR";
        case "warn":
            return "WRN";
        case "debug":
            return "DBG";
        default:
            return "INF";
    }
}

export function httpStatusTextClass(status: number): string {
    if (status >= 500) {
        return "text-rose-700 dark:text-rose-400";
    }
    if (status >= 400) {
        return "text-amber-700 dark:text-amber-400";
    }
    if (status >= 200 && status < 300) {
        return "text-emerald-700 dark:text-emerald-400";
    }
    return "text-neutral-600 dark:text-neutral-400";
}

export function formatBuilderLabel(
    builder: string | null | undefined,
    dockerfilePath: string | null | undefined,
): string {
    if (dockerfilePath) {
        return `Dockerfile (${dockerfilePath})`;
    }
    if (!builder) {
        return "Unknown";
    }
    const clean = builder.trim();
    return clean.charAt(0).toUpperCase() + clean.slice(1).toLowerCase();
}

export function formatRestartPolicy(
    policy: string | null | undefined,
    maxRetries: number | null | undefined,
): string {
    if (!policy) {
        return "Default";
    }
    const label = policy
        .toLowerCase()
        .split("_")
        .map((part) => (part ? part.charAt(0).toUpperCase() + part.slice(1) : ""))
        .join(" ");
    if (typeof maxRetries === "number" && maxRetries > 0) {
        return `${label} (max ${maxRetries})`;
    }
    return label;
}

export function formatCloudflareTrigger(raw: string | undefined): string {
    if (!raw) {
        return "Deployment";
    }
    switch (raw.toLowerCase()) {
        case "deployment":
            return "Deploy";
        case "secret":
            return "Secret update";
        case "rollback":
            return "Rollback";
        default:
            return raw.charAt(0).toUpperCase() + raw.slice(1);
    }
}
