---
date: "2026-12-24"
author: "@motoki317"
status: "accepted"
---

# Context

A start waited for every log before it showed a row. With 6.4 GB of Claude logs and no cached
summaries, which is the state after a parser change, that took 10 seconds. The newest sessions,
which a reader wants most, were ready in the first tenth of a second.

# Decision

Discovery reads the logs in the order of their modification time, newest first. While it runs, it
sends snapshots of what it read. A snapshot is linked and attributed like the final list, so it
differs only in the logs that are missing. A session whose parent is still missing waits for it.
Building a snapshot takes at most about a tenth of the time.

The TUI replaces its list with each snapshot. The focus stays on the newest session until the first
input, because the newest log is often long and arrives late. After that input it stays on its row.
The bottom border counts the logs, and every total says "so far" until discovery completes.

The consumer reads the changes of the follower only after the final snapshot. A change is therefore
always newer than the list that it changes.

A timeline shows percentage progress only for a known summary byte count. Its load ends when
the reader leaves the session. A change of the open log does not
restart a running load, because an active session can change faster than a long log loads. It starts
one more load afterwards.

# Impact

A cost can go down between two snapshots, because the
[owner of a replayed request](./20260724-cross-session-cost-dedup.md) can arrive later.

# Alternatives

We rejected sending each session as it is parsed, because the TUI would then need its own linking of
subagents and its own merge of early changes with late results.

We rejected placeholder rows for unread logs, because a start time and a title need the log.
