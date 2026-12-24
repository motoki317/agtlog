# Search your logs from the shell

Find what you or an agent said, ran, or changed:

```console
$ agtlog search onions --format text
REF                INDEX  KIND            FIELD  RANGE  MATCHES  SNIPPET
claude:0a1b2c3d-8  0      user            text   26:32  1        The shopping list shows 3 onions, but the two recipes need 5. Can you fix it?
claude:0a1b2c3d-8  13     assistant-text  text   21:27  1        The list now shows 5 onions. The cause was in `mergeIngredients`: it overwrote an amount when two recipes used the same ingredient.
```

Read the session of a hit by its `REF`. Its cost and tokens appear first, followed by its events:

```bash
agtlog show claude:0a1b2c3d-8 --format text
```

Read one event in full as JSON by its `REF` and `INDEX`:

```bash
agtlog show claude:0a1b2c3d-8 --offset 13 --limit 1 --full
```

List your sessions, for example the most expensive ones from the last week:

```console
$ agtlog list --since 7d --sort cost --format text
REF                AGENT   PROJECT  TITLE                                          UPDATED  STEPS  SUBS  TOKENS  COST
claude:0a1b2c3d-4  claude  blog     Move the blog from Jekyll to Astro             1d       63     -     11.2M   9.22
claude:0a1b2c3d-3  claude  weather  Show the rain radar on small screens           1d       24     -     2.2M    5.57
```

`search` and `list` cover all your logs. Limit them with `--since 7d`, `--agent claude`, or `--project recipes` (the basename of a working directory).

Without `--format text`, each command prints JSON for scripts and agents. The [CLI reference](cli.md) defines every flag and field.
