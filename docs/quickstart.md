# Open your first session

```bash
agtlog --offline
```

Run this in a terminal on a machine where you have used a supported agent. If `agtlog` is not on your `PATH`, unpack the binary for your OS and architecture from [Releases](https://github.com/motoki317/agtlog/releases), then run `./agtlog --offline` from that directory.

The Sessions panel lists your conversations, most recently updated first. Each cost includes the session’s subagents. If the list is empty, check that your logs are in a [home agtlog reads](reference/settings.md#agent-homes).

Press `j` or `↓` to select a session and `enter` to open its Timeline. If the session contains a tool call, select it and press `enter` to inspect it. Press `esc` to go back, `?` for [keys](reference/keys.md), and `q` to quit.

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
