---
date: "2026-12-22"
author: "@motoki317"
status: "superseded"
---

# Context

The [Overview tab](./_20261001-overview-tab.md) held three answers in one scroll: activity, the cost
of the session's own models, and the subagents. It did not show the cost of a model that only
subagents used, and the Sessions list could not show which agent or model cost the most.

# Decision

Detail has three tabs. Timeline is unchanged. Cost shows where the money went, by model for the
whole session tree (default) or by own and subagents. Subagents holds the table that ended Overview.
The top screen has two tabs: Sessions, and Cost by agent (default), session, or model.

Every Cost view uses [owned](./20260724-cross-session-cost-dedup.md) usage, so it leaves out
requests that another session owns. The rows of each dimension add up to the total that the panel
above already shows, in dollars and in tokens. A test compares each dimension with the owned totals
of the sessions. The top Cost tab covers the sessions that the list filters leave visible.

Rows are ordered by cost and cannot be sorted otherwise. Shares are of the known cost: an unpriced
model has tokens and the `!` marker, but adds nothing to the total. Under each model of a session,
the rate lines multiply gross tokens by rates, and a `replayed` line subtracts what another session
owns. Replay owners and unattributed Codex usage stay under own/subagents, because they explain the
session's total and not one model's rate.

[Cost outline](./20261223-cost-outline.md) supersedes this record. It combines the dimensions and adds the
month and the day of each request.

# Alternatives

We rejected a time dimension, because Timeline already shows the cost of each request.

We rejected a total row in the tables, because the panel above already shows the total.

We rejected remembering the last dimension, because one ordered list of views needs no second state.
