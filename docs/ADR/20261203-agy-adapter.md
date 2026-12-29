---
date: "2026-12-03"
author: "@motoki317"
status: "accepted"
---

# Context

Google's Antigravity CLI (`agy`) keeps its data in `~/.gemini/antigravity-cli`. Each conversation
has a directory `brain/<conversation-id>`. Its `.system_generated/logs/transcript_full.jsonl` holds
one step per line: `USER_INPUT`, `PLANNER_RESPONSE`, `GENERIC` (a tool result), `SYSTEM_MESSAGE`,
and `ERROR_MESSAGE`. The same directory also holds `transcript.jsonl`, a truncated copy, and chunk
files that repeat the same lines.

A `PLANNER_RESPONSE` is one model request. It logs the model, `input_tokens` without cache reads,
`cache_read_tokens`, `output_tokens` with thinking included, and its tool calls without IDs. The
tool results follow as `GENERIC` steps, one per call, in call order. All 7 conversations that we
inspected on 2026-12-03 follow this order.

A subagent is a conversation of its own. The parent records it in
`.system_generated/subagents/<child-id>.json`, a sidecar with the child's role, its workspace, and
`spawnStepIndex`, the index of the `GENERIC` step that answers the `invoke_subagent` call.

Titles and working directories live outside the transcript:

- `annotations/<id>.pbtxt` holds the title as protobuf text. agy updates it while it runs.
- `cache/conversation_metadata.json` holds titles and workspaces for all conversations. agy
  rewrites the whole file at startup.
- `cache/last_conversations.json` maps each workspace to its newest conversation.
- A live index, `conversation_summaries.db`, is SQLite.

Model calls that agy's tools make on their own, such as the summarizer of `search_web`, appear in
no transcript.

# Decision

We read agy logs with an adapter in `internal/source/agy`. A session is one
`transcript_full.jsonl`. A change to any other `.jsonl` file of a conversation maps to that
conversation's `transcript_full.jsonl`, so the watcher refreshes the session whichever file agy
wrote.

Each `PLANNER_RESPONSE` with nonnegative token counts is one billed request: input, cache read, and output tokens as logged, with
cache reads outside input. agy logs no request ID, so the ledger gives its requests no cross-session
identity, and [cross-session deduplication](./20260724-cross-session-cost-dedup.md) never matches
them. We pair `GENERIC` steps with calls in order only until a new `PLANNER_RESPONSE` or a gap
in step indices. After a gap, the transcript cannot tell us which call a result answers.

We set `HasError` only for an `ERROR_MESSAGE` step. A `GENERIC` step with status `ERROR` is a
failed tool call, which the tool result already shows. Counting it would break the meaning of
`has_error` in the [machine-readable CLI](./20260805-machine-readable-cli.md), "this node logged an
API error".

We read titles and workspaces from the plain files only, in this order: the annotation, then
`conversation_metadata.json`, then the first user request. The working directory comes from
`conversation_metadata.json`, then `last_conversations.json`. A child takes its title from the
sidecar role and its directory from the sidecar workspace. agtlog decodes each cache file at most
once per modification time and size, not once per session. A conversation's summary-cache
fingerprint covers only its own values from the two cache files, so the rewrite at agy startup
does not reparse every conversation.

Subagents nest by sidecar claims. Discovery reads every sidecar of a brain directory and links each
child to one parent. If two parents claim one child, the parent whose ID sorts first wins. A claim
that would make a conversation its own ancestor is ignored. Discovery lists only conversations
that no parent claims, and a child appears under its parent as `agy:<root-id>#<child-id>`. A child
whose parent transcript is missing stays top-level. The child's spawn call is the tool call that
the `GENERIC` step at `spawnStepIndex` answers, so the parent's `invoke_subagent` row links to the
child. A transcript change anywhere in a tree refreshes its root session.

When live follow refreshes a parent whose new sidecar claims a conversation that the list shows as a
top-level row, the follower removes that row. This rule lives in the shared watcher, not in the agy
adapter: a refreshed session claims a visible top-level path when the adapter maps that path to
another session.

# Consequences

An agy cost is a lower bound, because tool-internal model calls are not logged.

The watcher queues only `.jsonl` changes. A title change in an annotation or a cache file
therefore appears at the next transcript write, at a manual refresh, or at the next launch. Two
tree changes also wait for a manual refresh or a relaunch: a child that loses its parent, because
the sidecar or the parent transcript was deleted, and a child that moves to another parent. agy
gives each child one parent and rarely deletes conversations.

Discovery reconciles two copies of one conversation in two homes only when they are byte identical,
as for the other agents. Diverged copies stay separate sessions. The terminal UI counts their shared
requests twice. The machine CLI leaves out both copies with an `unaddressable_session` warning,
because they share one ref.

# Alternatives

We rejected reading `conversation_summaries.db`, because it needs a SQLite reader.

We rejected a fingerprint of the two cache files' modification times and sizes. agy rewrites them
at every startup, so agtlog would parse every conversation again after each agy launch.

We rejected an agy-specific topology reconciliation in the watcher. It kept a copy of the claim
graph in the follower and compared it on every write. It could keep stale rows and depended on a
fragile merge. The generic claim rule covers the same case with less state.

We rejected `transcript.jsonl` as the session, because agy truncates it.
