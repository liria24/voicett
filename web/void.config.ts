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
            lang: "en",
        },
        meta: [
            { charset: "utf-8" },
            { name: "viewport", content: "width=device-width, initial-scale=1" },
            { name: "color-scheme", content: "light dark" },
            { name: "robots", content: "noindex, nofollow" },
        ],
        script: [
            {
                innerHTML:
                    '(()=>{try{var s=localStorage.getItem("vueuse-color-scheme");var d=s==="dark"||(s!=="light"&&matchMedia("(prefers-color-scheme: dark)").matches);var r=document.documentElement.classList;r.toggle("dark",d);r.toggle("light",!d);}catch{}})();',
            },
        ],
        link: [
            { rel: "preconnect", href: "https://fonts.googleapis.com" },
            { rel: "preconnect", href: "https://fonts.gstatic.com", crossorigin: "" },
            {
                rel: "stylesheet",
                href: "https://fonts.googleapis.com/css2?family=Inter:wght@400;500;600;700&display=swap",
            },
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
        d1_databases: [
            {
                binding: "DB",
                database_name: "voicett-web",
                database_id: "047f929a-6fcd-4897-b4f6-f5f46e00fbaf",
                migrations_dir: "src/db/migrations",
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
