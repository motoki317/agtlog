# Terminal keys

Use the pointer or the arrow keys. Each works alone, and a click does the same as `enter` on the focused row or control.

| Key | Pointer | Effect |
| --- | --- | --- |
| `↑` `↓` | wheel | Move the focus one row. At the edge of the screen, the rows scroll. |
| `←` `→` | click `▸` or `▾` | Fold or unfold the focused row. |
| `tab` `shift+tab` | click a tab, or `›` if they do not fit | Switch to the next or previous tab. |
| `enter` | click the focused row | Open a session, an event, or a subagent. Fold or unfold a Cost group. |
| `esc` | click `‹ back` | Go back one step. On the first screen, quit. |
| `?` | click `? help` | Show the help. |
| `ctrl+c` | | Quit from any screen. |

## Reach the controls with the keys

Filters, checkboxes, and column headers stand above the rows. Press `↑` on the first row, or `←` on a row that is not unfolded, to move there. `←` and `→` walk along the controls, and `enter` presses the focused one. `↓` or `esc` returns to the row where you were. `? help` comes after the topmost control.

## Filter sessions

Click the filter field and type. The filter matches the agent, the project, and the title, and it applies to Overview, Sessions, and Cost. `enter` returns to the rows and keeps the filter. `esc` or `×` clears it. The agent choice next to the field limits all three tabs to one agent.

## Sort a table

Click a column header in Sessions or Subagents once to sort by that column, again to reverse the order, and a third time to return to the default, the newest start first. That order stays fixed while sessions run. An arrow marks the active sort column.

## Jump to the newest row

When a page or more hides the newest row, `latest` appears in the top border. A Timeline also shows `first`, which jumps to the start of the session. At its last row, a Timeline follows new events.

## Refresh

The session list updates as logs change. With `--no-watch`, or if watching failed, a `refresh` control appears beside the filter.

## Select and copy text

agtlog receives mouse drags, so hold `shift` while you drag to select text with the terminal. In iTerm2, hold `option` instead.
