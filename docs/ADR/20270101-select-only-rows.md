---
date: "2027-01-01"
author: "@motoki317"
status: "accepted"
---

# Context

[Controls on screen](./20261223-controls-on-screen.md) let the arrow keys walk from the first row through
every control above it, and the wheel stop there. The two inputs therefore differed, and one `↑` too many
left the rows, in the end for `? help` at the opposite edge of the screen.

# Decision

**The arrow keys and the wheel select rows and nothing else**, on every screen, through one function.
Both stop at the first and the last row. `←` and `→` only fold and unfold the selected row.

Controls take no focus. The filter field is the exception, because it needs the keys for typing. It
takes them on a click or on `/`, and selecting a row gives them back.

We added `/`, `home`, and `end`, because without them the keyboard could not filter, and could leave a
long list only row by row. Expanding all events, sorting, the other checkboxes, and refreshing need the
pointer.

# Alternatives

We rejected a wheel that enters the controls as the arrows did. A fast wheel would run past the first
row every time, and the next key would then act on a control instead of the row.

We rejected a letter key for each action that now needs the pointer. Nobody has missed one yet, and the
letters are what [controls on screen](./20261223-controls-on-screen.md) removed.
