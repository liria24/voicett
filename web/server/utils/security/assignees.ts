import type { SecurityOwnerAssignee } from "../../../shared/types/security";
import { resolveRawD1Binding } from "../d1";
import type { D1DatabaseLike } from "../d1";
import type { EnvRecord } from "../env";
import type { FetchLike } from "../http-client";
import { isBotOwner, resolveBotOwnerIds } from "../owner";

interface D1AssigneeUserRow {
    id: string;
    name: string | null;
    image: string | null;
    discord_id: string | null;
}

export interface SecurityAssigneeLookupOptions {
    d1?: D1DatabaseLike | null;
    nowMs?: number;
    fetchImpl?: FetchLike;
    forceRefresh?: boolean;
    waitUntil?: (promise: Promise<unknown>) => void;
}

function mapOwnerRow(row: D1AssigneeUserRow, discordId: string): SecurityOwnerAssignee {
    const cleanName =
        typeof row.name === "string" && row.name.trim() ? row.name.trim() : `Owner ${discordId}`;
    const cleanImage =
        typeof row.image === "string" && row.image.trim() ? row.image.trim() : undefined;
    return {
        id: row.id,
        discord_id: discordId,
        name: cleanName,
        ...(cleanImage ? { image: cleanImage } : {}),
    };
}

/**
 * Lists Better Auth users who are currently authorized Discord Bot Owners.
 * Strictly filters `discord_id IS NOT NULL` and cross-checks `resolveBotOwnerIds(env)` so
 * Studio broadcasters (`discord_id IS NULL`) and revoked owners are never exposed or assignable.
 */
export async function listAssignableSecurityOwners(
    env: EnvRecord,
    options?: SecurityAssigneeLookupOptions,
): Promise<SecurityOwnerAssignee[]> {
    const d1 = options?.d1 !== undefined ? options.d1 : resolveRawD1Binding(env);
    if (!d1) {
        return [];
    }

    const { ids } = await resolveBotOwnerIds(env, {
        nowMs: options?.nowMs,
        fetchImpl: options?.fetchImpl,
        forceRefresh: options?.forceRefresh,
        waitUntil: options?.waitUntil,
    });
    if (ids.size === 0) {
        return [];
    }

    let rows: D1AssigneeUserRow[];
    try {
        const res = await d1
            .prepare(
                "SELECT id, name, image, discord_id FROM user WHERE discord_id IS NOT NULL AND TRIM(discord_id) != '' ORDER BY LOWER(COALESCE(name, '')) ASC, id ASC",
            )
            .all<D1AssigneeUserRow>();
        rows = Array.isArray(res.results) ? res.results : [];
    } catch {
        // Gracefully degrade if Better Auth's `user` table is not present in minimal unit test DBs.
        return [];
    }

    const owners: SecurityOwnerAssignee[] = [];
    for (const row of rows) {
        const discordId = typeof row.discord_id === "string" ? row.discord_id.trim() : "";
        if (!row.id || !discordId || !ids.has(discordId)) {
            continue;
        }
        owners.push(mapOwnerRow(row, discordId));
    }
    return owners;
}

/**
 * Fail-closed verification that a requested `assignee_id` belongs to a live D1 `user` row with a
 * non-empty `discord_id` currently authorized by `isBotOwner(env, discordId)`.
 */
export async function validateSecurityAssignee(
    env: EnvRecord,
    assigneeId: string,
    options?: SecurityAssigneeLookupOptions,
): Promise<SecurityOwnerAssignee | null> {
    const trimmed = assigneeId.trim();
    if (!trimmed) {
        return null;
    }

    const d1 = options?.d1 !== undefined ? options.d1 : resolveRawD1Binding(env);
    if (!d1) {
        return null;
    }

    let row: D1AssigneeUserRow | null;
    try {
        row = await d1
            .prepare("SELECT id, name, image, discord_id FROM user WHERE id = ? LIMIT 1")
            .bind(trimmed)
            .first<D1AssigneeUserRow>();
    } catch {
        return null;
    }
    if (!row || !row.id) {
        return null;
    }

    const discordId = typeof row.discord_id === "string" ? row.discord_id.trim() : "";
    if (!discordId) {
        return null;
    }

    const allowed = await isBotOwner(env, discordId, {
        nowMs: options?.nowMs,
        fetchImpl: options?.fetchImpl,
        forceRefresh: options?.forceRefresh,
        waitUntil: options?.waitUntil,
    });
    if (!allowed) {
        return null;
    }

    return mapOwnerRow(row, discordId);
}
