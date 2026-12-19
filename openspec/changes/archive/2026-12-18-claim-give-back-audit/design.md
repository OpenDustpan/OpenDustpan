## Decisions

- The give-backs on a read error call one function, `auditGiveBack`, with a code from three constants. A new give-back on a read error has to choose a code.
- The counter is the shared `internal/denylimit`, behind two functions of the option `WithGiveBackAudit`. The launcher contract links package job and must not link the limiter (`pkg/launcher/deps_test.go`), and package job exports no new type (`make sdk-surface`). The package `internal/claimdenial` holds the adapter. A test gives the adapter a clock, so tests move time and never sleep.
- The entries are written in the installation scope with `AppendServer`, with no fence.
- No structure removes the need for a guard here: the three calls are explicit, and a mutation test for each call takes the place of a structural check.

## Contract

```go
// WithGiveBackAudit gives the claimer the store and the counter of the
// give-backs on a read error. The counter is a pair of functions, so that
// package job exports no new type and does not link the limiter. count calls
// emit for each entry to write and gives the write back when emit reports a
// failed append. drain calls emit for the counts that no entry carries yet. A
// nil store or a nil function keeps the claimer as it was.
func WithGiveBackAudit(
	auditor audit.ServerStore,
	count func(code, job string, emit func(code, job string, count int) bool),
	drain func(emit func(code, job string, count int) bool),
) ClaimerOption

// FlushGiveBackAudit writes the counts that no entry carries yet.
func (c *DurableClaimer) FlushGiveBackAudit(ctx context.Context)

const (
	GiveBackJobUnread   = "job-unread"
	GiveBackFenceUnread = "fence-unread"
	GiveBackGatesUnread = "gates-unread"
)
```

The entry: scope `@server`, subject `server`, action `runner:claim`, outcome `denied`, object and `jobID` the job, changes `code` and `count`.
