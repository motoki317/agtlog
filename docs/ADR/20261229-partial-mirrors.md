---
date: "2026-12-29"
author: "@motoki317"
status: "accepted"
---

# Context

When one copy of an agy conversation grows, discovery keeps both files. Counting every request
in both files charges twice for the shared prefix.

# Decision

We extend the [Codex partial mirror rule](./20260823-extra-agent-home-directories.md) to requests
without a message ID. This replaces the [agy adapter](./20261203-agy-adapter.md) rule that each
copy owns all its requests. Within one agent, we match the session ID, record offset and usage.
The [earliest session](./20260724-cross-session-cost-dedup.md) owns each match.

We keep Claude out of this rule. Its ledger stores no record offsets, so equal token counts at
different positions could match.

# Alternatives

We rejected merging the sessions by ID alone. The files can contain different requests after the
shared prefix.
