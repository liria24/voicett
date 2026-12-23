---
title: Health & Operations Check
description: Produce a concise operational health, uptime, Railway spend, and open-feedback triage report for voicett.
---

Run an operational check on voicett using the available MCP tools:

1. Call `get_overview` to inspect bot health, Discord connectivity, active voice sessions, runtime RSS memory, VOICEVOX residency tier, and 24h request/error rates.
2. Call `get_uptime` with `window: "72h"` to check for recent outages or degraded periods.
3. Call `get_cost` with `range: "24h"` and `include_metrics: false` to check estimated monthly Railway spend, volume usage, and latest deployment status.
4. Call `list_feedback` with `status: "open"` to see if any user bug reports or feature requests need attention.
5. Call `get_source_control` with `state: "open"` and `get_package_updates` with `outdated_only: true` to review open PRs, failing CI runs, security alerts (GitHub + OSV.dev), and outdated dependencies.

Summarize the findings concisely, highlighting any anomalies (errors, downtime, elevated memory/cost, security alerts, failing CI, or open bug reports) first.
