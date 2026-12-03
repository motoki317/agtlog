---
date: "2026-12-03"
author: "@motoki317"
status: "accepted"
---

# Context

The [cost model](./20260719-cost-model.md) takes every rate from LiteLLM. On 2026-12-03, LiteLLM
listed no Gemini 4 model, so every agy request would have been unpriced. agy logs model names such
as `gemini-4-hydrogen-high` and `gemini-4-hydrogen-tiered-high`: a model family, sometimes an
undocumented variant, and a thinking level. Google's pricing page lists one rate per family and
bills thinking as output.

New models can appear in logs before LiteLLM lists them, so a user also needs a way to price a
model without a new agtlog release.

# Decision

agtlog embeds a fallback table, `internal/cost/data/fallback-pricing.json`, in LiteLLM's schema.
Its first entries are `gemini/gemini-4-argon`, `-carbon`, `-hydrogen`, and `-neon`, at the paid-tier
Standard rates that Google's pricing page listed on 2026-12-03, without context tiers.

A user file in the same schema extends and overrides the built-in fallback:
`$XDG_CONFIG_HOME/agtlog/fallback-pricing.json`, or `~/.config/agtlog/fallback-pricing.json` when
`XDG_CONFIG_HOME` is unset. Each entry must give `input_cost_per_token` and
`output_cost_per_token`, so a misspelled key fails instead of pricing a model at zero. A missing
file is ignored. If agtlog cannot read the file or the file is invalid, the terminal UI stops
before it starts, and each subcommand fails with `usage`. Both errors name the file.

agtlog builds the LiteLLM layer first: the embedded snapshot, overlaid by the price cache or by a
refreshed table. It then adds a fallback entry only if LiteLLM has no price for the entry's model
under any provider spelling, such as `gemini-4-hydrogen` and `gemini/gemini-4-hydrogen`. A user
entry replaces the built-in entry for the same model. A LiteLLM rate therefore always wins, also
after a LiteLLM update adds a model under another spelling. The merge happens when the table is
built, so lookups and [repricing](./20260815-summary-cache-repricing.md) need no second path.

`Table.Resolve` tries the logged name, then the name with each provider prefix: `anthropic.`,
`anthropic/`, `openai/`, and `gemini/`. If the logged name already starts with one of these
prefixes, it first tries the name without it. A Codex name logged as `openai/gpt-5.6` therefore gets
the exact `gpt-5.6` rate.

An agy model resolves in these steps:

1. The logged name.
2. The name without a trailing thinking level (`-minimal`, `-low`, `-medium`, or `-high`), as an
   exact rate, because the level changes token counts, not rates.
3. The longest priced `gemini-4-<family>` prefix of that name, as a stand-in. agtlog marks the
   cost as estimated with `~` and names the stand-in, as for a Codex stand-in. For example,
   `gemini-4-hydrogen-tiered` prices as `gemini-4-hydrogen`.
4. Otherwise the model is unpriced and marked with `!`.

# Consequences

The LiteLLM snapshot of 2026-12-04 lists all four Gemini 4 families at the built-in rates, so
LiteLLM's entries price agy requests. A built-in entry applies again only if LiteLLM drops its
family.

# Alternatives

We rejected letting a user rate override LiteLLM, because a forgotten user entry would hide every
later LiteLLM correction for that model.

We rejected naming the user file `pricing.json`. When `XDG_CONFIG_HOME` and `XDG_CACHE_HOME` name
one directory, the file would be the price cache, and a refresh would overwrite it. We also
rejected renaming the cache instead, because every existing cache would be ignored, and an offline
command would fall back to the embedded snapshot.

We rejected comparing fallback keys with LiteLLM keys as plain strings. LiteLLM can add a model
under `gemini/<name>` while a user entry says `<name>`, and the user rate would then shadow
LiteLLM's.

We rejected a separate rate for each thinking level, because Google bills the level's extra
thinking as output tokens at the family's rate.
