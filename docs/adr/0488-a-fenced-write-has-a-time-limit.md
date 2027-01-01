# 488. A fenced write has a time limit

Status: accepted · 2026-12-26. A decision of the lead under the delegation of ADR 298. The owner may change it

Changes:

- Extends ADR 298 decision 3: a third server timeout, for the complete fenced transaction.

## Context

ADR 298 decision 3 limits each statement to 25 seconds, and a transaction with no
statement to 60 seconds. It sets no limit for a complete transaction. So a write that
stops in the middle can keep its namespace for 60 seconds, and a write of many short
statements can keep it for longer.

Writes that need a namespace alone wait in a queue with the shared writes. While such a
write waits behind a slow one, each later write of the namespace waits too. So the time
that one write can keep a namespace sets the time that all others can wait.

PostgreSQL has `transaction_timeout` from version 17 on. The server refuses a version
before 18.

## Decision

1. **A fenced transaction keeps its namespace for at most 20 seconds (lead,
   2026-12-26).** The time starts when the write gets the lock of the write queue. The
   wait before that does not count. The wait for the row of the namespace, all later
   statements and the pauses between them count.
2. **The statement that takes the queue starts the limit.** It sets
   `transaction_timeout` for the transaction, after the lock, and it records the end of
   the hold. PostgreSQL does not restart a running timer for a new value, so the
   statement turns the timer off first. A later queue lock in the same transaction does
   not start the time again.
3. **No other setting makes the limit longer.** This includes the attempt deadline of
   an item key: it ends a transaction at the deadline or at the end of the hold,
   whichever comes first. A larger `transaction_timeout` of the database, its role or
   the connection string does not make the limit longer. The smaller value wins. The
   value of the operator counts from the start of the transaction, so it can also end a
   write that waits. The server changes the setting for its own transaction only.
4. **At the limit, PostgreSQL ends the transaction and its connection.** Nothing of the
   write is stored. The API answers 503 with `Retry-After`. The log names the operation
   of the store. The limit ends when the commit starts: see "What the limit does not
   cover".
5. **A wait ends too.** Each statement that waits for a lock ends after 25 seconds, and
   each round trip after 30 seconds (ADR 298).
6. **The limit is a code rule.** It is in the catalog of code rules, and the settings of
   the installation show it as `database.postgres.fencedWriteTimeout`.
7. **The named limits stay.** The backup, the restore swap and the migrations keep the
   limits of ADR 298 decision 3.
8. **SQLite has no such limit.** It has one writer at a time, in one process. Another
   write waits for the busy bound of the store and then gets an error.

## What the limit does not cover

With synchronous replication, a commit waits for the standby. PostgreSQL stops the timer
before that wait, so a write can keep its namespace for as long as the standby does not
answer. The write is then already in the log of the primary, and an end by a timer could
not take it back.

The limit of a write with a new item key uses the clock of the database host. When that
clock goes back during the write, the limit can start again at each new item key
deadline, for at most 20 seconds each time.

## The longest time of a caller

The table adds the longest wait for locks and the longest work. It does not include the
wait for a free connection of the pool. It assumes that PostgreSQL answers, and that no
commit waits for a standby.

Each write first takes the shared lock of the installation state. It waits there only
while an installation enters or leaves maintenance mode. One entry waits at most 10
seconds for the running writes and then gives up, so it holds up a write for about 10
seconds. The table has the limit of the statement, 25 seconds, because more than one
entry can follow.

| Write | Wait for the installation state | Wait after it | Longest work | Sum |
| --- | --- | --- | --- | --- |
| A claim renewal, a job write | 25 s | 25 s in the queue | 20 s | 70 s |
| A state save | 30 s for both, in one round trip | | 20 s | 50 s |
| A write that also takes the lock of the installation scope | 25 s | 25 s and 25 s | 20 s | 95 s |

The wrapper renews a claim each 30 seconds, and the lease is 90 seconds. A renewal that
starts 30 seconds after the last one ends after 75 seconds at the latest when nothing
enters maintenance mode. That is inside the lease. With the longest wait for the
installation state too, it ends after 100 seconds, and the lease can end before that. In
maintenance mode the server refuses each renewal, so a longer stay ends the lease too. A
stop of the database for about 60 seconds can end a lease as well. The lease does not
change.

## Consequences

- A write that needs more than 20 seconds fails each time. The log shows it. Make such a
  write smaller. Do not make the limit longer.
- A network call inside a fenced transaction can meet the limit when the other side is
  slow. Make the call before the transaction.
