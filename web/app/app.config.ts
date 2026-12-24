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
        alert: {
            compoundVariants: [
                {
                    color: "warning",
                    variant: "subtle",
                    class: {
                        root: "bg-amber-50/80 text-amber-950 ring-amber-200 dark:bg-amber-950/35 dark:text-amber-100 dark:ring-amber-900/70",
                        icon: "text-amber-700 dark:text-amber-400",
                        description: "text-amber-900 dark:text-amber-200",
                    },
                },
                {
                    color: "error",
                    variant: "subtle",
                    class: {
                        root: "bg-rose-50/80 text-rose-950 ring-rose-200 dark:bg-rose-950/35 dark:text-rose-100 dark:ring-rose-900/70",
                        icon: "text-rose-700 dark:text-rose-400",
                        description: "text-rose-900 dark:text-rose-200",
                    },
                },
                {
                    color: "success",
                    variant: "subtle",
                    class: {
                        root: "bg-emerald-50/80 text-emerald-950 ring-emerald-200 dark:bg-emerald-950/35 dark:text-emerald-100 dark:ring-emerald-900/70",
                        icon: "text-emerald-700 dark:text-emerald-400",
                        description: "text-emerald-900 dark:text-emerald-200",
                    },
                },
            ],
        },
    },
});
