import { SecretEnv } from "vite-hub/env";

export interface OidcTokenBinding {
    getToken: (options?: { aud?: string }) => Promise<string | { token: string }>;
}

export type EnvRecord = Record<string, unknown>;

export function readEnvString(env: EnvRecord, key: string): string | undefined {
    const raw = env[key];
    const val: unknown = raw instanceof SecretEnv ? raw.unseal() : raw;
    if (typeof val !== "string") {
        return undefined;
    }
    const trimmed = val.trim();
    return trimmed.length > 0 ? trimmed : undefined;
}

export function readEnvCsv(env: EnvRecord, key: string): string[] {
    const raw = readEnvString(env, key);
    if (!raw) {
        return [];
    }
    return raw
        .split(",")
        .map((part) => part.trim())
        .filter((part) => part.length > 0);
}

export function readOidcBinding(env: EnvRecord, key = "VOICETT_OIDC"): OidcTokenBinding | null {
    const candidate = env[key];
    if (typeof candidate !== "object" || candidate === null) {
        return null;
    }
    if (!("getToken" in candidate)) {
        return null;
    }
    const maybeFn = (candidate as { getToken?: unknown }).getToken;
    if (typeof maybeFn !== "function") {
        return null;
    }
    return candidate as OidcTokenBinding;
}

export function isRecord(value: unknown): value is Record<string, unknown> {
    return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function readDiscordClientId(env: EnvRecord): string | undefined {
    return readEnvString(env, "AUTH_DISCORD_CLIENT_ID") ?? readEnvString(env, "DISCORD_CLIENT_ID");
}

export function readDiscordClientSecret(env: EnvRecord): string | undefined {
    return (
        readEnvString(env, "AUTH_DISCORD_CLIENT_SECRET") ??
        readEnvString(env, "DISCORD_CLIENT_SECRET")
    );
}
