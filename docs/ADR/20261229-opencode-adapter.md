---
date: "2026-12-29"
author: "@motoki317"
status: "accepted"
---

# Context

[OpenCode](https://github.com/anomalyco/opencode) keeps all sessions of all projects in one SQLite
database. By default, that file is `$XDG_DATA_HOME/opencode/opencode.db` (or
`~/.local/share/opencode/opencode.db`), and `OPENCODE_DB` overrides it. A running OpenCode holds the
database open in WAL mode, so the newest commits are in `opencode.db-wal`. OpenCode updates rows in
place while a response runs.

OpenCode 1.x and 2.x use different tables. An upgrade copies each session into the new tables and
leaves the old rows behind. A later deletion removes only the new rows. The converted copy of a 1.x
compaction loses its token counts.

A fork copies messages under new IDs. The session header also holds token
and cost counters. A fork can repeat or reset those counters, and they keep the usage of messages
that a revert removed.

OpenCode logs a USD cost for each request. The database also holds account and credential tables.

We checked this behavior on Linux with OpenCode 1.18.30, OpenCode 2.6.7, and a database upgraded
from 1.18.30 to 2.6.7, using a local mock model server.

# Decision

## Read the database without touching it

agtlog must never write to an agent's directory. A normal SQLite reader takes locks in
`opencode.db-shm`, and it can create that file or checkpoint the WAL into the database when it
closes.

We read through `internal/source/sqlitelog`. It uses
[go-sqlite3](https://github.com/ncruces/go-sqlite3) (SQLite in pure Go, without cgo) with our own
VFS. The package opens the database, the WAL, and the `-shm` file read-only. The VFS takes no locks
and keeps the recovered WAL index in memory.

Without a lock, OpenCode can checkpoint the WAL during a read, and agtlog would see a mix of two
states. Before and after each read, agtlog compares the file identities, the size and modification
time of the database, the WAL header, and the checkpoint counters and salts in `-shm`. The salt
check catches a commit followed by `TRUNCATE`, which can leave both WAL headers empty and the
backfill counters at zero. If any value differs, agtlog discards the result and retries, for up to
three attempts spaced 5 ms apart. If all three attempts fail, it returns an ordinary read error so
the follower tries again later.

SQLite reports a commit after it writes the last frame to the WAL and publishes it in `-shm`. agtlog
can see the commit between those two steps. We accept this because SQLite's own recovery also treats
that frame as committed.

A database that is not in WAL mode returns a read error. Without a lock there is no safe way to read
rollback mode, and every OpenCode version that we tested uses WAL.

## Map the rows to sessions

A session is a tree of header rows whose root has no parent in the same database. Its path is
`<database>/<session id>`. If the table `session_v2` exists, it alone decides which sessions exist.
A session deleted after an upgrade does not come back, though unconverted sessions are temporarily
omitted during an upgrade.

agtlog reads only the seven tables for sessions, messages, parts, and sequences (`session`,
`session_v2`, `message`, `part`, `session_message`, `session_part`, and `event_sequence`), and only
named columns. It disables views (`DBCONFIG_ENABLE_VIEW`) and opens no path or URI from a row.

agtlog checks each tree’s headers and event sequences. Without a sequence, it checks the row
count and latest update time of each message and part table for that session. It runs this query
when the files change or their modification time is less than two seconds old.

## Count the usage

Requests are the assistant messages and compactions that have token counts. For an upgraded
compaction without token counts, agtlog recovers them from the old 1.x summary message. We never add
the header counters, so the total covers only the messages that the database still holds. Three
kinds of requests have no row, so their cost does not appear: generated titles, text that a tool
such as Code Mode generates outside the conversation, and messages that a revert removed.

OpenCode before 1.3.16 included reasoning in output. If the token total already balances without
adding reasoning, we keep output unchanged. For upgraded messages we recover the total by ID.

A positive logged cost counts as recorded, as for [Pi](./20261229-pi-adapter.md). For zero, agtlog
applies its own rates.

The identity of a request is its creation time in milliseconds, its provider, its model, and its
five raw token counts. Forks change IDs and upgrades change completion times, while both keep those
fields. Two different requests that match in all of them would count once.

# Consequences

SQLite and the adapter add about 5.2 MB to a stripped Linux binary of 16.6 MB. On a 500 MB synthetic
database with 1,000 sessions, `list` takes 0.91 seconds without a summary cache and 0.06 seconds
with it. A poll without changes takes 0.48 ms at p95.

# Alternatives

We rejected `modernc.org/sqlite`. Its size is about the same, and its file layer writes `-shm`.

We rejected the `sqlite3` command. It is not installed everywhere, and it writes `-shm`.

We rejected our own reader for the file format. It would add no binary size, but we would maintain
about 600 lines that parse B-trees and the WAL.

We rejected `immutable=1`, the SQLite option that takes no lock. It ignores the WAL, so the newest
messages would be missing.

We rejected copying the database for each read. It can be hundreds of megabytes, and copying the
files one after another has the same mixed-state problem.

We rejected querying the OpenCode server. The server must be running, and agtlog also shows sessions
when no agent runs.
