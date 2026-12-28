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
