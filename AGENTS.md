# Agent guide

## Repository map

- `internal/model` contains the unified session and usage model.
- `internal/agents` is the one list of supported agents: kind, label, homes, flags, and adapter.
  Flags, help text, validation, and the TUI derive from it. To add an agent, add an `AgentKind`
  constant in `internal/model`, an adapter, one entry in this table, and one color in each theme of
  `internal/tui/styles.go`. `agent` is a closed enum in `docs/cli.md`, so a new agent also needs a
  schema version that no release has used yet.
- `internal/cost` embeds LiteLLM pricing and fallback rates for models that LiteLLM lacks, reads
  the user's fallback price file, overlays the XDG pricing cache, refreshes stale data for the next
  launch, and calculates per-record cost.
- `internal/source` discovers sessions, caches their summaries, and follows filesystem changes.
- Each agent's adapter in `internal/source/<agent>` parses its logs. If a change alters what the
  adapter stores in a session summary, bump its `CacheFingerprint` so that agtlog parses cached
  sessions again.
- `internal/source/sqlitelog` reads a live SQLite database in one snapshot, without a lock or a write.
- `internal/source/jsonl` reads size-bounded JSONL lines with their byte offsets and decodes
  records.
- `internal/source/internal` holds shared adapter root normalization.
- `internal/cachedir` opens the cache directory, and refuses one that is shared or inside an agent home.
- `internal/logfile` checks file type and identity when opening regular files for source and pricing reads.
- `internal/cli` implements the subcommands. `docs/cli.md` is their versioned JSON contract.
- `internal/tui` contains the top screen, the detail screens, and their styles. Each screen describes
  itself as one `frame`, which draws it and runs the same function for a click and for a key.
  [Interface design](docs/design.md) records the rules that a new screen, column, or control must follow.
- `internal/leakcheck` guards committable files against local identifiers.
- `docs/plans` is gitignored planning scratch.

## Build and test

Enter the dev shell with `nix develop`, or run `direnv allow` to load it with direnv.
Run `just` to list the recipes. Every commit must pass `just pre-commit`: the build, `gofmt`,
`go vet`, the leak check, and `go test ./...`. The Nix dev shell installs a Git hook that runs
it. If a commit changes `go.mod`, `go.sum`, `flake.nix`, or `flake.lock`, the hook also runs
`just nix-build`. If that build reports a hash mismatch after a dependency change, update
`vendorHash` in `flake.nix`. CI runs `just pre-commit`,
`just test-race`, and `just nix-build`, and tests `internal/cachedir` on macOS when it changes.

Builds set `CGO_ENABLED=0`, so a dependency must not need cgo. Only `just test-race` enables cgo,
because the race detector needs it.

## Conventions

- Use Conventional Commits in English.
- Never write to agent configuration or log directories. Runtime writes stay beneath the XDG cache directory.
  Tests create fixtures in temporary or `testdata` directories.
- Never commit machine-local paths, hostnames, account IDs, local project names, or other
  environment identifiers. Use fictional values in tests and examples.
- For identifiers the leak check cannot derive, configure the denylist as described in
  [.leakcheck.example](.leakcheck.example).
- Comments explain a constraint or a rejected alternative at that spot in the code, not what the
  code does. Record a decision that shapes more than one place in a dated ADR.
  [The ADR index](docs/ADR/README.md) describes the format.
- Use TDD for pure logic and fixture-driven tests for adapters.
- When you fix or improve one adapter, look for the same problem in every other adapter. The pull
  request says for each one: fixed too, already right, or why its log format rules the problem out.
  First move what every agent needs into shared code, in a commit of its own. The test is whether a
  change to one agent's log format would also change that code. If it would, the code only looks
  alike, and it stays in the adapters.
