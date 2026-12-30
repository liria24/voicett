import { SecretEnv, seal, unseal } from "vite-hub/env";
import { runWithCloudflareEnv } from "vite-hub/env/server";
import type { Duration, ViteHubContext } from "vite-hub/runtime";
import type { z } from "zod";

import { readEnvString } from "./env";
import type { EnvRecord } from "./env";

export const MIN_SEAL_SECRET_LENGTH = 32;

export type SealSecretErrorCode = "seal_secret_invalid" | "seal_secret_missing";

export class SealSecretError extends Error {
    readonly status = 503;
    readonly code: SealSecretErrorCode;

    constructor(code: SealSecretErrorCode, message: string) {
        super(message);
        this.name = "SealSecretError";
        this.code = code;
    }
}

export interface DedicatedSealSecretSpec {
    primaryEnvKey: string;
    previousEnvKey: string;
}

/**
 * Resolves encryption secrets strictly with zero-downtime key rotation support:
 * - When `primaryEnvKey` is configured, it MUST be >= 32 chars (never silently falls back to
 *   `VITEHUB_SECRET`, preserving key isolation during emergency session rotations).
 * - Optional `previousEnvKey` (>= 32 chars) is appended for rotation decryption.
 * - Falls back to `[VITEHUB_SECRET, VITEHUB_SECRET_PREVIOUS]` (both validated >= 32 chars) only
 *   when `primaryEnvKey` is completely unset.
 */
export function resolveDedicatedOrVitehubSealSecrets(
    env: EnvRecord,
    spec: DedicatedSealSecretSpec,
): string[] {
    const primary = readEnvString(env, spec.primaryEnvKey);
    const previous = readEnvString(env, spec.previousEnvKey);

    if (primary !== undefined) {
        if (primary.length < MIN_SEAL_SECRET_LENGTH) {
            throw new SealSecretError(
                "seal_secret_invalid",
                `${spec.primaryEnvKey} must be at least ${MIN_SEAL_SECRET_LENGTH} characters.`,
            );
        }
        const secrets = [primary];
        if (previous !== undefined) {
            if (previous.length < MIN_SEAL_SECRET_LENGTH) {
                throw new SealSecretError(
                    "seal_secret_invalid",
                    `${spec.previousEnvKey} must be at least ${MIN_SEAL_SECRET_LENGTH} characters.`,
                );
            }
            if (!secrets.includes(previous)) {
                secrets.push(previous);
            }
        }
        return secrets;
    }

    const vitehub = readEnvString(env, "VITEHUB_SECRET");
    if (vitehub && vitehub.length >= MIN_SEAL_SECRET_LENGTH) {
        const secrets = [vitehub];
        const vitehubPrevious = readEnvString(env, "VITEHUB_SECRET_PREVIOUS");
        if (vitehubPrevious) {
            for (const candidate of vitehubPrevious.split(",")) {
                const trimmed = candidate.trim();
                if (trimmed.length >= MIN_SEAL_SECRET_LENGTH && !secrets.includes(trimmed)) {
                    secrets.push(trimmed);
                }
            }
        }
        return secrets;
    }

    throw new SealSecretError(
        "seal_secret_missing",
        `${spec.primaryEnvKey} or VITEHUB_SECRET (>= ${MIN_SEAL_SECRET_LENGTH} chars) is required.`,
    );
}

/**
 * Unwraps ViteHub `SecretEnv` bindings on `VITEHUB_SECRET` and `VITEHUB_SECRET_PREVIOUS` so
 * `runWithCloudflareEnv(...)` works identically in Workers runtime and unit tests.
 */
export function toCloudflareSealEnv(env: EnvRecord): EnvRecord {
    const current = env.VITEHUB_SECRET;
    const previous = env.VITEHUB_SECRET_PREVIOUS;
    const unwrapCurrent = current instanceof SecretEnv;
    const unwrapPrevious = previous instanceof SecretEnv;
    if (!unwrapCurrent && !unwrapPrevious) {
        return env;
    }
    return {
        ...env,
        ...(unwrapCurrent ? { VITEHUB_SECRET: current.unseal() } : {}),
        ...(unwrapPrevious ? { VITEHUB_SECRET_PREVIOUS: previous.unseal() } : {}),
    };
}

export async function sealValue(
    env: EnvRecord,
    purpose: string,
    payload: unknown,
    options?: { event?: ViteHubContext; secret?: string; ttl?: Duration },
): Promise<string> {
    const sealOpts = {
        ...(options?.secret !== undefined ? { secret: options.secret } : {}),
        ...(options?.ttl !== undefined ? { ttl: options.ttl } : {}),
    };
    if (options?.event) {
        return seal(purpose, payload, { ...sealOpts, event: options.event });
    }
    return runWithCloudflareEnv(toCloudflareSealEnv(env), () => seal(purpose, payload, sealOpts));
}

export async function unsealValue<TSchema extends z.ZodType>(
    env: EnvRecord,
    purpose: string,
    sealed: string,
    options: {
        schema: TSchema;
        event?: ViteHubContext;
        secrets?: readonly string[];
    },
): Promise<[unknown, z.output<TSchema> | undefined]> {
    const secretOpt =
        options.secrets && options.secrets.length > 0
            ? options.secrets.length === 1
                ? options.secrets[0]!
                : [...options.secrets]
            : undefined;
    const unsealOpts = {
        schema: options.schema,
        ...(secretOpt !== undefined ? { secret: secretOpt } : {}),
    };
    const [err, data] = options.event
        ? await unseal(purpose, sealed, { ...unsealOpts, event: options.event })
        : await runWithCloudflareEnv(toCloudflareSealEnv(env), () =>
              unseal(purpose, sealed, unsealOpts),
          );
    return [err, data];
}
