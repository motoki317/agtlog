# Open your first session

```bash
agtlog --offline
```

Run this in a terminal on a machine where you have used a supported agent. If `agtlog` is not on your `PATH`, unpack the binary for your OS and architecture from [Releases](https://github.com/motoki317/agtlog/releases), then run `./agtlog --offline` from that directory.

The Sessions tab lists your conversations by start time, with the newest at the bottom. Each cost includes the session’s subagents. If the list is empty, check that your logs are in a [home agtlog reads](reference/settings.md#agent-homes).

Select a session with the mouse wheel, `↑`, or a click. Press `enter` or click the selected row again to open its Timeline. Open a tool call the same way to inspect it.

- `tab`, or a click on a tab: move to Subagents, Cost, and Overview
- `esc`, or a click on `‹ back`: go back, and quit from the first screen
- `?`, or a click on `? help`: open help (see [keys](reference/keys.md))

`--offline` uses embedded and cached rates. For daily use, run `agtlog` to allow [price updates](reference/settings.md#--refresh-prices). Both modes follow new log activity.

## Other ways to install

With Go 1.27.4 or later:

```bash
go install github.com/motoki317/agtlog/cmd/agtlog@latest
```

Or run without installing, with Nix:

```bash
nix run github:motoki317/agtlog
```
