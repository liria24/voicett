import { defineHandler, defineHead } from "void";
import { requireOwner } from "../server/owner";

export const head = defineHead(() => ({
    title: "Sign in - voicett",
}));

export const loader = defineHandler(async (c) => {
    try {
        await requireOwner(c);
        return c.redirect("/admin");
    } catch {
        // Not signed in or not a verified Bot owner; render login page.
    }

    const errorParam = (c.req.query("error") ?? "").trim().toLowerCase();
    let errorMessage: string | null = null;
    if (errorParam === "forbidden" || errorParam === "bot_owner_required") {
        errorMessage = "This Discord account does not have owner access.";
    } else if (errorParam.length > 0) {
        errorMessage = "Sign-in failed. Try again with a bot owner account.";
    }

    return {
        errorMessage,
    };
});
