import { defineHandler } from "vite-hub/server";

import { serveChangelogAtomFeed } from "../utils/changelog-feed-handler";

export default defineHandler((event) => serveChangelogAtomFeed(event, "en"));
