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
        avatar: {
            slots: {
                root: "ring-1 ring-inset ring-black/10 dark:ring-white/10",
            },
        },
        button: {
            slots: {
                base: "rounded-lg",
            },
            variants: {
                size: {
                    xs: {
                        base: "h-7 px-2 text-[12px]/4 gap-1",
                    },
                    sm: {
                        base: "h-8 px-2.5 text-[13px]/4 gap-1.5",
                    },
                },
            },
            compoundVariants: [
                {
                    color: "neutral",
                    variant: "outline",
                    class: "bg-neutral-100/80 text-neutral-900 ring-1 ring-inset ring-neutral-200/90 hover:bg-neutral-200/70 active:bg-neutral-200/80 disabled:bg-neutral-100/60 aria-disabled:bg-neutral-100/60 dark:bg-neutral-900 dark:text-neutral-100 dark:ring-neutral-800 dark:hover:bg-neutral-800/90 dark:active:bg-neutral-800 dark:disabled:bg-neutral-900/60 dark:aria-disabled:bg-neutral-900/60",
                },
                { size: "xs", square: true, class: "size-7 p-0 justify-center" },
                { size: "sm", square: true, class: "size-8 p-0 justify-center" },
                // Optical icon-side padding trim
                {
                    size: "sm",
                    leading: true,
                    trailing: false,
                    square: false,
                    class: "ps-2 pe-2.5",
                },
                {
                    size: "sm",
                    trailing: true,
                    leading: false,
                    square: false,
                    class: "ps-2.5 pe-2",
                },
            ],
        },
        input: {
            slots: {
                base: "rounded-lg",
            },
            variants: {
                size: {
                    sm: {
                        base: "h-8 px-2.5 text-[13px]/4 gap-1.5",
                    },
                },
                variant: {
                    outline:
                        "text-highlighted bg-neutral-100/70 ring-1 ring-inset ring-neutral-200/90 focus:bg-white dark:bg-neutral-900 dark:ring-neutral-800 dark:focus:bg-neutral-950",
                },
            },
            compoundVariants: [{ fixed: false, size: "sm", class: "md:text-[13px]/4" }],
        },
        textarea: {
            slots: {
                base: "rounded-lg",
            },
            variants: {
                variant: {
                    outline:
                        "text-highlighted bg-neutral-100/70 ring-1 ring-inset ring-neutral-200/90 focus:bg-white dark:bg-neutral-900 dark:ring-neutral-800 dark:focus:bg-neutral-950",
                },
            },
        },
        select: {
            slots: {
                base: "rounded-lg",
                content: "shadow-md ring-1 ring-neutral-200 dark:ring-neutral-800",
            },
            variants: {
                size: {
                    sm: {
                        base: "h-8 px-2.5 text-[13px]/4 gap-1.5",
                        item: "p-1.5 text-[13px]/5 gap-1.5",
                    },
                },
                variant: {
                    outline:
                        "text-highlighted bg-neutral-100/80 ring-1 ring-inset ring-neutral-200/90 hover:bg-neutral-200/70 disabled:bg-neutral-100/60 dark:bg-neutral-900 dark:ring-neutral-800 dark:hover:bg-neutral-800/90",
                },
            },
            compoundVariants: [{ fixed: false, size: "sm", class: "md:text-[13px]/4" }],
        },
        checkbox: {
            slots: {
                root: "items-start",
                label: "select-none",
            },
        },
        empty: {
            slots: {
                root: "p-0 sm:p-0 lg:p-0",
            },
        },
        tooltip: {
            slots: {
                content: "text-[13px]/5 shadow-md",
            },
        },
        modal: {
            slots: {
                overlay: "bg-neutral-950/45 backdrop-blur-[1px] dark:bg-black/70",
                content:
                    "bg-white dark:bg-neutral-950 divide-y divide-neutral-200 dark:divide-neutral-800 rounded-xl ring-1 ring-neutral-200 dark:ring-neutral-800 shadow-2xl",
                header: "px-5 sm:px-5 py-4 min-h-0",
                body: "p-5 sm:p-5",
                footer: "px-4 sm:px-4 py-3.5",
                title: "text-[16px]/6 font-semibold tracking-tight text-balance text-neutral-950 dark:text-white",
                description:
                    "mt-1 text-[13px]/5 text-pretty text-neutral-500 dark:text-neutral-400",
                close: "top-3 inset-e-3 touch-target",
            },
            variants: {
                overlay: {
                    true: {
                        overlay: "bg-neutral-950/45 backdrop-blur-[1px] dark:bg-black/70",
                    },
                },
            },
        },
        slideover: {
            slots: {
                overlay: "bg-neutral-950/45 backdrop-blur-[1px] dark:bg-black/70",
                content:
                    "bg-white dark:bg-neutral-950 divide-y divide-neutral-200 dark:divide-neutral-800 border-s border-neutral-200 dark:border-neutral-800 shadow-2xl",
                header: "px-5 sm:px-5 py-4 min-h-0",
                body: "p-5 sm:p-5",
                footer: "px-4 sm:px-4 py-3.5",
                title: "text-[16px]/6 font-semibold tracking-tight text-balance text-neutral-950 dark:text-white",
                description:
                    "mt-1 text-[13px]/5 text-pretty text-neutral-500 dark:text-neutral-400",
                close: "top-3 inset-e-3 touch-target",
            },
        },
        alert: {
            slots: {
                root: "rounded-xl p-4 sm:ps-5 sm:pe-3.5 sm:py-4 gap-3",
                wrapper: "min-w-0 flex-1",
                title: "text-[13px]/5 font-semibold text-balance text-neutral-950 dark:text-white",
                description:
                    "mt-0.5 text-[13px]/5 text-pretty text-neutral-600 dark:text-neutral-400",
                icon: "shrink-0 size-4 mt-0.5",
            },
            variants: {
                orientation: {
                    horizontal: {
                        root: "flex-col items-stretch gap-3 md:flex-row md:items-center md:justify-between md:gap-4",
                        actions: "mt-0 ps-7 md:ps-0 shrink-0",
                    },
                },
            },
            compoundVariants: [
                // Pure monochrome surfaces with surgical semantic icon accent only
                {
                    color: "warning",
                    variant: "subtle",
                    class: {
                        root: "bg-neutral-50 text-neutral-950 ring-1 ring-neutral-200 dark:bg-neutral-900/70 dark:text-neutral-50 dark:ring-neutral-800",
                        icon: "text-amber-600 dark:text-amber-400",
                        description: "text-neutral-600 dark:text-neutral-400",
                    },
                },
                {
                    color: "error",
                    variant: "subtle",
                    class: {
                        root: "bg-neutral-50 text-neutral-950 ring-1 ring-neutral-200 dark:bg-neutral-900/70 dark:text-neutral-50 dark:ring-neutral-800",
                        icon: "text-rose-600 dark:text-rose-400",
                        description: "text-neutral-600 dark:text-neutral-400",
                    },
                },
                {
                    color: "success",
                    variant: "subtle",
                    class: {
                        root: "bg-neutral-50 text-neutral-950 ring-1 ring-neutral-200 dark:bg-neutral-900/70 dark:text-neutral-50 dark:ring-neutral-800",
                        icon: "text-emerald-600 dark:text-emerald-400",
                        description: "text-neutral-600 dark:text-neutral-400",
                    },
                },
            ],
        },
        progress: {
            slots: {
                base: "bg-neutral-100 dark:bg-neutral-900",
            },
            compoundVariants: [
                {
                    orientation: "horizontal",
                    size: "sm",
                    class: "h-1.5",
                },
            ],
        },
    },
});
