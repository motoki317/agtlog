---
date: "2026-12-24"
author: "@motoki317"
status: "accepted"
---

# Context

[Summary cache repricing](./20260815-summary-cache-repricing.md) left the removal of old entries open.
Each parser change starts a new namespace, and nothing removed the old ones or the entries of deleted
logs. After five months, 17 namespaces held 1.1 GB, of which the current parsers used 180 MB.

# Decision

The modification time of an entry is its last use. A read sets it if it is more than a day old.

`TrimCache` first removes every entry that no run used for 30 days. If the rest takes more than
256 MB on disk, it removes entries of other parsers and then its own, each the least recently used
first, until the rest fits. The age is not enough for that order, because a use counts once a day.

30 days is how long Claude Code keeps its logs by default. 256 MB is more than the summaries and
parts of 6.6 GB of logs need, and less than a quarter of what had piled up.

The TUI trims once after discovery, and a subcommand after its output. A run with `--agent` does not
trim, because it does not mark the entries of the other agents as used. While the TUI follows, new
sessions can take the cache past the limit until the next trim.

# Impact

If the summaries of all logs need more than 256 MB, each start parses some logs again.

Two versions of agtlog that run in turns share the limit. A removed entry costs one more parse and
never a wrong number, so trims need no lock.

`TrimCache` removes only files with the names that agtlog gives to entries and temporary files.

# Alternatives

We rejected removing the entry of each log that a discovery does not find, because runs with other
agent homes share the namespace.

We rejected a stored index of entries, because two processes would have to agree on it.
