export interface ChangelogNotice {
    text: string;
    url?: string;
    urlLabel?: string;
    tone?: "success" | "warning";
}

export function useChangelogFlashNotice(): Ref<ChangelogNotice | null> {
    return useState<ChangelogNotice | null>("admin-changelog-notice", () => null);
}

export function formatChangelogSyncWarnings(result: {
    discord_warning?: string;
    github_warning?: string;
}): string {
    return [
        result.discord_warning ? `Discord: ${result.discord_warning}` : "",
        result.github_warning ? `GitHub: ${result.github_warning}` : "",
    ]
        .filter(Boolean)
        .join(" ");
}

export function buildChangelogPublishedNotice(
    version: string,
    result: { discord_warning?: string; github_warning?: string },
    mode: "publish" | "save" = "publish",
): ChangelogNotice {
    const warnings = formatChangelogSyncWarnings(result);
    const text =
        mode === "save"
            ? warnings
                ? `Saved published ${version} with external sync notice: ${warnings}`
                : `Saved published ${version} and refreshed public /changelog & Atom caches.`
            : warnings
              ? `Published ${version} to Web and Atom, with external sync notice: ${warnings}`
              : `Published ${version} across Web, Atom, Discord, and GitHub.`;
    return {
        text,
        url: `/changelog#${version}`,
        urlLabel: "Open /changelog",
        tone: warnings ? "warning" : "success",
    };
}

export function buildChangelogResyncNotice(
    item: { version: string; github_release_url?: string },
    result: { discord_warning?: string; github_warning?: string },
): ChangelogNotice {
    const warnings = formatChangelogSyncWarnings(result);
    return {
        text: warnings
            ? `Resynced ${item.version} with warnings: ${warnings}`
            : `Resynced ${item.version} to Discord #announcements, GitHub Release, and Web caches.`,
        url: item.github_release_url || `/changelog#${item.version}`,
        urlLabel: item.github_release_url ? "Open GitHub Release" : "Open /changelog",
        tone: warnings ? "warning" : "success",
    };
}
