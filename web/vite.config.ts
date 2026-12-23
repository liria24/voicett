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
                icons: {
                    arrowDown: "i-ph-arrow-down",
                    arrowLeft: "i-ph-arrow-left",
                    arrowRight: "i-ph-arrow-right",
                    arrowUp: "i-ph-arrow-up",
                    caution: "i-ph-warning-circle",
                    check: "i-ph-check",
                    chevronDoubleLeft: "i-ph-caret-double-left",
                    chevronDoubleRight: "i-ph-caret-double-right",
                    chevronDown: "i-ph-caret-down",
                    chevronLeft: "i-ph-caret-left",
                    chevronRight: "i-ph-caret-right",
                    chevronUp: "i-ph-caret-up",
                    close: "i-ph-x",
                    copy: "i-ph-copy",
                    copyCheck: "i-ph-check-square",
                    dark: "i-ph-moon",
                    drag: "i-ph-dots-six-vertical",
                    edit: "i-ph-pencil-simple",
                    ellipsis: "i-ph-dots-three",
                    error: "i-ph-x-circle",
                    external: "i-ph-arrow-up-right",
                    eye: "i-ph-eye",
                    eyeOff: "i-ph-eye-slash",
                    file: "i-ph-file",
                    folder: "i-ph-folder",
                    folderOpen: "i-ph-folder-open",
                    hash: "i-ph-hash",
                    info: "i-ph-info",
                    light: "i-ph-sun",
                    loading: "i-ph-spinner-gap",
                    menu: "i-ph-list",
                    minus: "i-ph-minus",
                    panelClose: "i-ph-sidebar-simple",
                    panelOpen: "i-ph-sidebar-simple",
                    plus: "i-ph-plus",
                    reload: "i-ph-arrow-counter-clockwise",
                    search: "i-ph-magnifying-glass",
                    stop: "i-ph-square",
                    star: "i-ph-star",
                    success: "i-ph-check-circle",
                    system: "i-ph-monitor",
                    tip: "i-ph-lightbulb",
                    trash: "i-ph-trash",
                    upload: "i-ph-upload-simple",
                    warning: "i-ph-warning",
                },
            },
        }),
    ],
});
