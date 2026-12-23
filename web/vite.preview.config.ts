import { resolve } from "node:path";
import ui from "@nuxt/ui/vite";
import vue from "@vitejs/plugin-vue";
import { defineConfig } from "vite";

const rootDir = resolve(import.meta.dirname);

export default defineConfig({
    root: rootDir,
    resolve: {
        alias: {
            "@void/vue": resolve(rootDir, "preview/shims/void-vue.ts"),
            "void/client/vue": resolve(rootDir, "preview/shims/void-client-vue.ts"),
        },
    },
    plugins: [
        vue(),
        ui({
            router: false,
            colorMode: true,
            dts: false,
            icon: {
                clientBundle: {
                    scan: true,
                },
            },
            ui: {
                colors: {
                    primary: "indigo",
                    neutral: "slate",
                },
            },
        }),
    ],
    build: {
        outDir: resolve(rootDir, "preview-dist"),
        emptyOutDir: true,
        rollupOptions: {
            input: resolve(rootDir, "preview/index.html"),
        },
    },
});
