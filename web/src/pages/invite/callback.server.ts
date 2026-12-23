import { defineHandler, defineHead } from "void";
import type { EnvRecord } from "../../server/env";
import {
    INVITE_STATE_COOKIE_NAME,
    buildClearInviteStateCookie,
    buildInviteRedirectUri,
    exchangeDiscordInviteCode,
    parseCookieValue,
    verifySignedInviteState,
} from "../../server/invite-oauth";
import type { InviteCallbackProps } from "../../types/dashboard";

export const head = defineHead<InviteCallbackProps>((_c, props) => {
    const prefix =
        props.status === "success"
            ? "追加完了"
            : props.status === "cancelled"
              ? "追加キャンセル"
              : "招待エラー";
    return {
        title: `${prefix} - voicett`,
    };
});

export const loader = defineHandler(async (c): Promise<InviteCallbackProps> => {
    const env = c.env as unknown as EnvRecord;
    const reqUrl = new URL(c.req.url);
    const isSecure = reqUrl.protocol === "https:";

    c.header("Set-Cookie", buildClearInviteStateCookie(isSecure));
    c.header("Cache-Control", "no-store");
    c.header("Referrer-Policy", "no-referrer");

    const errorParam = (c.req.query("error") ?? "").trim();
    if (errorParam === "access_denied") {
        return {
            status: "cancelled",
            heading: "Bot の追加をキャンセルしました",
            message:
                "Discord 側で追加がキャンセルされました。いつでも下のボタンからやり直せます。",
        };
    }
    if (errorParam.length > 0) {
        return {
            status: "error",
            heading: "Bot を追加できませんでした",
            message:
                "認証を完了できませんでした。時間をおいてもう一度お試しください。",
        };
    }

    const queryState = c.req.query("state");
    const cookieState = parseCookieValue(c.req.header("cookie"), INVITE_STATE_COOKIE_NAME);
    const stateValid = await verifySignedInviteState(env, queryState, cookieState);
    if (!stateValid) {
        return {
            status: "error",
            heading: "セッションの有効期限が切れました",
            message:
                "安全のため確認用セッションが無効になっています。お手数ですがもう一度招待リンクを開き直してください。",
        };
    }

    const code = (c.req.query("code") ?? "").trim();
    const fallbackGuildId = (c.req.query("guild_id") ?? "").trim();
    const validSnowflake = /^\d{17,22}$/.test(fallbackGuildId) ? fallbackGuildId : "";

    if (!code) {
        return {
            status: "error",
            heading: "認証コードが確認できませんでした",
            message:
                "Discord からの応答が不完全でした。お手数ですがもう一度招待をお試しください。",
        };
    }

    const redirectUri = buildInviteRedirectUri(c.req.url, env);
    const exchanged = await exchangeDiscordInviteCode(env, code, redirectUri);
    const guildId = exchanged?.id || validSnowflake || undefined;
    const guildName = exchanged?.name;

    return {
        status: "success",
        heading: guildName ? `${guildName} に voicett を追加しました！` : "voicett を追加しました！",
        message:
            "準備は完了です。Discord のボイスチャンネルへ参加した状態でコマンドを実行すると、すぐに読み上げを始められます。",
        guildName,
        guildId,
        guildIconUrl: exchanged?.iconUrl,
        discordServerUrl: guildId ? `https://discord.com/channels/${guildId}` : "https://discord.com/app",
    };
});
