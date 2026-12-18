## Decisions

- The give-backs on a read error call one function, `auditGiveBack`, with a code from three constants. A new give-back on a read error has to choose a code.
- The counter is the shared `internal/denylimit`, behind the small interface `GiveBackCounter` of package job. The launcher contract links package job and must not link the limiter (`pkg/launcher/deps_test.go`). The package `internal/claimdenial` holds the adapter. A test gives the adapter a clock, so tests move time and never sleep.
- The entries are written in the installation scope with `AppendServer`, with no fence.
- No structure removes the need for a guard here: the three calls are explicit, and a mutation test for each call takes the place of a structural check.

## Contract

```go
// ServerDenialAuditor appends the audit entry of a denial in the installation scope.
type ServerDenialAuditor interface {
	AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error)
}

// GiveBackCounter counts give-backs in windows. Count says whether the caller
// writes an entry and with which count; Drain returns the counts that no entry
// carries yet.
type GiveBackCounter interface {
	Count(code string, job ID) GiveBackDecision
	Drain() []GiveBackCount
}

// WithGiveBackAudit gives the claimer the auditor and the counter of the
// give-backs on a read error. A nil auditor or a nil counter keeps the claimer
// as it was.
func WithGiveBackAudit(auditor ServerDenialAuditor, counter GiveBackCounter) ClaimerOption

// FlushGiveBackAudit writes the counts that no entry carries yet.
func (c *DurableClaimer) FlushGiveBackAudit(ctx context.Context)

const (
	GiveBackJobUnread   = "job-unread"
	GiveBackFenceUnread = "fence-unread"
	GiveBackGatesUnread = "gates-unread"
)
```

The entry: scope `@server`, subject `server`, action `runner:claim`, outcome `denied`, object and `jobID` the job, changes `code` and `count`.
