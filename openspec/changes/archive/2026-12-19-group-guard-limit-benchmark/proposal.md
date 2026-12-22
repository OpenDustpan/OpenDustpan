---
version: 1
---

Issue: #2893.

## Why

**Persona: site administrator with many access limits.** Each change of the members of a group runs the group guard (`limitgroups.Reader.LimitLiftedBy`). The guard reads every access limit of the installation and parses its Cedar policy to find the limits that name the group. The cost grows with the number of limits. The issue asks for a benchmark at 10, 100 and 1000 limits on both store adapters, and for a cache or an index only if the benchmark shows a need.

## What Changes

- `storetest.BenchLimitGroups` (new, in the store conformance package) seeds 10, 100 and 1000 access limits. A namespace holds at most `gate.MaxAccessLimitsPerScope` (64) limits, so the limits spread over as many namespaces as they need. Each limit names another group in an `unless` clause, so the guard reads and parses every limit and lifts none: the worst case.
- `BenchmarkLimitGroups` runs it in `internal/store/sqlite` and `internal/store/postgres`.
- No cache and no index. The numbers below show no need.

### Numbers

`go test -run '^$' -bench LimitGroups -benchmem -count=6` at `3ce8086`, 4 CPUs (Xeon 2.30 GHz), PostgreSQL 18 local, benchstat medians. Other tests ran on the machine at the same time, so the times are an upper bound. Bytes and allocations do not depend on the load.

| Limits | SQLite time | SQLite B | SQLite allocs | PostgreSQL time | PostgreSQL B | PostgreSQL allocs |
| --- | --- | --- | --- | --- | --- | --- |
| 10 | 442 µs | 84 KiB | 1,010 | 925 µs | 91 KiB | 950 |
| 100 | 3.1 ms | 779 KiB | 8,263 | 3.4 ms | 778 KiB | 7,489 |
| 1000 | 25.2 ms | 7.6 MiB | 81,230 | 22.5 ms | 7.6 MiB | 73,250 |

The cost is linear: about 25 µs and 80 allocations for each limit. A CPU profile at 1000 limits (SQLite) gives about half of the guard time to the read of the limits (`ListEveryScope`) and about half to the Cedar parse (`cedargo.LimitGroupDirections`).

### Why no cache

- A group change is an administrator action, not a request path of the tools. 25 ms at 1000 limits is small next to the round trips of the change itself.
- 1000 limits need at least 16 namespaces at the full limit of 64 each.
- A cache of the parsed limits must follow each limit write and each restore, and the guard must fail closed on a stale entry. That is new state that can be wrong, for a cost that the numbers do not show. It stays out until a measurement shows a need.

Upgrade path: none. Test code and the SDK surface list only.

## ADR check

No ADR decides the cost of the group guard. The SDK rule applies: the new exported names of `pkg/store/storetest` are in `internal/tools/sdksurface/api.txt`, regenerated with `go run ./cmd/sdksurface -write`.

## Open questions

none

Questions considered: measure gates and approval rules too (refused for this change: the issue names the access limits, and a gate read has the same shape); add a cache now (refused: the numbers show no need, see above).
