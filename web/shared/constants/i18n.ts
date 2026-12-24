export const PUBLIC_I18N_LOCALES = ["en", "ja"] as const;

export type PublicLocale = (typeof PUBLIC_I18N_LOCALES)[number];

export const PUBLIC_I18N_SOURCE_LOCALE: PublicLocale = "en";

export const PUBLIC_I18N_COOKIE = "voicett_locale";

export const PUBLIC_I18N_CONFIG = {
    locales: PUBLIC_I18N_LOCALES,
    sourceLocale: PUBLIC_I18N_SOURCE_LOCALE,
    cookie: PUBLIC_I18N_COOKIE,
} as const;
