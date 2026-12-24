import type {
    PackageUpdateKind,
    SecurityScannerStatus,
    SecuritySeverity,
    SourceControlCheckState,
    SourceControlThreadItem,
} from "~~/shared/types/source-control";

export function checkDotClass(state: SourceControlCheckState | undefined): string {
    switch (state) {
        case "success":
            return "bg-emerald-500";
        case "failure":
            return "bg-rose-500";
        case "pending":
            return "bg-amber-500";
        default:
            return "bg-neutral-300 dark:bg-neutral-700";
    }
}

export function checkStateLabel(state: SourceControlCheckState | undefined): string {
    switch (state) {
        case "success":
            return "Passed";
        case "failure":
            return "Failed";
        case "pending":
            return "Running";
        case "neutral":
            return "Neutral";
        default:
            return "Unknown";
    }
}

export function severityTextClass(severity: SecuritySeverity): string {
    switch (severity) {
        case "critical":
            return "font-semibold text-rose-700 dark:text-rose-400";
        case "high":
            return "font-medium text-rose-600 dark:text-rose-400";
        case "medium":
            return "font-medium text-amber-700 dark:text-amber-400";
        case "low":
            return "text-neutral-600 dark:text-neutral-300";
        default:
            return "text-neutral-500 dark:text-neutral-400";
    }
}

export function severityDotClass(severity: SecuritySeverity): string {
    switch (severity) {
        case "critical":
            return "bg-rose-600";
        case "high":
            return "bg-rose-500";
        case "medium":
            return "bg-amber-500";
        case "low":
            return "bg-neutral-400 dark:bg-neutral-500";
        default:
            return "bg-neutral-300 dark:bg-neutral-700";
    }
}

export function updateTextClass(kind: PackageUpdateKind): string {
    switch (kind) {
        case "major":
            return "font-medium text-rose-600 dark:text-rose-400";
        case "minor":
            return "font-medium text-amber-700 dark:text-amber-400";
        case "patch":
            return "font-medium text-emerald-700 dark:text-emerald-400";
        case "prerelease":
            return "text-neutral-600 dark:text-neutral-300";
        default:
            return "text-neutral-500 dark:text-neutral-400";
    }
}

export function scannerDotClass(status: SecurityScannerStatus["status"]): string {
    switch (status) {
        case "ok":
            return "bg-emerald-500";
        case "error":
            return "bg-rose-500";
        default:
            return "bg-neutral-300 dark:bg-neutral-700";
    }
}

export function safeHexColor(raw: string | undefined): string | undefined {
    if (!raw) {
        return undefined;
    }
    const cleaned = raw.replace(/^#/, "");
    return /^[0-9a-fA-F]{6}$/.test(cleaned) ? `#${cleaned}` : undefined;
}

export function visibleThreadLabels(thread: SourceControlThreadItem) {
    return thread.labels
        .filter(
            (label) =>
                !(thread.is_dependency_pr && label.name.trim().toLowerCase() === "dependencies"),
        )
        .slice(0, 2);
}
