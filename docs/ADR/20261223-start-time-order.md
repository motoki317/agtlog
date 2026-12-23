---
date: "2026-12-23"
author: "@motoki317"
status: "accepted"
---

# Context

Sessions and Subagents listed the newest update first. When several sessions ran at once, each updated
every few seconds. Rows kept swapping places, and readers lost the row they were viewing.

The Timeline runs downward and opens at its end, as most terminal output does. The two lists ran upward,
so readers had to know a direction for each view.

# Decision

By default, both tables sort rows by start time, oldest first. Equal start times break ties by session
identity. Neither value changes while a session runs, so live updates modify rows in place and only new
sessions add rows. A session without a start time counts as the oldest. Subagents keeps its tree and
applies this order within each set of siblings.

**Time runs downward in every list.** The newest row is at the bottom, and a list opens with the focus on
it. New sessions appear there, as new events do on the Timeline. The first press on `UPDATED` sorts in the
same direction. In any other order, the focus starts on the first row. Cost keeps the newest date first,
because it is read from the total down.

`STARTED` replaces `AGE` and shows the start as a local date and time. `UPDATED` shows the time since
the last update. Clicking `UPDATED` sorts by it, and rows move because the reader asked for that order.
We removed `STEPS` from both tables to make room. The [CLI](../cli.md) still returns the count.

One sort is always active, and its column header shows an arrow, including for the default sort. A
third press on a header returns to the default. Rows with equal values in the sorted column stay in the
default order.

The CLI keeps `updated` as the default for `--sort`. A command prints one snapshot, so nothing moves,
and callers rely on the documented order.

This record supersedes [Subagent age order](./_20261001-subagent-age-order.md). In [Table
sorting](./20260722-table-sorting.md), it replaces the `AGE` column and the unsorted state.

# Alternatives

We rejected delaying row moves when sorting by last update. Rows would still move, only later.

We rejected newest first. It suits a list that opens at its top, but it runs against the Timeline and
most terminal output, and each new session pushes down the rows that the reader looks at.

We rejected a relative start time such as `3h`. Two sessions from the same evening would look
identical, and the text would change even when nothing happened.
