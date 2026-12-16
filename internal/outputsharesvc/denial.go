package outputsharesvc

import (
	"context"
	"errors"
	"log/slog"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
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
	// its audit writes with the same limiter and the checker's clock.
	key := denylimit.Key{
		Principal: caller.Subject,
		Action:    string(identity.ActionUnitReadOutputs),
		Kind:      denied.Producer.Tool(),
		Scope:     denied.Producer.Namespace().String(),
	}
	decision := c.directLimit.Allow(key)
	if !decision.Write {
		return
	}

	// The write outlives the request: a canceled request must not lose the
	// entry of the denial.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), denialWriteTimeout)
	defer cancel()

	ns, err := c.namespaces.Get(ctx, denied.Producer.Namespace())
	if err != nil {
		c.directLimit.Release(key, decision)
	}
	if errors.Is(err, namespace.ErrNotFound) {
		return
	}

	if err != nil {
		c.logger.WarnContext(ctx, "read namespace for the denial of an output read failed",
			slog.String("check", denied.Check))

		return
	}

	entry := c.readEntry(caller, denied.Producer)
	entry.Reason = denialReasonPrefix + denied.Check
	if _, err := c.audit.Append(ctx, ns.Fence(), entry); err != nil {
		c.directLimit.Release(key, decision)
		c.logger.WarnContext(ctx, "audit entry of the denial of an output read failed",
			slog.String("check", denied.Check))
	}
}
