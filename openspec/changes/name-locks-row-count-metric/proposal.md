---
version: 2
---

Issue: #2972 (the metric and the alert; the prune part shipped in #3605). Lead decision 2026-12-08.

## Why

**Persona: site administrator.** An administrator runs the server with local users. Each sign-in attempt with a random user name adds up to 4 rows to the table `name_locks`. A spray from many addresses can add rows faster than the prune deletes them. The table then grows with no sign. The administrator cannot see the row count today, so no alert can warn before the disk fills.

The user path this change must make work:

1. **Metrics.** The administrator scrapes `GET /api/server/metrics` with the token that holds `server:observe`. The scrape shows `dustpan_name_locks`, the number of rows in `name_locks`.
2. **Read errors.** When the store read fails, the scrape shows `dustpan_name_locks_read_errors_total` above 0. The gauge shows 0, as the blob purge gauges do.
3. **Alert.** The administrator copies the Prometheus rule of the observe guide, sets the threshold above the normal row count of the installation, and gets an alert when the table grows past it.
4. **Docs page.** The observe guide lists the two families and shows the rule. The local users guide links to it from the section about the prune.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The store cannot count the rows. | The scrape still answers 200. `dustpan_name_locks` is 0 and `dustpan_name_locks_read_errors_total` grows. | `GET /health/ready` |
| The scrape has no token, or the token lacks `server:observe`. | 401 or 403, as for every metric. No change. | `GET /api/server/metrics` with an administrator token |

Evidence for the claims above:

- No metric reads `name_locks` today. Command: `rg -n -i "name_locks|namelock|name-lock" internal/metrics pkg/dustpan/*.go docs/guides/observe.md -g '!*_test.go'`. Output on main 863f96426: `pkg/dustpan/localusers.go:249` and `pkg/dustpan/area_signin.go:439` only (the lock counter itself, not a metric). No line in `internal/metrics` or `docs/guides/observe.md`.
- No method counts the rows. Command: `rg -n "CountNameLocks|NameLockRows" --glob '*.go' .`. Output: none.
- The name `dustpan_name_locks` is free. Command: `rg -n "dustpan_name_locks" .`. Output: none.
- The prune deletes at most `authgate.MaxNamePruneRows` (10000) rows in a batch and runs every `authgate.NamePruneInterval` (1 hour), for at most `authgate.NamePruneMaxRun` (5 minutes). (`internal/authgate/namelock.go:74`, `:85`, `:96`)
- The pattern to copy exists: a gauge read at scrape time with a TTL and a read-error counter. (`internal/metrics/blobpurge.go:24 (TTL)`, `internal/metrics/blobpurge.go:94 (RegisterBlobPurgeBacklog)`)

## What Changes

- NEW port `authgate.NameLockRowCounter` with one method `CountNameLockRows(ctx) (int64, error)`, next to `NameLockCounter` in `internal/authgate/namelock.go`. A store may implement it. A store that does not implement it adds no family.
- NEW query `CountNameLocks` in `internal/store/postgres/queries.sql` and `internal/store/sqlite/queries.sql`, and the method of each store.
- The fault wrapper `internal/store/storefault/storefault.go` forwards the method after its fault check.
- NEW `internal/metrics/namelocks.go`: `RegisterNameLockRows(reg, read, now)`. It adds the gauge `dustpan_name_locks` and the counter `dustpan_name_locks_read_errors_total`. A scrape reads the store at most once for each 2 seconds, with a read limit of 5 seconds.
- NEW `pkg/dustpan/namelock_metrics.go`: `registerNameLockMetrics`, called in `prepareBackground` next to `registerBlobPurgeMetrics`.
- NEW conformance cases in `internal/authgate/authgatetest/namelocks.go` for the count.
- The observe guide lists the two families and shows an alert rule. The local users guide links to it.
- The e2e metrics step reads `dustpan_name_locks` after a failed sign-in.

Out of scope:

- A hard cap on new rows. A cap would refuse real users during a spray (issue #2972).
- A new installation setting, and an alert in the product. The operator sets the threshold in the rule of their own monitoring (lead decision).
- A label on the gauge. A label per scope costs a `GROUP BY` for each read and shows nothing that the alert needs.
- A change of the prune (#3605).

Depends on: none.

## Usability

- The family has no label and holds no name, so it leaks no user name.
- The row count is the count of the whole installation, like the blob purge gauges.
- The guide gives the rule with a threshold that the operator must set. It says how to choose it: the normal count of the installation, read from the gauge for a week.

## What main already does

- The sign-in path adds the rows through the lock counter. (`pkg/dustpan/area_signin.go:439 (hasCounter)`)
- The scheduled prune deletes old rows and writes the audit entry `sign-in.name-locks-pruned`. (`internal/localusersvc/locks.go:576 (PruneNameLocks call)`, `docs/guides/local-users.md:323`)
- The blob purge gauges read the store at scrape time. ((read only) `internal/metrics/blobpurge.go`, `pkg/dustpan/sweep.go:78 (func registerBlobPurgeMetrics)`)
- The metrics route needs the action `server:observe`. ((read only) `docs/guides/observe.md:65`)

## ADR check

Search: `rg -n -i "observ|metric" docs/adr/INDEX.md`, then the ADRs below. Quotes are copied from `docs/adr/`.

**ADR 32: Observing the server** (not owner-tagged).

- Decisions that apply: the metrics route and the metric families.
- Changed by: ADR 34 (changes decisions 3 and 8), ADR 60 (changes decisions 1 and 6), ADR 210 (changes). Chain to the end: none of them names the metric families.
- Current rule: this ADR, with ADR 34, 60, 210.
- Effect: This change adds two families to the registry of the existing route. It adds no route and no listener.
- Conflict: none.

**ADR 74: No phone-home, ever** (not owner-tagged).

- Changed by: ADR 315 (extends decision 6).
- Current rule: this ADR, with ADR 315.
- Effect: The metrics go to the route that the operator scrapes. They go to no other destination.
- Conflict: none.

**ADR 17: Every feature has a REST API, authorization and policy** (not owner-tagged).

- Effect: The scrape is the REST API of the feature. It uses the existing action `server:observe`.
- Conflict: none.

No conflict with an owner-tagged decision.

## Open questions

none

Questions considered and answered:

- A label for the scope? No. The alert needs the total. A label adds a `GROUP BY` to each read.
- A count from table statistics? No. A statistic is an estimate in PostgreSQL and does not exist in SQLite. The two dialects must give the same number, and an alert threshold needs an exact value.
- Is a `COUNT(*)` too slow for a large table? The read runs at most once for each 2 seconds, with a 5 second limit. A read that exceeds the limit counts as a read error. The risk is in design.md.
- Where does the threshold live? In the rule of the operator, not in the server (lead decision).
- A generic helper for the TTL snapshot, shared with the blob purge gauges? Not in this change. It would change `blobpurge.go`, which has its own tests. A later refactor can do it.

Adversarial second pass: I tried to break each claim. The claim "no metric reads `name_locks`" was checked with the three `rg` commands above, including the type name and the family name. The claim "a store without the method adds no family" holds because the registration asserts the interface, as `registerBlobPurgeMetrics` does. The claim "the gauge cannot leak a name" holds because the family has no label and one value.
