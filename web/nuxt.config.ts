export default defineNuxtConfig({
    modules: ["@nuxt/ui", "vite-hub/nuxt"],
    css: ["~/assets/css/main.css"],

    app: {
        head: {
            title: "voicett",
            htmlAttrs: {
                lang: "en",
            },
            meta: [
                { charset: "utf-8" },
                { name: "viewport", content: "width=device-width, initial-scale=1" },
                { name: "color-scheme", content: "light dark" },
                { name: "robots", content: "noindex, nofollow" },
            ],
            link: [
                { rel: "icon", type: "image/png", href: "/icon.png" },
                { rel: "apple-touch-icon", href: "/icon.png" },
            ],
        },
    },

    icon: {
        clientBundle: {
            scan: true,
        },
    },

    routeRules: {
        "/": { redirect: { to: "/invite", status: 302 } },
        "/uptime": {
            headers: {
                "Cache-Control": "public, max-age=30, s-maxage=60, stale-while-revalidate=300",
                "CDN-Cache-Control": "public, max-age=60, stale-while-revalidate=300",
            },
        },
    },

    vitehub: {
        name: "voicett-web",
        host: "cloudflare",
        publicUrl: "https://voicett.liria.me",
        mcp: {
            route: "/mcp",
            auth: true,
            serverInfo: {
                name: "voicett",
                title: "voicett Admin",
                version: "1.0.0",
                description:
                    "Monitor voicett Discord TTS bot runtime, uptime, usage, Railway cost, user feedback, and GitHub source control/security.",
                websiteUrl: "/admin",
                icons: [
                    {
                        src: "/icon.png",
                        mimeType: "image/png",
                        sizes: ["480x480"],
                    },
                ],
            },
            instructions:
                "voicett Admin MCP server for verified bot owners. Start with get_overview for live bot health and summary metrics, then use get_uptime, get_usage, get_cost, list_feedback, update_feedback_status, get_source_control, get_package_updates, or create_feedback_issue as needed.",
        },
    },

    nitro: {
        cloudflare: {
            deployConfig: true,
            nodeCompat: true,
            wrangler: {
                name: "voicett-web",
                triggers: {
                    crons: ["* * * * *"],
                },
                oidc_tokens: [
                    {
                        binding: "VOICETT_OIDC",
                        audience: "https://voicett-api.internal",
                        alg: "ES256",
                    },
                ],
            },
        },
    },
});
