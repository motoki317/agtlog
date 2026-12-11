# Find an event in your logs

```bash
agtlog list --project forge --since 7d
agtlog search 'watcher race' --project forge --since 7d
```

The first command lists sessions updated in the last seven days whose working directory is named `forge`. The second searches sessions matching the same filters and their descendants for `watcher race`. Each hit gives you a `session.ref` and an `event.index`. Use them to read the event without the default text truncation:

```bash
agtlog show 'claude:0f3a9c21-4d7e-4a1b-9d2c-8e5f7a1b3c4d' --offset 12 --limit 1 --full
```

For a plain table instead of JSON, add `--format text`. See the [CLI reference](cli.md) for filters, page limits, and the JSON contract.
