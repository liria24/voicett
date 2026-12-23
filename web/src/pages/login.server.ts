import { defineHandler, defineHead } from "void";
import { requireOwner } from "../server/owner";

export const head = defineHead(() => ({
    title: "ログイン - voicett Admin",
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
        errorMessage =
            "この Discord アカウントには voicett の Bot オーナー権限がありません。";
    } else if (errorParam.length > 0) {
        errorMessage =
            "Discord ログインを完了できませんでした。Bot オーナーのアカウントでもう一度お試しください。";
    }

    return {
        errorMessage,
    };
});
