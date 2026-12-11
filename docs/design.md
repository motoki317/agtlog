# Interface design

Give each screen one question: which sessions cost what (list), what happened (Timeline), where
the cost went (Overview), or what one event contains (item). The [mono golden
frames](../internal/tui/testdata) pin panel contents, labels and section order. Regenerate them
with `go test ./internal/tui -update` after intentional layout changes. See [terminal
keys](reference/keys.md) for bindings and [settings](reference/settings.md#terminal-ui) for flags.

## Screen structure

Fill the terminal with rounded panels. Put the position counter in the bottom border on overflow.
End with one unbordered key bar, except in help, which replaces the screen. Drop hints in priority
order: keep open longest on the list and always keep back in detail and item views. Use single
terminal or Vim keystrokes. Reuse the focused row or column rather than adding shortcuts, and
include each binding in that screen’s help.

When height runs out, build one compact panel with both borders rather than cropping the frame.
Keep a key line if it fits. Prioritize filter input, summary and one row on the list. In detail,
prioritize title, branch/cost, agent, then active-tab rows. Resize every viewport and its columns,
including parents on `detailStack`. New drill-down views implement `detailScreen`.

## Width and glyph safety

Sanitize log text with `model.TerminalText` or `model.TerminalLine` **before** measuring it. Fit
plain text first (`ansi.Truncate`, then pad by `ansi.StringWidth`, as in `fitPlain`), style last.
Never fit styled text. `renderPanel` can use a `panelLine`’s styled form only when its plain form
fills the inner width exactly. Pad a selected row to full width and apply selection once.

Titles, key bars and tables truncate. Wrap Timeline bodies, compaction and system rows, Overview
cost blocks and notes, and item rows by default. Truncate them when wrapping is off. Other event
headers stay on one line: truncate the description before the right-aligned metrics.

Add new glyphs to `TestUIGlyphsHaveStableDisplayWidths`. Use ASCII borders if any rounded border
glyph measures other than one cell. Use ASCII `!`, not an emoji-width warning sign.

## Color and emphasis

Color must have a counterpart in text, glyphs or layout. Give each agent a distinct color in every
palette. Color the short identity label, never ordinary prose (the Session panel’s agent line is
the exception). Use bold key-hint color for `you:`, bold header color for tools, accent for
subagents, Workflows and advisors, and muted color, not faint, for secondary labels such as
thinking and harness. Distinguish typed prompts from harness, system, compaction and usage by
background. Selection overrides both tints.

On unselected list rows, accent the descendant count, mute age and turns, and distinguish
estimated cost from a model missing pricing. Keep diff prefixes in every theme: solid
addition/removal colors and muted context supplement `+`, `-` and space. Mono (non-empty
`NO_COLOR` or ASCII profile) relies on labels, bold and reverse video. Identify it in the summary
and neither offer nor honor theme cycling.

## Session list

Interleave agents, one row per top-level session. Use human-scale counts and relative age by
default. Turns and cost include descendants. `SUBS` excludes [Workflow group
nodes](ADR/20260805-workflow-subagent-groups.md) and stays blank at zero. Show the costliest
**own** model plus the count of others. **Own** excludes descendants.
[**Owned**](ADR/20260724-cross-session-cost-dedup.md) excludes replay billed to an earlier
session. Use the [pricing markers](pricing.md#read-the-estimate), never `!` for an API error.
Summarize visible sessions, mark either filter, show discovery progress instead of premature
totals, and offer retry on failure.

Share widths and alignment between headers and rows, with a two-cell cursor and one-cell gaps.
Grow title to its preferred width, then project to its cap, then title again. Drop model, turns,
subs, project and age in order. Shrink title before dropping cost, then agent. Keep the [column
sort cycle](ADR/20260722-table-sorting.md) independent of focus: start focus on agent, move to the
nearest visible column on resize, and retain a hidden sort. Fit its arrow beside a left-aligned
label or at the right edge. Sort age by timestamp even in absolute-time mode. New columns get no
dedicated sort key.

## Session detail

Keep project and ancestors in the breadcrumb. Under width pressure, drop the working directory
before the other agent-line fields and collapse cost splits to the total before dropping leading
fields. Keep Timeline before Overview, bracket the active tab, mute the inactive one and drop it
first.

### Timeline

Keep events chronological and flat. Indent only an event’s body. Reserve columns for selection,
muted time and fold state. Absolute time includes the date for multi-date sessions. Use the
model’s [cleaned event text](cli.md#show) and distinguish [injected
turns](ADR/20260723-harness-turn-labels.md) from typed prompts.

Request rows report cache reads/writes/uncached input, then output. Show a request’s cost only if
priced and large enough to round to a cent. `ctx` includes the request’s output. A prompt bills
nothing: its `ctx` is the starting context of the first billed request before the next prompt.
Neither value is cumulative. Compaction has no metrics. Append post-compaction context to the text
only if logged. Subagent rows show recursive tokens and cost. Use an unattributed usage event for
a billed request without content. For an [unreconciled Codex
segment](ADR/20260905-codex-counter-segments.md), omit its request metrics and explain its
authoritative per-model usage in Overview. Leave clean segments intact.

[Start collapsed](ADR/20261002-collapsed-timeline-start.md). Give fold markers only to
prompts/replies with multiple nonblank lines or text wider than the fixed preview cap, and tools
with diff, output or multiline input. Indent bodies two cells. Order tool previews diff, input,
output. Keep file paths in headers instead of repeating file-tool input. Suppress header previews
and summaries already visible below. Bound sections by lines and runes, retaining head and tail
around the omission. Bulk fold replaces individual choices for existing and future rows.

### Overview

Use the [Overview breakdown](ADR/20261001-overview-tab.md): Activity compares own and delegated
work, own-model blocks explain the arithmetic, and the Subagents table preserves the tree.
Activity uses owned tokens and cost, drops tokens first when narrow and needs only the own row
without descendants. Keep replay attribution below Activity. Show full model names, applicable
rates, logged overrides, replay and subtotals. Distinguish no usage from unavailable pricing.
Explain estimates only when an own model uses one.

Sort siblings, never the flattened tree. Use [newest update
first](ADR/20261001-subagent-age-order.md) without an explicit sort. Elide deep ancestor guides to
preserve title space. Drop age then turns. Shrink title and model before dropping model. Shrink
remaining fields to one cell before dropping columns from the right.

### Navigation

Use the [detail line cursor](ADR/20261002-detail-line-cursor.md) for selection, edge scrolling,
tab returns and live updates. Clicks select a logical text line, including wrapped continuations,
without activating it. Preserve its role and highlight across wraps. Timeline actions target the
owning event. Follow the tail only with the last event selected and the viewport at bottom.
Overview sorts the Subagents table regardless of cursor position. Page and wheel scroll
independently of selection.

Open subagents on a child Timeline, never inline. Copy wrap, bulk fold, Subagents sort and column
focus into the child. Back restores the nearest parent unchanged.

### Item view

Open any other Timeline event as an item. Truncate its breadcrumb from the left to keep the event
label visible. Show aligned metadata, then request arithmetic when present (same rate terms as
Overview, named stand-in and logged model before arithmetic, precise total), complete extracted
content without preview caps, then the [raw
record](ADR/20260726-always-present-raw-item-records.md) when available.
