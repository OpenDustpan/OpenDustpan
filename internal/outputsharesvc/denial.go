package outputsharesvc

import (
	"context"
	"errors"
	"log/slog"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

type readAuditKey struct{}

type readAudit struct {
	facts  requestfacts.Facts
	record func(context.Context, identity.Principal, identity.Object, string)
}

// WithReadAudit binds the observed request and the adapter's refusal recorder
// to this read. A job keeps its own budget and checks the append result.
func WithReadAudit(
	ctx context.Context,
	facts requestfacts.Facts,
	record func(context.Context, identity.Principal, identity.Object, string),
) context.Context {
	return context.WithValue(ctx, readAuditKey{}, readAudit{facts: facts, record: record})
}

// recordDenial writes the audit entry of a denial in the namespace of the
// producer. It never changes the answer: a failed append is logged and the
// denial stands. A producer namespace that does not exist, and a caller with
// no subject, get no entry.
func (c *Checker) recordDenial(ctx context.Context, caller identity.Principal, denied *outputshare.DeniedError) {
	if caller.Subject == "" {
		return
	}

	if a, ok := ctx.Value(readAuditKey{}).(readAudit); ok && a.record != nil {
		a.record(ctx, caller, denied.Producer, denialReasonPrefix+denied.Check)
		return
	}

	// A caller outside the HTTP adapters has no request or recorder. Bound
	// its audit writes with the same limiter and the checker's clock. The
	// limiter keeps the count of the entries that it holds back, and the
	// next entry of the key, or a flush entry, reports it.
	key := denylimit.Key{
		Principal: caller.Subject,
		Action:    string(identity.ActionUnitReadOutputs),
		Kind:      denied.Producer.Tool(),
		Scope:     denied.Producer.Namespace().String(),
	}.ForJob(caller.JobID)

	// The write outlives the request: a canceled request must not lose the
	// entry of the denial.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), denialWriteTimeout)
	defer cancel()

	entry := c.readEntry(caller, denied.Producer)
	entry.Reason = denialReasonPrefix + denied.Check
	if err := c.writeLimited(ctx, c.directLimit, key, entry); errors.Is(err, ErrJobReadAudit) {
		c.logger.WarnContext(ctx, "audit entry of the denial of an output read failed",
			slog.String("check", denied.Check))
	}
}

// withRequestFacts copies the observed request fields of a read through an
// HTTP adapter into e. A direct call has none, and e keeps no request field.
func withRequestFacts(ctx context.Context, e *audit.Entry) {
	if a, ok := ctx.Value(readAuditKey{}).(readAudit); ok {
		e.SourceIP = a.facts.SourceIP()
		e.UserAgent = a.facts.UserAgent()
		e.RequestID = a.facts.RequestID()
		e.Channel = a.facts.Channel()
	}
}
