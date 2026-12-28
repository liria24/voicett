---
title: Draft User-Facing Changelog Entry
description: Summarize recent user-facing voicett changes into a Pride Versioning bilingual Markdown draft and save it via upsert_changelog.
---

Draft an end-user changelog entry for voicett following these steps:

1. Call `list_changelog` with `status: "all"` and `limit: 20` to see recent published and draft entries and determine the next Pride Versioning number (starting from `v1.0.0`).
2. Inspect recent changes from local git history (when available) and/or `get_source_control` (`state: "closed"`) since the last published release tag.
3. Filter strictly to end-user-visible changes (Discord Bot features, voice/reading quality improvements, user-facing bug fixes, public Web updates). Exclude internal refactors, CI/CD tweaks, dependency bumps, and `/admin` console-only changes.
4. Write natural, friendly Japanese copy first (`title_ja` <= 100 chars, structured Markdown `body_ja`) and matching natural English copy (`title_en`, structured Markdown `body_en`).
   - Always open `body_ja` and `body_en` with a concise 1-2 sentence plain lead paragraph (no leading heading before it): Discord `/join` panels and Atom feeds automatically extract this first paragraph as the summary.
   - Follow with clear `##` sections and bullet lists for details.
   - Never expose internal implementation terms, PR numbers, commit hashes, raw permission identifiers, or cost details (e.g., `voicevox-go`, `RE2`, `ManageGuild`, `D1`, `OIDC`, `#48`).
5. Choose one or more `categories` (`feature`, `improvement`, `fix`, `announcement`) and `notify_on_join`:
   - `true` for notable features, meaningful quality improvements, or important announcements users should notice in `/join`'s collapsible updates section.
   - `false` for minor polish or small bug fixes that belong on `/changelog` without notifying `/join`.
6. Call `upsert_changelog` with `version` (Pride Versioning `vX.Y.Z`, also used as `slug`), `status: "draft"`, and `notify_review: true`. **Do NOT publish automatically** until the owner reviews and explicitly approves (in `/admin/changelog` or the official Discord review channel).
7. Present the saved draft's version, ID, categories, Japanese/English preview, and a link to `/admin/changelog` for review.
