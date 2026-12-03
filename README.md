# agtlog

agtlog is a terminal UI for coding-agent logs. It lists your local Claude Code, Codex, Antigravity
CLI (`agy`), and [FreeHand](https://github.com/microsoft/FreeHand) sessions in one place and
estimates what each session would cost at API prices. It reads the log files that
are already on your machine, so it needs no proxy, no plugin, and no API key.

## Install

With Go 1.26.2 or later:

```bash
go install github.com/motoki317/agtlog/cmd/agtlog@latest
```

Prebuilt Linux and macOS binaries are on the
[releases page](https://github.com/motoki317/agtlog/releases). With Nix, you can run agtlog
without installing it:

```bash
nix run github:motoki317/agtlog
```

## Usage

```bash
agtlog
```

agtlog lists every session with the cost of its subagents rolled into the session row, and it
updates the list as new activity arrives. Open a session to read its timeline and its subagents.

```text
--agent AGENT         show only one agent: claude, codex, agy, or freehand
--claude-dir PATH     also read this Claude home (repeatable)
--codex-dir PATH      also read this Codex home (repeatable)
--agy-dir PATH        also read this Antigravity CLI home (repeatable)
--freehand-dir PATH   also read this FreeHand home (repeatable)
--theme NAME          color theme: default, nord, or dracula
--no-watch            do not follow new activity
--offline             do not download prices
--refresh-prices      download prices before the list opens
```

An agent home is the directory that holds an agent's logs. agtlog reads these directories under
each home:

| Agent | Default home | Read under each home |
| --- | --- | --- |
| Claude Code | `~/.config/claude` and `~/.claude`, or `CLAUDE_CONFIG_DIR` | `projects` |
| Codex | `~/.codex`, or `CODEX_HOME` | `sessions` |
| Antigravity CLI | `~/.gemini/antigravity-cli` | `brain`, and titles and working directories from `annotations` and `cache` |
| FreeHand | `~/.freehand`, or `FREEHAND_HOME` | `sessions` |

An environment variable in the table replaces that agent's default home when it is set.
`AGTLOG_CLAUDE_DIRS`, `AGTLOG_CODEX_DIRS`, `AGTLOG_AGY_DIRS`, and `AGTLOG_FREEHAND_DIRS` list extra
homes without the flags. They use the same separator as `PATH`, and a `--<agent>-dir` flag
replaces the matching list. `AGTLOG_THEME` sets the theme, and a non-empty `NO_COLOR` turns color
off.

Prices come from a LiteLLM snapshot that is built into agtlog. If the price cache is missing or
older than a day, agtlog downloads the current table from `raw.githubusercontent.com` in the
background, and the new prices apply from the next launch.

LiteLLM has no rates yet for the Gemini 4 models that agy uses, so agtlog also embeds their rates
from Google's pricing page. You can add fallback rates, or override the built-in ones, in
`$XDG_CONFIG_HOME/agtlog/fallback-pricing.json`, or in `~/.config/agtlog/fallback-pricing.json`
when `XDG_CONFIG_HOME` is unset. The file uses LiteLLM's format, rates are in USD per token, and
each entry needs `input_cost_per_token` and `output_cost_per_token`:

```json
{
  "example-model": {
    "input_cost_per_token": 0.0000015,
    "output_cost_per_token": 0.0000075,
    "cache_read_input_token_cost": 0.00000015
  }
}
```

A fallback rate applies only to a model that LiteLLM does not price. If agtlog cannot read the
file or the file is invalid, agtlog stops and names the file.

agtlog never writes to agent logs or configuration. It writes only session and price caches under
`$XDG_CACHE_HOME/agtlog`, or under `~/.cache/agtlog` when `XDG_CACHE_HOME` is unset.

### Machine-readable CLI

The `list`, `show`, and `search` subcommands give scripts and coding agents the TUI's sessions as
JSON. Each session has a ref, such as `claude:<session-id>`, that `show` accepts.

```bash
# Sessions from the last 7 days whose working directory is named forge
agtlog list --project forge --since 7d
# Events that mention a phrase, with each hit's session ref and event index
agtlog search 'watcher race' --project forge --since 7d
# The full text of the event at index 12
agtlog show 'claude:0f3a9c21-4d7e-4a1b-9d2c-8e5f7a1b3c4d' --offset 12 --limit 1 --full
```

`--format text` prints plain tables instead of JSON. Subcommands download prices only when you
pass `--refresh-prices`.

[docs/cli.md](docs/cli.md) defines the commands and the JSON contract.

### About cost

A `~` marks a cost that uses another model's rate, because the logged model has no published rate
of its own. This happens for some Codex models, and for agy variants such as
`gemini-4-hydrogen-tiered`, which agtlog prices as `gemini-4-hydrogen`. A `!` means that at least
one model has no price, so the total is partial. On a subscription plan, you pay a flat fee instead
of these API prices.

agy does not log the model calls that its tools make on their own, so an agy cost is a lower bound.
For FreeHand, agtlog prices each logged request with the same rates as the other agents and
ignores the cost that FreeHand records.

## Keys

| Key | Action |
| --- | --- |
| `j`/`k` or `↑`/`↓` | Move the selection |
| `enter` | Open the selected session, subagent, or event |
| `esc` or `h` | Go back |
| `/` | Filter sessions |
| `?` | Show every key for the current screen |
| `q` | Quit |

[docs/design.md](docs/design.md) explains the screens, glyphs, and colors.

## Development

The Nix dev shell provides Go and the project tools. With direnv, run `direnv allow` to load it.
[AGENTS.md](AGENTS.md) has the build, test, and commit rules, and [docs/ADR/](docs/ADR/) records the
design decisions.

## License

[MIT](LICENSE)
