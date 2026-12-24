---
date: "2026-07-19"
author: "@motoki317"
status: "accepted"
---

# Context

Claude Code and Codex append to JSONL files while they work. If a session browser shows a stale
snapshot, users must leave the application or refresh it again and again. File notification APIs
can also miss events during directory creation, rename sequences, or watcher overflow. Native
events alone are therefore not a complete source of truth.

The UI must accept updates without resetting the current sort, filter, selected row, list scroll
position, or expanded detail state.

# Decision

The TUI starts with an empty loading model and paints without waiting for discovery. In watch mode,
`Registry.Follow` looks at the logs before one asynchronous `Registry.Discover` builds the
initial snapshot. Watcher changes and the discovery snapshot both reach the TUI as `SessionUpdate`
values.

The watcher used fsnotify and a stat-based rescan every two seconds. [Poll the
logs](./20261224-poll-the-logs.md) replaced both.

A Claude subagent path maps back to its parent session. We parsed each changed session from the
beginning, until [Codex summary checkpoints](./20260822-codex-summary-checkpoints.md) and [Claude part
checkpoints](./20261115-claude-part-checkpoints.md) let a parse resume where the last one ended. For Codex,
the [follow session index](./20260822-follow-session-index.md) rebuilds the Codex session graph from
cached parser output instead of a full discovery.

The list upserts sessions by path, because the parsed session ID can change while an agent appends
to the file. It then reapplies the active sort and filters and restores the selection by agent,
path, and session ID. A matching open detail keeps its expansion and viewport state. If the open
session disappears, the TUI returns to the list.

[Show rows while logs load](./20261224-show-rows-while-logs-load.md) says how the initial snapshot and
the first watcher updates combine.

`--no-watch` skips the follower but still runs the initial discovery asynchronously. Non-TTY output
waits for the snapshot before it prints. The `refresh` control calls `Registry.Discover`, so a manual refresh
uses the same authoritative path as startup.

# Consequences

Active rows update without polling in the UI layer. Full Claude parsing keeps one parser behavior
for startup, refresh, and recovery from a half-written line.

# Impact

`Follower.Close` cancels the follower context first. Path mapping, fingerprints, JSONL parsing, parser finalization, graph
linking, and ownership loops check that context. A single filesystem operation or JSON marshal
finishes before the next context check.

`Follower.Close` waits for the goroutines that the follower owns. The only goroutine that sends
updates closes `Updates()` before `Close` returns, so no sender outlives the channel.

The startup discovery runs in its own goroutine. On cancellation, `discoverAndFollow` returns
without waiting for that goroutine or its parse workers. They send results only to private buffered
channels, so they never block, and process exit reclaims any parse that has not returned.

Watcher tests need real temporary directories and timing margins. UI tests can send `SessionUpdate`
values directly to check stable selection, filtering, sorting, detail replacement, and removal
without filesystem timing.

# Alternatives

We rejected periodic discovery alone, because a short interval repeats directory walks and a long
interval feels stale. The rescan stays only as a recovery path.

We rejected fsnotify without a rescan, because nothing would repair a lost notification or a
directory race.

We deferred offset-incremental JSONL parsing, because it needs persistent parser state, truncation
detection, and graph reconciliation for two formats. We add per-file offsets if refresh latency on
large active transcripts becomes visible.
