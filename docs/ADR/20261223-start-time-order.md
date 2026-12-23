---
date: "2026-12-23"
author: "@motoki317"
status: "accepted"
---

# Context

Sessions and Subagents listed the newest update first. When several sessions ran at once, each updated
every few seconds. Rows kept swapping places, and readers lost the row they were viewing.

# Decision

By default, both tables sort rows by start time, newest first. Equal start times break ties by session
identity. Neither value changes while a session runs, so live updates modify rows in place and only new
sessions add rows. Subagents keeps its tree and applies this order within each set of siblings.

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

We rejected a relative start time such as `3h`. Two sessions from the same evening would look
identical, and the text would change even when nothing happened.
