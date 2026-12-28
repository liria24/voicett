export interface FetchLike {
    (input: RequestInfo | URL, init?: RequestInit): Promise<Response>;
}

export interface HttpFetchLike {
    (input: string, init?: RequestInit): Promise<Response>;
}

export async function cancelResponseBody(res: Response): Promise<void> {
    await res.body?.cancel().catch(() => undefined);
}

/**
 * Escapes a string literal for safe embedding inside double-quoted GraphQL query arguments.
 */
export function escapeGraphqlString(value: string): string {
    return value.replaceAll("\\", String.raw`\\`).replaceAll('"', String.raw`\"`);
}

function mergeDefaultHeaders(
    initHeaders: HeadersInit | undefined,
    defaultHeaders?: Record<string, string>,
): HeadersInit | undefined {
    if (!defaultHeaders) {
        return initHeaders;
    }
    const headers = new Headers(initHeaders);
    for (const [key, value] of Object.entries(defaultHeaders)) {
        if (!headers.has(key)) {
            headers.set(key, value);
        }
    }
    return headers;
}

/**
 * Executes `fetchImpl` with an `AbortController` timeout that remains active through
 * the entire `consume` callback (including response body reading) so stalled upstream
 * bodies cannot hang Cloudflare Workers past the timeout budget.
 */
export async function fetchWithTimeout<T>(
    fetchImpl: HttpFetchLike,
    url: string,
    init: RequestInit,
    timeoutMs: number,
    consume: (res: Response, signal: AbortSignal) => Promise<T>,
): Promise<T> {
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), timeoutMs);
    const callerSignal = init.signal;
    const onCallerAbort = (): void => controller.abort(callerSignal?.reason);
    if (callerSignal) {
        if (callerSignal.aborted) {
            controller.abort(callerSignal.reason);
        } else {
            callerSignal.addEventListener("abort", onCallerAbort, { once: true });
        }
    }
    try {
        const res = await fetchImpl(url, {
            ...init,
            signal: controller.signal,
        });
        return await consume(res, controller.signal);
    } finally {
        clearTimeout(timer);
        callerSignal?.removeEventListener("abort", onCallerAbort);
    }
}

export interface FetchJsonResult {
    ok: boolean;
    status: number;
    headers: Headers;
    data: unknown;
}

/**
 * Fetches JSON with an `AbortController` timeout spanning both headers and `res.json()`,
 * automatically canceling unread response bodies on non-2xx responses.
 */
export async function fetchJsonWithTimeout(
    fetchImpl: HttpFetchLike,
    url: string,
    init: RequestInit,
    timeoutMs: number,
    options?: {
        defaultHeaders?: Record<string, string>;
        swallowJsonError?: boolean;
    },
): Promise<FetchJsonResult> {
    const headers = mergeDefaultHeaders(init.headers, options?.defaultHeaders);
    return fetchWithTimeout(
        fetchImpl,
        url,
        headers ? { ...init, headers } : init,
        timeoutMs,
        async (res) => {
            if (!res.ok) {
                await cancelResponseBody(res);
                return { ok: false, status: res.status, headers: res.headers, data: null };
            }
            if (options?.swallowJsonError) {
                const data: unknown = await res.json().catch(() => null);
                return { ok: true, status: res.status, headers: res.headers, data };
            }
            const data: unknown = await res.json();
            return { ok: true, status: res.status, headers: res.headers, data };
        },
    );
}

export interface FetchTextResult {
    ok: boolean;
    status: number;
    headers: Headers;
    text: string;
}

/**
 * Fetches text with an `AbortController` timeout spanning both headers and `res.text()`,
 * automatically canceling unread response bodies on non-2xx responses.
 */
export async function fetchTextWithTimeout(
    fetchImpl: HttpFetchLike,
    url: string,
    init: RequestInit,
    timeoutMs: number,
    options?: {
        defaultHeaders?: Record<string, string>;
    },
): Promise<FetchTextResult> {
    const headers = mergeDefaultHeaders(init.headers, options?.defaultHeaders);
    return fetchWithTimeout(
        fetchImpl,
        url,
        headers ? { ...init, headers } : init,
        timeoutMs,
        async (res) => {
            if (!res.ok) {
                await cancelResponseBody(res);
                return { ok: false, status: res.status, headers: res.headers, text: "" };
            }
            const text = await res.text();
            return { ok: true, status: res.status, headers: res.headers, text };
        },
    );
}
