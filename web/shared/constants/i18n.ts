export const PUBLIC_I18N_LOCALES = ["ja", "en"] as const;

export type PublicLocale = (typeof PUBLIC_I18N_LOCALES)[number];

export const PUBLIC_I18N_SOURCE_LOCALE: PublicLocale = "ja";

export const PUBLIC_I18N_COOKIE = "voicett_locale";

export const PUBLIC_I18N_CONFIG = {
    locales: PUBLIC_I18N_LOCALES,
    sourceLocale: PUBLIC_I18N_SOURCE_LOCALE,
    cookie: PUBLIC_I18N_COOKIE,
} as const;
