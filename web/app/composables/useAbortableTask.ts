import { onBeforeUnmount, ref } from "vue";

export interface AbortableTaskContext {
    signal: AbortSignal;
    isCurrent: () => boolean;
}

/**
 * Coordinates abortable async fetches with monotonic sequence guards so rapid
 * tab/filter/range switches never apply out-of-order responses or leak requests on unmount.
 */
export function useAbortableTask() {
    const loading = ref(false);
    let controller: AbortController | null = null;
    let seq = 0;

    function abort(): void {
        controller?.abort();
        controller = null;
        seq++;
        loading.value = false;
    }

    async function run<T>(task: (ctx: AbortableTaskContext) => Promise<T>): Promise<T | undefined> {
        controller?.abort();
        const nextController = new AbortController();
        controller = nextController;
        const mySeq = ++seq;
        loading.value = true;

        const isCurrent = (): boolean => !nextController.signal.aborted && mySeq === seq;

        try {
            return await task({
                signal: nextController.signal,
                isCurrent,
            });
        } finally {
            if (mySeq === seq) {
                loading.value = false;
            }
        }
    }

    onBeforeUnmount(() => {
        abort();
    });

    return {
        loading,
        run,
        abort,
    };
}
