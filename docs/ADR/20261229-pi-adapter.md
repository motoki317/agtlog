---
date: "2026-12-29"
author: "@motoki317"
status: "accepted"
---

# Context

[Pi](https://github.com/earendil-works/pi) writes each session to one JSONL file. The first record is a
`session` header with an ID and a working directory. In format 2 and 3, every later line is an entry
with an `id`, a `parentId`, and a `timestamp`. The `parentId` links form a tree: when a user returns
to an earlier point, Pi appends new entries to the same file and keeps the abandoned branch.

A fork or a clone copies entries into a new file. It keeps the ID and timestamp of each entry, but
rewrites `parentId` links and labels. When Pi opens a file in an old format, it rewrites the file in
place.

A model can run on more than one provider, and the rate depends on the provider. Pi logs the cost of
each request in dollars from its own rate table, and marks a provider-reported total with
`totalFromProvider`. A model without a rate has a logged cost of zero.

Pi core has no subagents. Extensions add them, and each extension stores them in its own format.

We checked this behavior with Pi 1.12.0 against a local mock model server on Linux.

# Decision

We read Pi with an adapter in `internal/source/pi`. We skip malformed lines and require a
`session` header with an ID as the first valid JSON record. We read versions 1–3 (missing means
1) and report a parse error for other versions so `list` warns. agtlog reads
`sessions/*.jsonl` and `sessions/*/*.jsonl` below the agent directory. Deeper files belong to
extensions, and Pi can already have added their usage to the parent session. When
`PI_CODING_AGENT_SESSION_DIR` is set, agtlog reads only `*.jsonl` directly inside that directory.

The timeline follows file order across all branches, not only the current branch, because abandoned
branches were billed. A system row marks each entry whose `parentId` points to an earlier entry or
explicitly to `null`. A missing `parentId` is not a rewind.

Billable requests come from assistant messages and from the usage carried by tool results,
compactions, branch summaries, and `usage` entries. Compactions, tool results, and all `usage` entries
except `cache_warm` can combine calls. Their usage has no single context size and selects no
[price tier](./20261008-context-length-price-tiers.md). A core `compaction` or `branch_summary`
entry (where `fromHook` is false) falls back to the last selected model when it has no model name.
Tool-result, `usage`, and `fromHook` summary entries without a model name stay unnamed.

We take any logged cost above zero, and any cost with `totalFromProvider`, including zero. For a
zero without `totalFromProvider` or a missing cost, agtlog applies its own rates, because Pi also
logs zero for a model that it cannot price. The [price table](./20260719-cost-model.md) keys rates
only by model, not by provider.

The identity of a top-level request is the ID and timestamp of its entry, plus the response ID when
present. An inline child request extends the SHA-256 hash of its enclosing entry's identity with its
result and message indices. [Cross-session deduplication](./20260724-cross-session-cost-dedup.md)
then assigns a copied request to the earliest session.

Nested tool calls appear in the outer tool's output, not as extra steps or events.

We read the subagents of the example extension that Pi ships. It stores child messages inside
`toolResult.details.results[].messages`, to any depth, and agtlog reads up to 32 levels. agtlog
ignores the extension's subtotals. If any child message contributes a request, even at a deeper
level, we also skip the enclosing tool result's usage to avoid billing it twice.

We parse the whole file after each change and store the size and SHA-256 digest of the bytes read.
If Pi rewrites those bytes before the detail view loads, agtlog returns `source.ErrRecordChanged`.

# Alternatives

We rejected a timeline of the current branch only. It hides requests that were billed.

We rejected applying agtlog's own rates to every request, as the
[FreeHand adapter](./20261203-freehand-adapter.md) does. FreeHand's log names a model with one
price, whereas Pi's price depends on the provider too.

We rejected using the line digest as the request identity, which works for FreeHand. A Pi fork or
clone changes `parentId` in copied lines.

We rejected reading session files written by third-party subagent extensions. Their layouts differ,
and some add child usage to the parent session, so agtlog would count it twice.

We rejected reading `sessionDir` from Pi's settings. A project can set it too, so agtlog would have
to search every project directory. `PI_CODING_AGENT_SESSION_DIR` names the directory instead.
