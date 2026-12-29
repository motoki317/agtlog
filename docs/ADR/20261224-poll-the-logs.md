---
date: "2026-12-24"
author: "@motoki317"
status: "accepted"
---

# Context

[Live follow watching](./20260719-live-follow-watching.md) used file notifications and a full
rescan every two seconds, because notifications alone can miss changes. Agents now keep many other
files beside their logs. One host had 550 FreeHand journals among 31,000 files.

On macOS, a notification watch on a directory opens every file in it. agtlog held 40,000 open files,
and opening them took 1.0 of the 1.2 seconds of a start with cached summaries. On Linux, the watches
took 0.2 seconds, and the rescans used about a tenth of a core on an idle machine.

# Decision

We poll each log for a version change. A file version includes modification time and size. An
adapter can report a revision too, for example a database sequence. We normally poll once
a second. After a slow scan it rests 50 times as long as the scan took, so it uses at most about two
percent of a core.

An adapter whose logs lie at fixed places visits only those places (`VisitLogs`). The poll walks the
roots of the other adapters.

The poll keeps the source that reported each path. Two roots can overlap, so the path alone
does not identify the adapter that must parse or remove the log. After a partial scan, the
follower keeps a missing log until the source confirms its removal. The default check looks
for a missing directory entry. A database adapter supplies `LogRemoved` instead.

# Impact

A change shows up to a second later than with notifications.

# Alternatives

We rejected notifications for the log directories alone. They still open every log on macOS, and they
still need the poll for missed changes.
