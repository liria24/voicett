import ui from "@nuxt/ui/vite";
import { voidVue } from "@void/vue/plugin";
import { defineConfig } from "vite";
import { voidPlugin } from "void";

export default defineConfig({
    plugins: [
        ...voidPlugin(),
        ...voidVue({
            appSetup: "./src/app-setup.ts",
        }),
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
                    primary: "neutral",
                    neutral: "neutral",
                },
            },
        }),
    ],
});
