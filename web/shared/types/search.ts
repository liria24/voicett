export type AdminSearchScope =
    | "all"
    | "pages"
    | "security"
    | "feedback"
    | "changelog"
    | "source"
    | "infra"
    | "settings";

export interface AdminSearchSnippetPart {
    text: string;
    match: boolean;
}

export interface AdminSearchResultItem {
    id: string;
    scope: Exclude<AdminSearchScope, "all">;
    kind: string;
    title: string;
    subtitle?: string;
    snippetParts?: AdminSearchSnippetPart[];
    badge?: string;
    badgeTone?: "neutral" | "warn" | "error" | "ok";
    to: string;
    score?: number;
}

export interface AdminSearchResponse {
    query: string;
    scope: AdminSearchScope;
    engine: "fts5" | "fallback";
    items: AdminSearchResultItem[];
}
