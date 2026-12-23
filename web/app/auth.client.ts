import { oauthProviderClient } from "@better-auth/oauth-provider/client";
import { defineAuthClient } from "vite-hub/auth/vue";

export default defineAuthClient({
    plugins: [oauthProviderClient()],
});
