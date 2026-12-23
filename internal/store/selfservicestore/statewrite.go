package selfservicestore

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// StateMarker is the part of an open transaction that a state write gets. It
// has one operation, so a state write can do nothing else to a request.
type StateMarker struct {
	tx    RequestTx
	fence namespace.Fence
}

// NewStateMarker returns the marker over tx, the transaction of a state write
// that checked fence. The transaction must hold the lock that the audit appends
// of the namespace take.
func NewStateMarker(tx RequestTx, fence namespace.Fence) StateMarker {
	return StateMarker{tx: tx, fence: fence}
}

// MarkApplied applies the last revision of the request that owns the unit of w,
// when it is in flight and w is the state write of its own job. It appends one
// audit entry, which names the principal, the state version, the request and
// the revision. It reports whether it applied a revision. A write of a person,
// of another job, or of an apply that did not succeed applies none, and makes
// no round trip or only the reads. The caller must fail the state write on an
// error, so that no state commits without its mark and its entry.
func (m StateMarker) MarkApplied(ctx context.Context, w *selfservice.StateWrite) (bool, error) {
	if !w.Owned || !w.Succeeded || w.Job == "" {
		return false, nil
	}

	// Defense in depth: the fence and the unit come from one state write, and
	// the query names the namespace of the unit. This check does not rely on
	// them.
	if w.Unit.Namespace() != m.fence.Namespace {
		return false, fmt.Errorf("%w: the state version of %q, fence names %q",
			namespace.ErrFenced, w.Unit, m.fence.Namespace)
	}

	// The empty unit ID of a request before its unit exists must not match.
	if w.Unit.UnitID() == "" {
		return false, fmt.Errorf("%w: the unit %q has no unit ID", selfservice.ErrInvalid, w.Unit)
	}

	req, found, err := m.tx.RequestOfUnit(ctx, w.Unit)
	if err != nil || !found {
		return false, err
	}

	c, err := readChange(ctx, m.tx, selfservice.RequestRef{
		Namespace: namespace.Name(req.Namespace), Blueprint: req.Blueprint, Name: req.Name,
	}, int(req.LastRevision), req.Version)
	if err != nil {
		return false, err
	}

	if c.rev.State.Terminal() || c.rev.Job != w.Job {
		return false, nil
	}

	if err := m.mark(ctx, &c, w); err != nil {
		return false, err
	}

	return true, nil
}

func (m StateMarker) mark(ctx context.Context, c *change, w *selfservice.StateWrite) error {
	if w.Version == "" || w.Subject == "" || w.PrincipalKind == "" {
		return fmt.Errorf("%w: a state write names its version, its principal and the kind of its principal",
			audit.ErrInvalidEntry)
	}

	applied, err := selfservice.NewApplied(selfservice.AppliedFacts{
		Version: w.Version, Subject: w.Subject, PrincipalKind: identity.Kind(w.PrincipalKind),
		Credential: w.Credential, TokenID: w.TokenID, Job: w.Job, NoWrite: false,
	})
	if err != nil {
		return err
	}

	was := c.rev.State

	_, err = c.apply(ctx, m.tx, &selfservice.RevisionChange{
		Ref: c.ref(), To: selfservice.StateApplied, Job: "", JobVersion: 0, Reason: "", Failures: nil,
		Applied: applied, Unit: identity.Object{}, Number: c.rev.Number, Version: c.req.Version,
	})
	if err != nil {
		return err
	}

	e := []audit.Entry{revisionEntry(c.now, c, was, writer{
		subject: w.Subject, kind: w.PrincipalKind, token: w.TokenID, action: selfservice.ActionStateApply,
		version: w.Version, job: string(w.Job),
		reason: fmt.Sprintf("the job of revision %d wrote the final state of its unit", c.rev.Number),
	})}
	if err := checkRequired(m.fence, e); err != nil {
		return err
	}

	return m.tx.Append(ctx, e)
}
