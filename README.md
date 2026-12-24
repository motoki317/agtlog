# agtlog

See what your coding agents did and what each session cost. agtlog is a terminal UI that reads the logs that Claude Code, Codex, Antigravity CLI (`agy`), and [FreeHand](https://github.com/microsoft/FreeHand) already keep on your machine. It needs no plugin, proxy, or API key.

![The Sessions tab lists eight Claude Code and Codex sessions with project, title, model, start time, and cost.](docs/images/sessions.png)

## Start

```bash
nix run github:motoki317/agtlog                               # with Nix
go install github.com/motoki317/agtlog/cmd/agtlog@latest      # with Go 1.27.4 or later, then run `agtlog`
```

Without Nix or Go, unpack the Linux or macOS archive from [Releases](https://github.com/motoki317/agtlog/releases) and run `./agtlog`.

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
