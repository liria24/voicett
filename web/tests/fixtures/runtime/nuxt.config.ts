import { sep } from "node:path";
import { fileURLToPath } from "node:url";

import { defineNuxtConfig } from "nuxt/config";

const root = fileURLToPath(new URL("../../../", import.meta.url))
    .split(sep)
    .join("/");

export default defineNuxtConfig({
    compatibilityDate: "2026-04-20",
    devtools: { enabled: false },
    pages: false,
    alias: {
        "~~": root,
        "~": `${root}app`,
    },
    components: [
        {
            path: `${root}app/components/admin/feedback`,
            pattern: "Markdown.client.vue",
            prefix: "AdminFeedback",
        },
        {
            path: `${root}app/components/admin/overview`,
            pattern: "RuntimeSection.vue",
            prefix: "AdminOverview",
        },
        {
            path: `${root}app/components/admin/settings`,
            prefix: "AdminSettings",
        },
        {
            path: `${root}app/components/admin/usage`,
            pattern: "{BreakdownsSection,PrewarmSection}.vue",
            prefix: "AdminUsage",
        },
        {
            path: `${root}app/components/public`,
            pattern: "{PageHeader,PageFooter}.vue",
            prefix: "Public",
        },
        {
            path: `${root}app/components/public/live`,
            prefix: "PublicLive",
        },
        {
            path: `${root}app/components`,
            pattern:
                "{ActivityHeatmap,AdminCard,AdminEmptyState,AdminFlushBanner,AdminTable,BarDistribution,BrandIcon,ChartKpiStrip,ChartLegendItems,InlineSwitch,LineChart,ResponsiveSegmentedControl,SegmentedControl,StackedBarChart}.vue",
        },
    ],
    imports: {
        presets: [
            { from: "vite-hub/auth/vue", imports: ["useUserSession"] },
            { from: "vite-hub/i18n/vue", imports: ["useLocale"] },
        ],
        dirs: [
            `${root}app/composables`,
            `${root}app/utils`,
            `${root}shared/utils`,
            `${root}shared/types`,
        ],
    },
});
