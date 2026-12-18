## Decisions

- The give-backs on a read error call one function, `auditGiveBack`, with a code from three constants. A new give-back on a read error has to choose a code.
- The limiter is the shared `internal/denylimit`. The claimer gets its clock, so tests move time and never sleep.
- The entries are written in the installation scope with `AppendServer`, with no fence.
- No structure removes the need for a guard here: the three calls are explicit, and a mutation test for each call takes the place of a structural check.

## Contract

```go
// ServerDenialAuditor appends the audit entry of a denial in the installation scope.
type ServerDenialAuditor interface {
	AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error)
}

// WithGiveBackAudit gives the claimer the auditor of the give-backs on a read error.
// A nil auditor keeps the claimer as it was.
func WithGiveBackAudit(auditor ServerDenialAuditor) ClaimerOption

// FlushGiveBackAudit writes the counts that no entry carries yet.
func (c *DurableClaimer) FlushGiveBackAudit(ctx context.Context)

const (
	GiveBackJobUnread   = "job-unread"
	GiveBackFenceUnread = "fence-unread"
	GiveBackGatesUnread = "gates-unread"
)
```

The entry: scope `@server`, subject `server`, action `runner:claim`, outcome `denied`, object and `jobID` the job, changes `code` and `count`.
