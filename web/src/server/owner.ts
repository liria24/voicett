import type { CloudContext } from "void";
import { getAuth, requireAuth } from "void/auth";
import type { OwnerProfile } from "../types/dashboard";
import { type EnvRecord, isRecord, readEnvCsv } from "./env";
import { type FetchLike, fetchVoicettOwners } from "./voicett-client";

const OWNERS_CACHE_TTL_MS = 60_000;

interface CachedOwners {
    ids: ReadonlySet<string>;
    fetchedAt: number;
    synced: boolean;
}

let cachedOwners: CachedOwners | null = null;

export function resetOwnerCacheForTest(): void {
    cachedOwners = null;
}

/**
 * Resolves the authoritative set of Discord Bot owner snowflake IDs:
 * 1. Dynamically queries voicett's OIDC-protected GET /v1/admin/owners (Discord Application Owner +
 *    accepted Team Owners/Admins from internal/authz) with a 60s in-memory cache.
 * 2. Falls back to the last cached set and optional OWNER_USER_IDS env var ONLY when voicett is
 *    unreachable, allowing owners to inspect outage/Railway status even while the bot is down.
 */
export async function resolveBotOwnerIds(
    env: EnvRecord,
    options?: {
        nowMs?: number;
        fetchImpl?: FetchLike;
        forceRefresh?: boolean;
    },
): Promise<{ ids: ReadonlySet<string>; source: "voicett" | "cache" | "fallback" }> {
    const nowMs = options?.nowMs ?? Date.now();
    const fallbackIds = readEnvCsv(env, "OWNER_USER_IDS");

    if (
        !options?.forceRefresh &&
        cachedOwners !== null &&
        nowMs - cachedOwners.fetchedAt < OWNERS_CACHE_TTL_MS
    ) {
        return { ids: cachedOwners.ids, source: "cache" };
    }

    try {
        const remote = await fetchVoicettOwners(env, options?.fetchImpl);
        const merged = new Set<string>();
        for (const id of remote.owner_ids) {
            const trimmed = id.trim();
            if (trimmed.length > 0) {
                merged.add(trimmed);
            }
        }
        for (const id of fallbackIds) {
            merged.add(id);
        }
        cachedOwners = {
            ids: merged,
            fetchedAt: nowMs,
            synced: remote.synced,
        };
        return { ids: merged, source: "voicett" };
    } catch {
        const merged = new Set<string>(fallbackIds);
        if (cachedOwners !== null) {
            for (const id of cachedOwners.ids) {
                merged.add(id);
            }
        }
        return { ids: merged, source: "fallback" };
    }
}

export async function isBotOwner(
    env: EnvRecord,
    discordUserId: string,
    options?: {
        nowMs?: number;
        fetchImpl?: FetchLike;
    },
): Promise<boolean> {
    const target = discordUserId.trim();
    if (target.length === 0) {
        return false;
    }
    const { ids } = await resolveBotOwnerIds(env, options);
    return ids.has(target);
}

interface LinkedAccountEntry {
    providerId: string;
    accountId: string;
}

function extractLinkedAccounts(raw: unknown): LinkedAccountEntry[] {
    if (!Array.isArray(raw)) {
        return [];
    }
    const out: LinkedAccountEntry[] = [];
    for (const item of raw) {
        if (!isRecord(item)) {
            continue;
        }
        const providerId = item.providerId;
        const accountId = item.accountId;
        if (typeof providerId === "string" && typeof accountId === "string") {
            out.push({ providerId, accountId });
        }
    }
    return out;
}

export class OwnerForbiddenError extends Error {
    constructor(message = "Bot owner permissions could not be verified.") {
        super(message);
        this.name = "OwnerForbiddenError";
    }
}

/**
 * Verifies BOTH an active void/auth Discord session AND live Discord Bot ownership
 * (via linked Discord accountId checked against voicett /v1/admin/owners).
 */
export async function requireOwner(
    c: CloudContext,
    options?: {
        throwRedirect?: string;
    },
): Promise<OwnerProfile> {
    const user = requireAuth(c, options?.throwRedirect ? { throwRedirect: options.throwRedirect } : undefined);
    const auth = getAuth(c);
    const accountsRaw: unknown = await auth.api.listUserAccounts({
        headers: c.req.raw.headers,
    });
    const accounts = extractLinkedAccounts(accountsRaw);
    const discordAccount = accounts.find((acc) => acc.providerId === "discord");
    if (!discordAccount) {
        throw new OwnerForbiddenError("No linked Discord account found.");
    }

    const env = c.env as unknown as EnvRecord;
    const allowed = await isBotOwner(env, discordAccount.accountId);
    if (!allowed) {
        throw new OwnerForbiddenError("This account does not have bot owner access.");
    }

    return {
        id: user.id,
        discordId: discordAccount.accountId,
        name: user.name,
        image: user.image ?? null,
    };
}
