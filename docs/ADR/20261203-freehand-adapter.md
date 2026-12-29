---
date: "2026-12-03"
author: "@motoki317"
status: "accepted"
---

# Context

Microsoft's FreeHand CLI keeps each session in a directory `sessions/<id>` below `$FREEHAND_HOME`,
or below `~/.freehand` when that variable is unset. FreeHand uses the directory name as the
session ID. `session.json` holds a copy of that ID, the working directory, the project, the
creation time, and the title.

`log/journal.jsonl` is the append-only record of a session. Each line has a Unix time `ts` and a
`kind`: user and assistant messages, reasoning summaries, tool calls and results, one
`model_call` per billed request, compactions, context edits, rewinds, and others. A tool result
logs the absolute path of the full output file in the session's `log/outputs` directory.

`transcript.json` holds the conversation that FreeHand sends to the model. The model and the person
can rewrite it mid-session. They can remove items, replace items with a summary, or insert items.
FreeHand then logs a `transcript_edit` line with the item counts and token estimates before and
after.

`/fork` creates a new session directory with a copy of the parent's journal and no output files.
Every `model_call` line of the copy repeats a request that the parent already paid for.

# Decision

We read FreeHand logs with an adapter in `internal/source/freehand`. A session is one
`log/journal.jsonl`. Its ID is the session directory name. The title, working directory, and project
come from `session.json`. Without a title there, agtlog uses the first user prompt without the
`<context>` block that FreeHand prepends. A headless run writes that prompt only to `task.md`, and a
later `freehand -c` logs its own prompt in the journal, so agtlog reads `task.md` before the journal.

We never read `transcript.json`. The journal records everything that happened, including content
that a context edit later removed. A context edit appears as a system event that names its actor,
the person when FreeHand logged it between turns and the model otherwise, as FreeHand's own timeline
export (`export.py`) decides. Content that an edit inserted appears only as the tool call that wrote
it, never as a turn. A rewind keeps the rewound events, because their requests were billed, and
marks the rewind.

We skip a `model_call` if a token count is negative or cache reads and writes together exceed
`input_tokens`. Each remaining line bills one request. Its input includes cached and cache-written
tokens. agtlog subtracts `cache_write_tokens` from input and bills them as 5-minute cache creation.
It also sets `InputIncludesCacheRead`, so the calculator subtracts `cached_tokens` before it applies
the input rate. agtlog prices the request with the same rates as the other agents and ignores the
logged `cost_usd`, so FreeHand costs follow the same [cost model](./20260719-cost-model.md) and
[repricing](./20260815-summary-cache-repricing.md) as the other agents. On a session recorded on
2026-12-03 that tested context edits, the summed usage equals the totals in FreeHand's
`.state/meta.json`.

The ledger identity of a request is the SHA-256 digest of its raw journal line. A fork copies the
line byte for byte, so [cross-session deduplication](./20260724-cross-session-cost-dedup.md) gives
the request to the earliest session, and a fork costs only its own requests.

`HasError` marks an API error: a `turn_end` or `finish` line with status `error`, or a
`transcript_revert`, `image_strip`, or `reasoning_strip` line. FreeHand writes the last three when
the API rejects a request, and then removes or reverts the rejected content and goes on.

A tool result shows its output file only when the logged path names this session's directory.
agtlog then opens `log/outputs/<file name>` inside the session directory and requires a regular
file. A copied home therefore keeps its outputs, and no logged path is read outside the session.
A fork's copied lines name the parent's directory, so they show no output.

All FreeHand times are in UTC. The journal logs Unix times, which carry no offset. agtlog also
converts the `session.json` creation time to UTC, so the start and update times of one session
use one offset.

# Alternatives

We rejected `transcript.json` as the source of the timeline. It loses the content that the model
removed, and it shows inserted content as turns that never happened.

We rejected the logged `cost_usd`, because it uses FreeHand's rates, which a repricing cannot
update, and it would make FreeHand costs incomparable with the other agents.

We rejected the `id` in `session.json` as the session ID. FreeHand itself uses the directory name. A
session copied to a new directory keeps the old `id`, so the copy would collide with the original.

We rejected opening the logged output path as it stands. It breaks a home copied to another path,
and it reads files outside the session directory.
