# agtlog

See what your coding agents did and what each session cost. agtlog is a terminal UI that reads the logs that Claude Code, Codex, Antigravity CLI (`agy`), [FreeHand](https://github.com/microsoft/FreeHand), [Pi](https://github.com/earendil-works/pi), and [OpenCode](https://github.com/anomalyco/opencode) already keep on your machine. It needs no plugin, proxy, or API key.

![The Sessions tab lists twelve sessions of six coding agents with project, title, model, start time, and cost.](docs/images/sessions.png)

## Start

```bash
nix run github:motoki317/agtlog                               # with Nix
go install github.com/motoki317/agtlog/cmd/agtlog@latest      # with Go 1.27.4 or later, then run `agtlog`
```

Without Nix or Go, extract `agtlog` from the latest release into the current directory, then run `./agtlog`. On a machine other than Linux x86-64, first replace `linux-amd64` in the command with `linux-arm64`, `darwin-arm64` (Apple silicon), or `darwin-amd64` (Intel Mac):

```bash
curl -fsSL https://github.com/motoki317/agtlog/releases/latest/download/agtlog-linux-amd64.tar.gz | tar -xzf - agtlog
```

agtlog opens the list of your sessions, with the newest selected at the bottom. If the list is empty, check whether your logs are in [another directory](docs/reference/settings.md#agent-homes). Press `enter` or click the selected row to see each message, tool call, and subagent of the session:

![The Timeline tab of one session shows user messages, tool calls, an edit, and a subagent, each with its tokens and cost.](docs/images/timeline.png)

In `↑18k/8783/3 ↓1821 · $0.11 · ctx 29k`, the request read 18k tokens from the prompt cache, wrote 8783 tokens to it, sent 3 uncached input tokens, and received 1821 output tokens. `ctx` is the size of the context after the request.

`tab` switches tabs, `esc` goes back or quits, and `?` shows all keys.

Costs show what the same requests cost on the API, not your subscription bill. See [what `~` and `!` mean](docs/pricing.md).

## More

- [Search your logs from the shell](docs/search.md), as text or JSON
- [Settings](docs/reference/settings.md) and [keys](docs/reference/keys.md)
- [JSON contract](docs/cli.md) for scripts and agents
- [Contribute](AGENTS.md)

agtlog uses the [MIT License](LICENSE).
