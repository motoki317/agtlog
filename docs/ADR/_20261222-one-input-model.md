---
date: "2026-12-22"
author: "@motoki317"
status: "superseded"
---

# Context

Each screen had several ways to move. Vim letters repeated the arrow keys, and `←`/`→` moved a
column focus in a table but folded an event on the Timeline. The wheel scrolled the view away from
the focus, so the next arrow key jumped back. Tabs, sorting, folding, and most commands had no mouse
action.

# Decision

One input model applies to every screen. `↑`, `↓`, and one wheel event run the same function: they
move the focus one row, and at an edge of the visible rows the focus stays there while the rows
shift. The focus is therefore always visible. `←` and `→` walk one ordered list of views, in which
each dimension of a Cost tab is its own view. `enter`, or a click on the focused row, opens it. A
click on another row focuses it.

A row is one screen row, so a wrapped line has as many rows as it fills. A long paragraph then
scrolls evenly instead of passing in one step. Actions target the event that owns the row.

Live updates and rebuilds keep the focus on its item and its place on the screen. There are two
exceptions. At the top of a list, new rows appear above the focus while it still fits. On the
Timeline, a focus on the last row follows new events.

A letter key exists only for a command that arrows cannot express. Each screen has one list of
commands, which drives the keys, the key bar, the help, and their click targets. The layout that
renders a button also defines its click area.

When at least one page of rows lies between the view and the newest row, a button in the panel
border jumps to it. The border keeps the button off the rows and avoids a layout shift. With a
custom sort the button says `top`, because the first row is then not the newest.

This record supersedes [Detail line cursor](./_20261002-detail-line-cursor.md). It also replaces the
column focus and the sort keys of [Table sorting](./20260722-table-sorting.md), and the `E` and `C`
keys of [Bulk fold default](./20260723-bulk-fold-default.md) and
[Collapsed Timeline start](./20261002-collapsed-timeline-start.md), which `e` now toggles. Their
other rules still apply.

[Controls on screen](./20261223-controls-on-screen.md) supersedes this record. It keeps the movement by
screen row, the visible focus, and the jumps in the border. It removes the letter keys, because each
one still needed a legend on the screen.

# Alternatives

We rejected three rows per wheel event, because the wheel and the arrow keys would then be different
actions.

We rejected keeping Vim keys as aliases, because each screen would have to document and test two
systems.

We rejected `←` and `→` for folding or column focus. The arrows would then change meaning by screen,
and tabs would need another key.

We rejected releasing the mouse for text selection, because terminals already select text with
`shift` held (`option` in iTerm2).
