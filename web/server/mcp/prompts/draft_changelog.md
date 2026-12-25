---
title: Draft User-Facing Changelog Entry
description: Summarize recent user-facing voicett changes into a natural Japanese-first changelog draft and save it via upsert_changelog.
---

Draft an end-user changelog entry for voicett following these steps:

1. Call `list_changelog` with `status: "all"` and `limit: 20` to see recent published and draft entries and avoid duplicating previously announced changes.
2. Inspect recent changes from local git history (when available) and/or `get_source_control` (`state: "closed"`) since the last published release note.
3. Filter strictly to end-user-visible changes (new Discord commands/controls, voice/reading quality improvements, user-facing bug fixes, public page updates). Exclude internal refactors, CI/CD tweaks, dependency bumps, and `/admin` console-only changes.
4. Write natural, friendly Japanese copy first (`title_ja` <= 100 chars, concise `summary_ja` suitable for Discord `/join` panels in 1–4 short lines, optional `body_ja` for `/changelog` web details). Optionally add matching natural English copy (`title_en`, `summary_en`, `body_en`).
   - Never expose internal implementation terms, PR numbers, commit hashes, raw permission identifiers, or cost details (e.g., `voicevox-go`, `RE2`, `ManageGuild`, `D1`, `OIDC`, `#48`).
5. Choose `notify_on_join`:
   - `true` for notable features, meaningful quality improvements, or important announcements users should notice on `/join`.
   - `false` for minor polish or small bug fixes that belong on `/changelog` without interrupting `/join`.
6. Call `upsert_changelog` with a descriptive kebab-case `slug` and `status: "draft"`. **Do NOT publish automatically** until the owner reviews and explicitly asks to publish (or clicks Publish at `/admin/changelog`).
7. Present the saved draft's slug, ID, Japanese/English preview, and a link to `/admin/changelog` for review.
