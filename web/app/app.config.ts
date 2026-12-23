export default defineAppConfig({
    brand: {
        icon: "/icon-96.webp",
    },
    ui: {
        colors: {
            primary: "neutral",
            neutral: "neutral",
        },
        icons: {
            caution: "i-ph-warning-circle",
            check: "i-ph-check",
            close: "i-ph-x",
            error: "i-ph-x-circle",
            external: "i-ph-arrow-up-right",
            info: "i-ph-info",
            loading: "i-ph-spinner-gap",
            menu: "i-ph-list",
            panelClose: "i-ph-sidebar-simple",
            panelOpen: "i-ph-sidebar-simple",
            reload: "i-ph-arrow-counter-clockwise",
            search: "i-ph-magnifying-glass",
            success: "i-ph-check-circle",
            warning: "i-ph-warning",
        },
        button: {
            variants: {
                size: {
                    sm: {
                        base: "px-2.5 py-1.5 text-[13px] gap-1.5",
                    },
                },
            },
        },
        input: {
            variants: {
                size: {
                    sm: {
                        base: "px-2.5 py-1.5 text-[13px] gap-1.5",
                    },
                },
            },
        },
        tooltip: {
            slots: {
                content: "text-[13px]",
            },
        },
    },
});
