# Interface design

Give each view one question: which sessions cost what (Sessions), where the money went (Cost), what
happened (Timeline), which subagents ran (Subagents), or what one event contains (item). The [mono golden
frames](../internal/tui/testdata) pin panel contents, labels and section order. Regenerate them
with `go test ./internal/tui -update` after intentional layout changes. See [terminal
keys](reference/keys.md) for bindings and [settings](reference/settings.md#terminal-ui) for flags.

## Screen structure

Fill the terminal with rounded panels. Put the position counter in the bottom border on overflow.
End with one unbordered key bar, except in help, which replaces the screen. Drop hints in priority
order, but always keep help, and back in detail and item views.

When height runs out, build one compact panel with both borders rather than cropping the frame.
Keep a key line if it fits. Prioritize filter input, summary and one row on the list. In detail,
prioritize title, branch/cost, agent, then active-tab rows. Resize every viewport and its columns,
including parents on `detailStack`. New drill-down views implement `detailScreen`.

## Input

Follow [one input model](ADR/20261222-one-input-model.md): one wheel event is `↑` or `↓`, `←` and `→`
walk the views, and `enter` or a click on the focused row opens. Add a letter key only for a command
that arrows cannot express, never for movement or for one column. Put each command in `commands()`,
which feeds the key bar, help and click targets, and bind each other click target where its row, tab,
header or fold marker is rendered.

Keep the focus visible. Restore it by item and screen row after a rebuild, a live update or a view
change. At the top of a list, let new rows appear above it. On the Timeline, follow the tail while
the last row has the focus. Offer the jump button in the panel border only when a full page or more
separates the view from the newest row.

## Width and glyph safety

Sanitize log text with `model.TerminalText` or `model.TerminalLine` **before** measuring it. Fit
plain text first (`ansi.Truncate`, then pad by `ansi.StringWidth`, as in `fitPlain`), style last.
Never fit styled text. `renderPanel` can use a `panelLine`’s styled form only when its plain form
fills the inner width exactly. Pad a selected row to full width and apply selection once.

Titles, key bars and tables truncate. Wrap Timeline bodies, compaction and system rows, Cost
rate lines and notes, and item rows by default. Truncate them when wrapping is off. Other event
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

On unselected list rows, accent the descendant count, mute age and steps, and distinguish
estimated cost from a model missing pricing. Keep diff prefixes in every theme: solid
addition/removal colors and muted context supplement `+`, `-` and space. Mono (non-empty
`NO_COLOR` or ASCII profile) relies on labels, bold and reverse video. Identify it in the summary
and neither offer nor honor theme cycling.

## Session list

Interleave agents, one row per top-level session. Use human-scale counts and relative age by
default. Steps and cost include descendants. `SUBS` excludes [Workflow group
nodes](ADR/20260805-workflow-subagent-groups.md) and stays blank at zero. Show the costliest
**own** model plus the count of others. **Own** excludes descendants.
[**Owned**](ADR/20260724-cross-session-cost-dedup.md) excludes replay billed to an earlier
session. Use the [pricing markers](pricing.md#read-the-estimate), never `!` for an API error.
Summarize visible sessions, mark either filter, show discovery progress instead of premature
totals, and offer retry on failure.

Share widths and alignment between headers and rows, with a two-cell cursor and one-cell gaps.
Grow title to its preferred width, then project to its cap, then title again. Drop model, steps,
subs, project and age in order. Shrink title before dropping cost, then agent. Keep the [column
sort cycle](ADR/20260722-table-sorting.md) on header clicks, and retain a sort whose column a resize
hides. Fit its arrow beside a left-aligned
label or at the right edge. Sort age by timestamp even in absolute-time mode.

## Cost

Use the [Cost views](ADR/20261222-cost-views.md) on both the top screen and in detail: one row per
group, costliest first, with owned cost and tokens that add up to the total in the panel above. Show
share as a number beside its bar. When space is short, drop counts, project and the bar first, then
shorten long names in the middle, and drop token kinds last, because cache reads often explain most
of the cost.

In detail, put the applied rates under each model: logged overrides, the stand-in model of an
estimate, and replay. Distinguish no usage from unavailable pricing. Explain estimates only when a
model uses one. Keep replay owners and unattributed usage below the own/subagents rows.

## Session detail

Keep project and ancestors in the breadcrumb. Under width pressure, drop the working directory
before the other agent-line fields and collapse cost splits to the total before dropping leading
fields. Bracket the active tab, mute the others and drop them first.

### Timeline

Keep events chronological and flat. Indent only an event’s body. Reserve columns for selection,
muted time and fold state. Absolute time includes the date for multi-date sessions. Use the
model’s [cleaned event text](cli.md#show) and distinguish [injected
prompts](ADR/20260723-harness-turn-labels.md) from typed prompts.

Request rows report cache reads/writes/uncached input, then output. Show a request’s cost only if
priced and large enough to round to a cent. `ctx` includes the request’s output. A prompt bills
nothing: its `ctx` is the starting context of the first billed request before the next prompt.
Neither value is cumulative. Compaction has no metrics. Append post-compaction context to the text
only if logged. Subagent rows show recursive tokens and cost. Use an unattributed usage event for
a billed request without content. For an [unreconciled Codex
segment](ADR/20260905-codex-counter-segments.md), omit its request metrics and explain its
authoritative per-model usage in Cost by own/subagents. Leave clean segments intact.

[Start collapsed](ADR/20261002-collapsed-timeline-start.md). Give fold markers only to
prompts/replies with multiple nonblank lines or text wider than the fixed preview cap, and tools
with diff, output or multiline input. Indent bodies two cells. Order tool previews diff, input,
output. Keep file paths in headers instead of repeating file-tool input. Suppress header previews
and summaries already visible below. Bound sections by lines and runes, retaining head and tail
around the omission. Bulk fold replaces individual choices for existing and future rows.

### Subagents

Sort siblings, never the flattened tree. Use [newest update
first](ADR/20261001-subagent-age-order.md) without an explicit sort. Elide deep ancestor guides to
preserve title space. Drop age then steps. Shrink title and model before dropping model. Shrink
remaining fields to one cell before dropping columns from the right.

### Drill-down

Open subagents on a child Timeline, never inline. Copy wrap, bulk fold and Subagents sort into the
child. Back restores the nearest parent unchanged.

### Item view

Open any other Timeline event as an item. Truncate its breadcrumb from the left to keep the event
label visible. Show aligned metadata, then request arithmetic when present (same rate terms as
Cost by model, named stand-in and logged model before arithmetic, precise total), complete extracted
content without preview caps, then the [raw
record](ADR/20260726-always-present-raw-item-records.md) when available.
