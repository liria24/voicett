export interface UseAdminAuthOptions {
    onBeforeRedirect?: () => void;
}

/**
 * Shared 401/403 session-expiry guard for admin client fetches.
 */
export function useAdminAuth(options?: UseAdminAuthOptions) {
    function handleAuthFailure(res: Response): boolean {
        if (res.status === 401 || res.status === 403) {
            options?.onBeforeRedirect?.();
            window.location.href = "/login";
            return true;
        }
        return false;
    }

    return { handleAuthFailure };
}
