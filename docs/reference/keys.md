# Terminal keys

Use the mouse or the arrow keys. Every command in the key bar and in the help (`?`) is a clickable button that runs that command.

## `↑`, `↓`, wheel

Move the focus one row. At the top or bottom edge, the focus stays in place and the rows scroll. In an item, scroll one row.

## `←`, `→`

Switch to the previous or next view, or click a tab or a dimension.

- Top screen: Sessions, then Cost by agent, session, and model.
- In a session: Timeline, then Cost by model and by own/subagents, then Subagents.

## `enter`, click

Click a row to focus it. Press `enter` or click the focused row again to open the session, event, or subagent.

## `esc`

Go back from a session or an item, or close the help. In the list filter, `esc` cancels and `enter` accepts.

## `pgup`, `pgdn`, `home`, `end`

Move one page, or go to the first or last row. When the newest row is at least one page away, a `latest` button in the panel border jumps there. On the Timeline, `end` resumes following new events.

## `space`, `e`

`space` folds or unfolds the focused Timeline event, and clicking `▸` or `▾` does the same. `e` expands or collapses all events, including events that arrive later.

## `/`, `a`

On the top screen, `/` filters by agent, project, or title, and `a` cycles the agent filter. Cost views follow both filters.

## `s`, `S`

`s` sorts Sessions or Subagents by the next column, and `S` reverses the sort. Click a column header once to sort, again to reverse, and a third time to clear the sort.

## `w`, `T`, `t`

- `w`: toggle line wrapping in a session or an item.
- `T`: switch between relative and absolute time on Sessions, Timeline, and Subagents.
- `t`: cycle color themes (except in mono).

## `r`

Refresh the session list (on the top screen).

## `q`, `ctrl+c`

Quit. While typing a filter, use `ctrl+c`.

## Select and copy text

agtlog receives mouse drags, so hold `shift` while dragging to select text with the terminal. In iTerm2, hold `option` instead.
