import { defineConfig } from "void/config";

export default defineConfig({
    sourceDir: "src",
    target: "cloudflare",
    auth: {
        providers: ["discord"],
    },
    head: {
        title: "voicett",
        htmlAttrs: {
            lang: "ja",
        },
        meta: [
            { charset: "utf-8" },
            { name: "viewport", content: "width=device-width, initial-scale=1" },
            { name: "robots", content: "noindex, nofollow" },
        ],
    },
    routing: {
        redirects: {
            "/": { to: "/invite", status: 302 },
        },
    },
    cloudflare: {
        name: "voicett-web",
        compatibility_date: "2026-12-19",
        compatibility_flags: ["nodejs_compat", "nodejs_als"],
        routes: [
            {
                pattern: "voicett.liria.me",
                custom_domain: true,
            },
        ],
        oidc_tokens: [
            {
                binding: "VOICETT_OIDC",
                audience: "https://voicett-api.internal",
                alg: "ES256",
            },
        ],
    },
});
