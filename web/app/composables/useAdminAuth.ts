export interface UseAdminAuthOptions {
    onBeforeRedirect?: () => void;
}

export function readFetchErrorStatus(err: unknown): number | null {
    if (typeof err !== "object" || err === null) {
        return null;
    }
    const rec = err as {
        statusCode?: unknown;
        status?: unknown;
        response?: { status?: unknown };
        data?: { statusCode?: unknown };
    };
    const candidates = [rec.statusCode, rec.status, rec.response?.status, rec.data?.statusCode];
    for (const val of candidates) {
        if (typeof val === "number" && Number.isFinite(val) && val > 0) {
            return val;
        }
    }
    return null;
}

/**
 * Shared 401/403 session-expiry guard for admin client fetches.
 */
export function useAdminAuth(options?: UseAdminAuthOptions) {
    function redirectToLogin(): boolean {
        if (typeof window === "undefined") {
            return false;
        }
        options?.onBeforeRedirect?.();
        window.location.href = "/login";
        return true;
    }

    function handleAuthFailure(res: Response): boolean {
        if (res.status === 401 || res.status === 403) {
            return redirectToLogin();
        }
        return false;
    }

    function handleFetchError(err: unknown): boolean {
        const status = readFetchErrorStatus(err);
        if (status === 401 || status === 403) {
            return redirectToLogin();
        }
        return false;
    }

    return { handleAuthFailure, handleFetchError };
}
