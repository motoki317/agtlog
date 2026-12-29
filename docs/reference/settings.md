# Settings

Use `agtlog --help` for terminal UI flags or `agtlog <verb> --help` for subcommand flags. The [CLI reference](../cli.md) covers filters, paging, and output formats.

## Agent homes

Pass the **home**, not the log directory inside it. A missing log directory under a default or replacement home yields no sessions and no error. Each `--…-dir` flag is repeatable and adds homes without removing the defaults. For each agent, its flags replace its list of added homes from the environment. Lists use the same separator as `PATH`. An added home must exist and be a directory, or subcommands fail with `usage`.

### `--agent`

One of `claude`, `codex`, `agy`, `freehand`, `pi`, or `opencode`. By default agtlog reads all agents. Selecting one skips discovery and added-home validation for the others.

### `--claude-dir`, `AGTLOG_CLAUDE_DIRS`, `CLAUDE_CONFIG_DIR`

Claude Code logs live under `projects`. Set `CLAUDE_CONFIG_DIR` to replace both default homes, `~/.config/claude` and `~/.claude`.

### `--codex-dir`, `AGTLOG_CODEX_DIRS`, `CODEX_HOME`

Codex logs live under `sessions`. Set `CODEX_HOME` to replace `~/.codex`.

### `--agy-dir`, `AGTLOG_AGY_DIRS`

agy logs live under `brain`, with titles and working directories from `annotations` and `cache`. agtlog always includes `~/.gemini/antigravity-cli`.

### `--freehand-dir`, `AGTLOG_FREEHAND_DIRS`, `FREEHAND_HOME`

FreeHand logs live under `sessions`. Set `FREEHAND_HOME` to replace `~/.freehand`.

### `--pi-dir`, `AGTLOG_PI_DIRS`, `PI_CODING_AGENT_DIR`, `PI_CODING_AGENT_SESSION_DIR`

Pi logs live in `sessions/*.jsonl` and `sessions/*/*.jsonl` under each agent home. agtlog reads session formats 1 to 3, not the logs that extensions keep deeper in the tree. Set `PI_CODING_AGENT_DIR` to replace `~/.pi/agent`.

To read a custom session directory, set `PI_CODING_AGENT_SESSION_DIR`. agtlog reads only `*.jsonl` directly in that directory instead of the primary home's `sessions`. Added homes still use `sessions`. agtlog does not read `sessionDir` from Pi's `settings.json`.

### `--opencode-dir`, `AGTLOG_OPENCODE_DIRS`, `OPENCODE_DB`

On Linux and macOS, agtlog reads `opencode.db` from `$XDG_DATA_HOME/opencode` (default `~/.local/share/opencode`). Set `OPENCODE_DB` to replace that default file. A relative path starts in the data directory. Set `OPENCODE_DB=:memory:` to skip the default database. Each directory added with `--opencode-dir` or `AGTLOG_OPENCODE_DIRS` still supplies its own `opencode.db`.

agtlog reads SQLite databases in WAL mode, including committed changes in `-wal`. It does not scan for channel databases such as `opencode-next.db` or read the JSON files from before OpenCode 1.2. To read a channel database, run `OPENCODE_DB=opencode-next.db agtlog list --agent opencode`.

## Terminal UI

### `--no-watch`

Do not update the list when logs change. A `refresh` control beside the filter then reads them again.

### `--theme`, `AGTLOG_THEME`

Select `default`, `nord`, or `dracula`. The flag overrides the environment variable. With neither set, agtlog uses `default`.

### `NO_COLOR`

A non-empty value forces monochrome regardless of theme.

### `--version`

Print the version and exit.

## Prices and storage

### `--offline`

Do not download prices. This is the default for `list`, `show`, and `search`. The terminal UI uses a built-in LiteLLM snapshot and cached rates. Unless offline, it downloads prices from `raw.githubusercontent.com` in the background if the cache is missing, invalid, or older than a day. Those rates apply on the next launch.

### `--refresh-prices`

Download prices before running the command or opening the session list. Cannot be combined with `--offline`.

### `XDG_CACHE_HOME`

agtlog reads agent logs and configuration without modifying them. It writes session and price caches under `$XDG_CACHE_HOME/agtlog`. It removes session entries that it did not use for 30 days, and keeps the rest [below 256 MB](../ADR/20261224-cache-limit.md). An unset or relative value uses `~/.cache/agtlog`.

### `XDG_CONFIG_HOME`

agtlog reads `$XDG_CONFIG_HOME/agtlog/fallback-pricing.json`. An unset or relative value uses `~/.config/agtlog/fallback-pricing.json`. A missing file is fine. If the file exists but is unreadable or invalid, agtlog stops and names it. Subcommands report `usage`.

## Fallback pricing fields

Each model name maps to an object of nonnegative LiteLLM rates. See the [worked example](../pricing.md).

### `input_cost_per_token`, `output_cost_per_token`

Required numbers: USD per uncached input token and per output token, respectively.

### `cache_read_input_token_cost`, `cache_creation_input_token_cost`

Optional rates for cache reads and five-minute cache writes. When omitted, they cost 0.1 and 1.25 times the base input rate, respectively. One-hour writes cost twice the selected input rate.

### `input_cost_per_token_above_<N>_tokens`

Sets the input rate for a request whose prompt exceeds N tokens. The highest applicable threshold wins. Use digits or `k` for thousands, such as `200k`. Output, cache read, and cache creation keys can use the same `_above_<N>_tokens` suffix. Omitted tier rates keep their base values.

### `provider_specific_entry.fast`

Optional numeric multiplier for fast-mode requests. Omitted or zero leaves the rate unchanged.

## `GOMAXPROCS`

By default agtlog caps Go’s processor count at eight during startup. Setting `GOMAXPROCS` (even to an empty value) disables agtlog’s cap.
