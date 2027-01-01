---
date: "2026-12-23"
author: "@motoki317"
status: "accepted"
---

# Context

[One input model](./_20261222-one-input-model.md) gave the wheel and the arrow keys one meaning, but it
kept a letter key for every command that arrows could not express. A reader needed the key bar as a
legend for those letters, and a reader with only the pointer or only the arrows had two systems to
learn. The key bar and the header panel took six rows from every screen.

# Decision

[Select only rows](./20270101-select-only-rows.md) replaces the focus on controls below. The arrow keys
stay on the rows, `tab` still switches tabs, and `/`, `home`, and `end` are keys again. Only the pointer
runs the other controls.

The pointer alone or the arrow keys, `tab`, `enter`, and `esc` alone run the whole TUI. We removed every
other key except `?` and `ctrl+c`, the key bar, and the header panels. An Overview tab shows the values
of each former header with their labels.

**Every command is a control on the screen where it acts**, such as a checkbox, a choice, or a column
header. Rendering binds the same function to the control's cells and to `enter`, so a click and the
keyboard cannot differ. A command that is a preference is a flag (`--theme`). We removed the wrap switch,
because without wrapping the end of a long line was out of reach.

**The focus is on one content row or on one control.** `↑` and `↓` move through the rows, and `↑` on
the first row goes on through the control rows above, and finally to `? help`. Control rows stay in
place while the content scrolls. `←` closes an open row, and on any other row it goes to the control
that the reader used last, because `↑` alone would need thousands of presses from the end of a long
list. `↓` or `esc` returns to the same content row. `tab` belongs to the tabs only.

The wheel moves the content focus and stops at both ends. A click on a control does not take the focus,
so the next wheel event still scrolls. The filter field is the exception, because it needs the focus for
typing.

A row is one screen row, so a wrapped line has as many rows as it fills. Live updates and rebuilds keep
the focus on its item and its place on the screen. There are two exceptions. A list that shows the end
where [new sessions](./20261223-start-time-order.md) come in keeps showing it while the focus still fits.
On the Timeline, a focus on the last row follows new events. Sorting, and filtering out the focused row,
put the focus where reading the new order starts, because no key jumps there.

**The borders hold what every screen needs**: the way back, the tabs, and the jumps to a far end at the
top, and the path to the open session, the position, and `? help` at the bottom. Each jump appears only
when a page or more hides that end. Keeping jumps in the border prevents rows from moving when a jump
appears. Each jump has its own fixed place, so clicking the same spot twice never runs a different
control.

**`esc` undoes one step**: the focus on a control, then the open screen, then the filter text. On the
top screen with nothing left to undo, it quits. An `esc` within 500 ms of leaving a screen does nothing
on the top screen, and neither do its repeats while the key is held. One press too many on the way back
therefore loses neither the filter nor the app.

**A split escape sequence is not an `esc`.** Every arrow and wheel event starts with the same byte as
`esc`, and a slow connection can split it. Bubble Tea v2 waits 50 ms for the rest.

This record supersedes One input model. It replaces the keys, but not the other rules, of
[Table sorting](./20260722-table-sorting.md), [Bulk fold default](./20260723-bulk-fold-default.md), and
[Collapsed Timeline start](./20261002-collapsed-timeline-start.md).

# Alternatives

We rejected a second `esc` to confirm the quit, because every deliberate quit would then take two
presses. The guards cover the accidental ones.

We rejected `tab` as the key that walks all controls, because the tabs would then need another key.

We rejected a compact header line that names the session, because the border has room for it.

We rejected a wheel that enters the controls. One notch too many at the top of a list would focus the
filter field, and the next click or key would act on it.
