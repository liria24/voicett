import { describe, expect, it } from "vitest";

import { buildInfraTopologyGraph } from "../app/utils/infra-topology-graph";
import {
    makeCloudflareInfraSnapshot,
    makeOverviewEnvelope,
    makeRailwayInfraSnapshot,
} from "./helpers/fixtures";

describe("buildInfraTopologyGraph", () => {
    it("auto-lays out all 8 nodes (including Discord) and 7 edges with inferred ports and live metrics", () => {
        const overview = makeOverviewEnvelope({
            total_guilds: 48,
            active_sessions: [
                {
                    guild_id: "1",
                    guild_name: "Test Guild",
                    guild_icon_url: "",
                    voice_channel_id: "vc-1",
                    text_channel_id: "tc-1",
                    member_count: 3,
                    queue_depth: 0,
                    auto_read_vc_chat: true,
                    duration_seconds: 120,
                },
            ],
        });
        const graph = buildInfraTopologyGraph({
            core: makeRailwayInfraSnapshot(),
            web: makeCloudflareInfraSnapshot(),
            overview,
            snapshotNowMs: Date.parse("2026-12-25T08:00:00Z"),
        });

        expect(graph.nodes).toHaveLength(8);
        expect(graph.edges).toHaveLength(7);
        expect(graph.edges.every((e) => e.path.startsWith("M "))).toBe(true);

        const coreEdge = graph.edges.find((e) => e.id === "worker-core");
        expect(coreEdge).toMatchObject({ fromSide: "right", toSide: "left" });

        const volEdge = graph.edges.find((e) => e.id === "core-volume");
        expect(volEdge).toMatchObject({ fromSide: "bottom", toSide: "top" });

        const discordEdge = graph.edges.find((e) => e.id === "core-discord");
        expect(discordEdge).toMatchObject({
            bidirectional: true,
            fromSide: "right",
            toSide: "left",
        });

        const coreNode = graph.nodes.find((n) => n.id === "core");
        expect(coreNode?.inspector.showCoreLoad).toBe(true);
        expect(coreNode?.inspector.showCoreEnvKeys).toBe(true);

        const discordNode = graph.nodes.find((n) => n.id === "discord");
        expect(discordNode?.metric).toContain("Connected");
        expect(discordNode?.metric).toContain("1 VC");
        expect(discordNode?.metric).toContain("48 guilds");
        expect(discordNode?.inspector.rows?.some((r) => r.label === "Active VCs")).toBe(true);
        expect(graph.bounds.right).toBe((discordNode?.x ?? 0) + (discordNode?.width ?? 0));
    });

    it("gracefully handles null snapshots and uncached overview", () => {
        const graph = buildInfraTopologyGraph({
            core: null,
            web: null,
            overview: null,
        });

        expect(graph.nodes).toHaveLength(8);
        const discordNode = graph.nodes.find((n) => n.id === "discord");
        expect(discordNode?.inspector.note).toContain("cached Overview");
    });
});
