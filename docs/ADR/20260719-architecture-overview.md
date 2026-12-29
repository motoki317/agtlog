---
date: "2026-07-19"
author: "@motoki317"
status: "accepted"
---

# Context

Claude Code and Codex record similar work in different shapes. Claude Code writes a top-level
session and separate files for its subagents. Codex records `sub_agent_activity` in a rollout and
can place a subagent's transcript in a sibling rollout. If the UI read those formats directly,
discovery, cost rollup, and transcript rendering would each need agent-specific branches.

Session directories can contain hundreds of files, and one transcript can contain thousands of
JSONL records. The list therefore cannot build every timeline at startup. The source logs belong to
the agents that wrote them, so agtlog must leave them unchanged.

# Decision

We route all agents through one pipeline:

```text
internal/source discovery and follow
  -> an adapter per log format
  -> internal/model.Session
  -> internal/cost pricing
  -> the CLI and TUI
```

The pipeline assigns ownership, not separate passes. Adapters call the cost calculator while they
build sessions, but `internal/cost` owns pricing policy and `internal/model` owns the normalized
result.

`internal/source.Registry` asks each adapter for the logs to parse (`Discover`), newest first by
the modification times the adapter reports. A log path identifies one independently refreshable
session tree. It can be a locator below a database path rather than a file. Only the adapter knows
how to parse it. The poll can watch more than discovery lists: for example, agy reports changes
to a child so that the registry can refresh its parent.

A session holds its own usage and a recursive `Subagents` tree. `TotalUsage` and `TotalCost`
include replays. `OwnedUsage` and `OwnedCost` exclude them at every depth.

Discovery parses only the summary that the list needs. Opening a row calls
`Registry.LoadNodeDetail`, which asks the owning adapter to parse the timeline events of that node.
A child with an inline name loads with its parent. Otherwise its path is an independent detail
locator, even when both nodes come from one database. Only Codex needs the registry to link
separately discovered sidecars by ID. Other adapters resolve their own trees.

agtlog treats agent configuration and log roots as read-only. Its only persistent writes are the
summary and pricing caches beneath the XDG cache directory.

# Consequences

An adapter can skip a malformed or partially written record without exposing format details to the
UI.

# Impact

A change to `Session`, usage semantics, or recursive rollup affects every adapter, both TUI views,
and the subcommands that the [machine-readable CLI](./20260805-machine-readable-cli.md) later added.
Adapter tests must therefore cover their native log shape, and model tests must cover recursive
behavior. If a change alters what an adapter stores in a `Session`, the adapter must bump its cache
fingerprint, as [summary cache repricing](./20260815-summary-cache-repricing.md) records.

The read-only invariant limits future features. Editing transcripts, agent settings, or source-log
metadata needs a separate product decision and cannot enter through the cache layer.

# Alternatives

We rejected agent-specific UI models, because every list and detail feature would branch on the
source format. That duplication would carry the most risk in recursive cost accounting.

We rejected a lowest-common-denominator flat record stream, because it discards the subagent tree
that attribution and navigation need.

We rejected eager detail parsing, because the list usually shows many sessions that the user never
opens. Eager parsing turns transcript size into startup latency and memory use.
