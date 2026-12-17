## Context

Issue #2972 asks for a metric for the `name_locks` row count and an alert above a threshold. The prune part shipped in #3605. The lead decided on 2026-12-08: a gauge `dustpan_name_locks`, read for each scrape with a short TTL and a read-error counter (the pattern of the blob purge metrics), served only on the metrics route, and a documented Prometheus rule. No new setting and no in-product alert.

## Decisions

1. **One gauge, no label.** `dustpan_name_locks` is the number of rows in `name_locks`, all scopes. It has no label.
2. **A new small port.** `authgate.NameLockRowCounter` has one method. It is not part of `NameLockCounter`, so a store, a fake or a wrapper that counts locks need not count rows. This makes the class "a gauge that reads a store that cannot count" impossible: the registration asserts the interface and adds no family without it.
3. **The pattern of the blob purge gauges.** The read happens at scrape time. A read stays valid for 2 seconds after it completes. The read has a limit of 5 seconds. A failed read gives 0 and counts in `dustpan_name_locks_read_errors_total`.
4. **Exact count.** Both stores run `SELECT COUNT(*) FROM name_locks`. A statistic would differ between the dialects.
5. **Where it registers.** `prepareBackground` calls `registerNameLockMetrics` next to `registerBlobPurgeMetrics`. The source is `cfg.namespaceStore`, as in `pkg/dustpan/localusers.go:249`.
6. **The alert is documentation.** The observe guide shows a Prometheus rule. The operator sets the threshold. The guide says to read the gauge for a week first and to set the threshold above the maximum.

## Contract

```go
// internal/authgate/namelock.go

// NameLockRowCounter counts the rows of the counts of the lockout by name.
type NameLockRowCounter interface {
	// CountNameLockRows returns the number of rows in every scope. It
	// defines no sentinel error.
	CountNameLockRows(ctx context.Context) (int64, error)
}
```

```go
// internal/metrics/namelocks.go

// NameLockRowReader reads the number of rows of the name counts. It returns
// an error when the read fails.
type NameLockRowReader func(ctx context.Context) (int64, error)

// RegisterNameLockRows adds dustpan_name_locks and
// dustpan_name_locks_read_errors_total to reg.
func RegisterNameLockRows(reg *Registry, read NameLockRowReader, now func() time.Time)
```

| Family | Type | Labels | Value |
| --- | --- | --- | --- |
| `dustpan_name_locks` | gauge | none | rows in `name_locks`, 0 when a read fails |
| `dustpan_name_locks_read_errors_total` | counter | none | failed reads |

The route and the action are those of the metrics endpoint (`server:observe`). Prometheus rule of the guide:

```yaml
groups:
  - name: dustpan-name-locks
    rules:
      - alert: DustpanNameLocksGrowing
        expr: dustpan_name_locks > 1000000
        for: 30m
      - alert: DustpanNameLocksReadFailing
        expr: increase(dustpan_name_locks_read_errors_total[1h]) > 0
```

## Layers

This is not security code. It reads a count, takes no input and writes nothing. The one input is the scrape, and the route already authorizes it. The gauge holds no name, so it cannot leak one. A test shows that an unauthenticated scrape still gets 401 and no family.

## Risks

- `COUNT(*)` on a very large table takes time. The 2 second TTL and the 5 second limit bound the cost of scrapes. A table large enough to exceed the limit shows as read errors, and the alert on the error counter fires. That is the signal the operator needs, but the gauge then shows 0. The guide says that a read error means "unknown", not "empty".
- The count adds one query for each 2 seconds at most, on the primary or the pool of the store. No lock is taken.
