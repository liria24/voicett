import { defineDatabase } from "vite-hub/database";

export default defineDatabase({
    cloudflare: {
        binding: "DB",
        databaseId: "047f929a-6fcd-4897-b4f6-f5f46e00fbaf",
        databaseName: "voicett-web",
    },
    schema: {},
});
