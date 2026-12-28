export function base64UrlEncode(bytes: Uint8Array): string {
    let binary = "";
    for (const b of bytes) {
        binary += String.fromCharCode(b);
    }
    return btoa(binary).replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "");
}

export function encodeJsonBase64Url(obj: Record<string, unknown>): string {
    return base64UrlEncode(new TextEncoder().encode(JSON.stringify(obj)));
}

export async function createTestRsaJwkPair(
    kid: string,
    modulusLength = 2048,
): Promise<{ privateKey: CryptoKey; publicJwk: JsonWebKey & { kid?: string } }> {
    const keyPair = await crypto.subtle.generateKey(
        {
            name: "RSASSA-PKCS1-v1_5",
            modulusLength,
            publicExponent: new Uint8Array([1, 0, 1]),
            hash: "SHA-256",
        },
        true,
        ["sign", "verify"],
    );
    const publicJwk = (await crypto.subtle.exportKey("jwk", keyPair.publicKey)) as JsonWebKey & {
        kid?: string;
    };
    publicJwk.kid = kid;
    return { privateKey: keyPair.privateKey, publicJwk };
}

export async function signRs256Jwt(
    privateKey: CryptoKey,
    header: Record<string, unknown>,
    payload: Record<string, unknown>,
): Promise<string> {
    const signingInput = `${encodeJsonBase64Url(header)}.${encodeJsonBase64Url(payload)}`;
    const sigBuf = await crypto.subtle.sign(
        "RSASSA-PKCS1-v1_5",
        privateKey,
        new TextEncoder().encode(signingInput),
    );
    return `${signingInput}.${base64UrlEncode(new Uint8Array(sigBuf))}`;
}

let cachedPkcs8PemPromise: Promise<string> | null = null;

/**
 * Generates (and memoizes within a test worker) a 1024-bit RS256 PKCS#8 PEM private key
 * for unit tests that sign GitHub App JWTs via `vite-hub/forge`.
 */
export function getTestRsaPkcs8Pem(): Promise<string> {
    if (!cachedPkcs8PemPromise) {
        cachedPkcs8PemPromise = (async () => {
            const pair = await crypto.subtle.generateKey(
                {
                    name: "RSASSA-PKCS1-v1_5",
                    modulusLength: 1024,
                    publicExponent: new Uint8Array([1, 0, 1]),
                    hash: "SHA-256",
                },
                true,
                ["sign", "verify"],
            );
            const pkcs8 = new Uint8Array(await crypto.subtle.exportKey("pkcs8", pair.privateKey));
            let bin = "";
            for (const b of pkcs8) {
                bin += String.fromCharCode(b);
            }
            return `-----BEGIN PRIVATE KEY-----\n${btoa(bin)}\n-----END PRIVATE KEY-----`;
        })();
    }
    return cachedPkcs8PemPromise;
}
