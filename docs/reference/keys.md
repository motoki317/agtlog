# Terminal keys

The arrow keys and the wheel select a row. Everything else on the screen is a click away, and the keys below cover the most common actions.

| Key | Pointer | Effect |
| --- | --- | --- |
| `↑` `↓` | wheel | Select the previous or next row. Both stop at the first and the last row. |
| `home` `end` | click `↑ top` or `↓ bottom` | Select the first or the last row. |
| `←` `→` | click `▸` or `▾` | Fold or unfold the selected row. |
| `tab` `shift+tab` | click a tab, or `›` if they do not fit | Switch to the next or previous tab. |
| `enter` | click the selected row | Open a session, an event, or a subagent. Fold or unfold a Cost group. |
| `/` | click the filter field | Filter the sessions, on the first screen. |
| `esc` | click `‹ back` | Go back one step. On the first screen, quit. |
| `?` | click `? help` | Show the help. |
| `ctrl+c` | | Quit from any screen. |

## Filter sessions

Press `/` or click the filter field, and type. The filter matches the agent, the project, and the title, and it applies to Overview, Sessions, and Cost. `enter`, `esc`, or selecting a row returns to the rows and keeps the filter. A second `esc`, or `×`, clears it.

## Sort a table

Click a column header in Sessions or Subagents once to sort by that column, again to reverse the order, and a third time to return to the default, by start time with the newest at the bottom. That order stays fixed while sessions run. An arrow marks the active sort column.

## Jump to an end

When a page or more hides the first or the last row, `↑ top` or `↓ bottom` appears in the top border. At its last row, a Timeline follows new events.

## Refresh

The session list updates as logs change. With `--no-watch`, or if watching failed, a `refresh` control appears beside the filter.

## Select and copy text

agtlog receives mouse drags, so hold `shift` while you drag to select text with the terminal. In iTerm2, hold `option` instead.
