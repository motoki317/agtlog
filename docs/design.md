# Interface design

Give each view one question: what is here (Overview), which sessions cost what (Sessions), where the
money went (Cost), what happened (Timeline), which subagents ran (Subagents), or what one event
contains (item). The [mono golden frames](../internal/tui/testdata) pin contents, labels and order.
Regenerate them with `go test ./internal/tui -update` after intentional layout changes. See [terminal
keys](reference/keys.md) for the user's side and [settings](reference/settings.md#terminal-ui) for
flags.

## Screen structure

Every screen is one `frame` that fills the terminal with one panel:

- **Top border:** `‹ back`, the tabs, and at the right the jumps to a far end.
- **Control rows:** the controls that act on the open tab. They stay in place while the content scrolls.
- **Content rows.**
- **Bottom border:** the path to the open session, the position, and `? help`.

Give each control in a border its own fixed spot, and leave that spot empty while the control is
hidden.

Add no header panel and no key bar. Put a value that describes the whole screen in its Overview, with a
label.

When height runs out, drop the control rows from the last one up, and always keep one content row. When
width runs out, drop the jumps, then show only the active tab and `›` for the next one. Wrap a control
row instead of cutting it. Cut the path from its left, and drop the position before the name of the open
session becomes unreadable.

## Input

Follow [controls on screen](ADR/20261223-controls-on-screen.md): the pointer alone runs everything. Make
a new command a `control` in a control row of the screen where it acts. [Select only
rows](ADR/20270101-select-only-rows.md) with the arrow keys and the wheel, and give no control the
focus except a field for typing. Help explains only what no screen
label can, such as the signs beside a cost. Add no key, and make a preference a flag. Order the control
rows by scope: what narrows every tab first, column headers last.

[Let time run downward](ADR/20261223-start-time-order.md) in Sessions, Subagents and the Timeline.
Reading a list starts at its last row while a time column sorts ascending, and at its first row
otherwise. Put the focus there when the list opens, when it is sorted, and when the focused row is gone,
such as behind a filter.

Keep one focus visible. Restore it by item and screen row after a rebuild, a live update or a view
change. If the window of a list shows the end where reading starts, keep it there, so that a new row
appears. On the Timeline, follow the tail only while the last row has the focus, because a text must not
move while it is read. Offer `↑ top` and `↓ bottom` on every screen, each only when a full page or more
hides that end.

## Width and glyph safety

Sanitize log text with `model.TerminalText` or `model.TerminalLine` **before** measuring it. Fit
plain text first with `fitPlain`, or with `truncate` and `cells.StringWidth`, style last.
Never fit styled text. A `frame` uses the styled form of a `panelLine` only when its plain form fills
the width exactly. Pad a selected row to full width and apply selection once.

Titles, paths and tables truncate. Timeline bodies, compaction and system rows without metrics, Cost
notes, Overview values, help and item rows wrap. Other event headers stay on one line: truncate the
description before the right-aligned metrics.

Add new glyphs to `TestUIGlyphsHaveStableDisplayWidths`. Use ASCII borders if any rounded border
glyph measures other than one cell. Use ASCII `!`, not an emoji-width warning sign.

## Color and emphasis

Color must have a counterpart in text, glyphs or layout. Bracket the chosen tab, mark a
checkbox with `x`, and underline the filter field. Use the key-hint color for a control that runs a
command, and the plain color for an unselected choice. In a control row, mute only the
labels, so that muted text is never a control.

Give each agent a distinct color in every palette. Color only its short identity label and the bar of a
cost that is all its own, never ordinary prose such as a title. Use bold key-hint color for `you:`,
bold header color for tools, accent for subagents, Workflows and advisors, and muted color, not faint,
for secondary labels such as thinking and harness. Distinguish typed prompts from harness, system,
compaction and usage by background. Selection overrides both tints.

On unselected list rows, accent the descendant count, mute the times, and distinguish
estimated cost from a model missing pricing. Keep diff prefixes in every theme: solid
addition/removal colors and muted context supplement `+`, `-` and space. Mono (non-empty
`NO_COLOR` or ASCII profile) relies on labels, bold and reverse video.

## Overview

Show one value per line, with its label, in groups that a blank line separates: identity first, then
times, then the total cost. Leave out an empty value. Show the start and the last update with their age,
then the duration between them in at most two units. Show the cost only as the total, which equals the
`total` row of Cost, and say in words when a model has no price. The top Overview, like Sessions and
Cost, covers the sessions that the filter leaves visible.

## Session list

Interleave agents, one row per top-level session. Leave out a log without a message or a request. Use
human-scale counts. Cost includes descendants. [Order rows by start
time](ADR/20261223-start-time-order.md), oldest first, so that live updates move none. Show the start as
a date and time, and the last update as an age. `SUBS` excludes [Workflow group
nodes](ADR/20260805-workflow-subagent-groups.md) and stays blank at zero. Show the costliest **own**
model plus the count of others. **Own** excludes descendants.
[**Owned**](ADR/20260724-cross-session-cost-dedup.md) excludes replay billed to an earlier session. Use
the [pricing markers](pricing.md), never `!` for an API error. [Show rows while
logs load](ADR/20261224-show-rows-while-logs-load.md): count the logs in the bottom border, end every
total with "so far", and never move the row that has the focus after the first input. Offer `↻ refresh`
when nothing watches the logs.

Share widths and alignment between headers and rows, with a two-cell cursor and one-cell gaps.
Grow title to its preferred width, then project to its cap, then title again. Drop model, updated,
subs, project and started in order. Shrink title before dropping cost, then agent. Keep the [column
sort cycle](ADR/20260722-table-sorting.md) on header clicks, and retain a sort whose column a resize
hides. Fit its arrow beside a left-aligned label or at the right edge.

## Cost

Show one [outline](ADR/20261223-cost-outline.md) for every combination of the checked dimensions, with
owned cost and tokens whose levels add up to the `total` row. Month and day are one choice, so checking
one unchecks the other. Show the share as a number beside its bar. When space is short, drop the session
count, shorten the names, then drop the token kinds, the bar, and the share in that order. Cut a model
name in the middle, because related models differ at either end. Cut a title at its end.

In a session, put the applied rates under each model while model is the only checked dimension: logged
overrides, the stand-in model of an estimate, and replay. Distinguish no usage from unavailable
pricing. Keep replay owners, unattributed usage and the estimate note below the table for every
combination, because they explain the total.

## Session detail

Name the project, the parent sessions and the open session in the bottom border. Bracket the active
tab. Keep controls that act on one tab, such as `expand all`, on that tab.

### Timeline

Keep events chronological and flat. Indent only an event’s body. Reserve columns for selection,
muted time and fold state. Clock time includes the date for multi-date sessions. Use the
model’s [cleaned event text](cli.md#show) and distinguish [injected
prompts](ADR/20260723-harness-turn-labels.md) from typed prompts.

Request rows report cache reads/writes/uncached input, then output. Show a request’s cost only if
priced and large enough to round to a cent. `ctx` includes the request’s output. A prompt bills
nothing: its `ctx` is the starting context of the first billed request before the next prompt.
Neither value is cumulative. A compaction or a context edit shows the context before and after it, as
`ctx 100k → 20k`. If the log has only the size after, show that one, and if it has only the size before,
show nothing. Subagent rows show recursive tokens and cost. Use an unattributed usage event for a billed
request without content. For an [unreconciled Codex
segment](ADR/20260905-codex-counter-segments.md), omit its request metrics and explain its
authoritative per-model usage below the Cost table. Leave clean segments intact.

[Start collapsed](ADR/20261002-collapsed-timeline-start.md). Give fold markers only to
prompts/replies with multiple nonblank lines or text wider than the fixed preview cap, and tools
with diff, output or multiline input. Indent bodies two cells, and scroll an unfolded body into view.
Order tool previews diff, input, output. Keep file paths in headers instead of repeating file-tool
input. Suppress header previews and summaries already visible below. Bound sections by lines and runes,
retaining head and tail around the omission. `expand all` replaces individual choices for existing and
future rows.

### Subagents

Sort siblings, never the flattened tree. Use the columns and the default order of Sessions. The count
in the tab excludes Workflow group nodes. Elide deep ancestor guides to preserve title space. Drop
model after updated here, because it tells the subagents of one session apart.

### Drill-down

Open subagents on a child Timeline, never inline. Copy `expand all`, the Subagents sort and the checked
Cost dimensions into the child. Back restores the parent unchanged.

### Item view

Open any other Timeline event as an item, and name the event in the top border. Show aligned metadata,
then request arithmetic when present (same rate terms as Cost by model, named stand-in and logged model
before arithmetic, precise total), complete extracted content without preview caps, then the [raw
record](ADR/20260726-always-present-raw-item-records.md) when available.
