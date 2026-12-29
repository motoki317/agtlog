---
date: "2026-12-23"
author: "@motoki317"
status: "accepted"
---

# Context

[Cost views](./_20261222-cost-views.md) split the cost by one dimension at a time and rejected time as a
dimension. Two common questions need more: "what did each model cost per month" and "which agent spent
it yesterday". The summary cache could not answer them, because its request ledger had no times.

# Decision

**Dimensions combine.** Checkboxes above the table turn each one on or off: month, day, agent, session,
and model on the top screen, and month, day, own/subagents, and model in a session. The defaults are
agent and model.

The rows form an outline. The first row is the total, and each checked dimension adds a level below it, in
the order of the checkboxes. Dates come first, because the reader picks a period and then asks what
happened in it. Within a group, dates run newest first, own comes before subagents, and everything else
is costliest first. A group can be folded, because with thousands of sessions under one month the month
before would be out of reach. Month and day are two units of one dimension, so checking one unchecks the
other, and both can be off.

A share is a part of the row's own group, so the agents of one day add up to 100%. The bar compares a row
with the costliest group of the first level, so bars compare across the whole table.

**One function builds every combination** from the request ledger, and it counts only the requests that
the session [owns](./20260724-cross-session-cost-dedup.md). Each level therefore adds up to the total that
Overview shows, in dollars and in tokens, and a test checks every combination. A session without a
billed request has no row.

The `~` and `!` markers also count only owned requests. The session list can show an extra marker
because it uses the `estimated` and `complete` fields of the [CLI contract](../cli.md). Those fields
cover every logged model, including models used only by replayed requests.

**The date is when the request was billed**, not when its session started or last changed. The ledger
stores the Unix second at which the agent logged each request, and agtlog computes the day in the local
time zone when it shows the table. A changed time zone therefore needs no reparse. An
[unreconciled Codex segment](./20260905-codex-counter-segments.md) is one sum over many requests, so it has
no single time and shows as `no date`, last.

In a session, rate lines explain each model only while model is the only checked dimension. They multiply
tokens by rates only for requests without a logged charge. A `logged cost` line adds the charges the log
supplied, and a `replayed` line subtracts what another session owns. Notes below the table
explain the total for every combination: replay owners, unattributed Codex usage, and estimates.

This record supersedes Cost views.

# Consequences

On about 3,000 local sessions with 160,000 requests, the stored times grew the summary cache by 4.4%, from
163 MB to 170 MB, and did not change the start time measurably. Building a table with all five
dimensions, more than the checkboxes combine, took 16 ms.

# Alternatives

We rejected a cost per day in the summary. It would fix the time zone at parse time and store the same
sums twice.

We rejected days nested in months. A day already names its month, so the extra level would only be one
more layout to learn.

We rejected one column per dimension. Four columns do not fit in 80 cells, and a flat table has no
subtotals.

We rejected shares of the grand total for nested rows, because the agents of one day would all show
`<1%`.
