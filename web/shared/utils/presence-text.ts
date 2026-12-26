export const MAX_BOT_PRESENCE_TEXT_LEN = 128;

/**
 * Mirrors Go `sanitizeSingleLineText`: collapses CR/LF/TAB to spaces, strips ASCII control
 * characters, and trims leading/trailing whitespace.
 */
export function sanitizePresenceText(raw: string): string {
    let out = "";
    for (const ch of raw) {
        const code = ch.codePointAt(0) ?? 0;
        if (ch === "\r" || ch === "\n" || ch === "\t") {
            out += " ";
        } else if (code < 0x20 || code === 0x7f) {
            continue;
        } else {
            out += ch;
        }
    }
    return out.trim();
}
