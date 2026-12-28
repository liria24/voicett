/**
 * Manages a timed "copied" indicator for copy-to-clipboard buttons with
 * automatic timer cleanup on unmount.
 */
export function useTimedClipboard(resetMs = 1_500) {
    const copiedKey = ref<string | null>(null);
    let resetTimer: ReturnType<typeof setTimeout> | null = null;

    function clearResetTimer(): void {
        if (resetTimer !== null) {
            clearTimeout(resetTimer);
            resetTimer = null;
        }
    }

    async function copy(key: string, text: string): Promise<boolean> {
        if (typeof navigator === "undefined" || !navigator.clipboard) {
            return false;
        }
        try {
            await navigator.clipboard.writeText(text);
            copiedKey.value = key;
            clearResetTimer();
            resetTimer = setTimeout(() => {
                resetTimer = null;
                if (copiedKey.value === key) {
                    copiedKey.value = null;
                }
            }, resetMs);
            return true;
        } catch {
            return false;
        }
    }

    onBeforeUnmount(() => {
        clearResetTimer();
    });

    return {
        copiedKey,
        copy,
    };
}
