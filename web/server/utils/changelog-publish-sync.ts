import type { AdminChangelogItem } from "../../shared/types/voicett";
import { syncChangelogToGitHubRelease } from "./changelog-github";
import type { EnvRecord } from "./env";
import { refreshAndPurgePublicChangelogCaches } from "./public-changelog";
import { updateVoicettChangelog } from "./voicett-client";

export interface GitHubPublishSyncOutcome {
    item: AdminChangelogItem;
    githubSynced: boolean;
    githubWarning?: string;
}

/**
 * Syncs a published changelog entry to GitHub Releases and persists `github_release_id`,
 * `github_release_url`, and `external_synced_at` back to Go voicett.db with `skip_discord_notify: true`.
 */
export async function syncPublishedChangelogToGitHubAndPersist(
    env: EnvRecord,
    entry: AdminChangelogItem,
): Promise<GitHubPublishSyncOutcome> {
    const ghRes = await syncChangelogToGitHubRelease(env, entry);
    if (!ghRes.synced) {
        return {
            item: entry,
            githubSynced: false,
            githubWarning: ghRes.warning,
        };
    }

    try {
        const updated = await updateVoicettChangelog(env, entry.id, {
            ...(ghRes.releaseId ? { github_release_id: ghRes.releaseId } : {}),
            ...(ghRes.releaseUrl ? { github_release_url: ghRes.releaseUrl } : {}),
            ...(ghRes.syncedAt ? { external_synced_at: ghRes.syncedAt } : {}),
            skip_discord_notify: true,
        });
        return {
            item: updated.item,
            githubSynced: true,
        };
    } catch {
        return {
            item: {
                ...entry,
                ...(ghRes.releaseId ? { github_release_id: ghRes.releaseId } : {}),
                ...(ghRes.releaseUrl ? { github_release_url: ghRes.releaseUrl } : {}),
                ...(ghRes.syncedAt ? { external_synced_at: ghRes.syncedAt } : {}),
            },
            githubSynced: true,
            githubWarning:
                "GitHub Release was updated, but persisting release metadata to Go failed.",
        };
    }
}

export async function finalizePublishedChangelogWebAndGitHub(
    env: EnvRecord,
    entry: AdminChangelogItem,
    options?: { prefetchedItems?: readonly AdminChangelogItem[] },
): Promise<GitHubPublishSyncOutcome> {
    await refreshAndPurgePublicChangelogCaches(
        env,
        options?.prefetchedItems ? { prefetchedItems: options.prefetchedItems } : undefined,
    );
    return syncPublishedChangelogToGitHubAndPersist(env, entry);
}

export function withGitHubPublishSyncResult<T extends { item: AdminChangelogItem }>(
    res: T,
    gh: GitHubPublishSyncOutcome,
): T & { github_synced: boolean; github_warning?: string } {
    return {
        ...res,
        item: gh.item,
        github_synced: gh.githubSynced,
        ...(gh.githubWarning ? { github_warning: gh.githubWarning } : {}),
    };
}
