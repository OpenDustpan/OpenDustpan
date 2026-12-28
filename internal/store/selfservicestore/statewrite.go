package selfservicestore

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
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
// no round trip or only the reads. When the facts of the write cannot be
// recorded, it applies the revision with the cause (selfservice.RecordApplied).
// The caller must fail the state write on an error, so that no state commits
// without its mark and its entry.
func (m StateMarker) MarkApplied(ctx context.Context, w *selfservice.StateWrite) (bool, error) {
	if !canMark(w) {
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

// canMark reports whether w can be the state write of the job of a revision. It
// uses no transaction. A job claim counts only with a job token, so a write with
// another credential is a write of no job.
func canMark(w *selfservice.StateWrite) bool {
	return w.Owned && w.Succeeded && w.Job != "" && w.Credential == identity.CredentialJobToken
}

// mark applies the revision of c. Facts that cannot be recorded do not fail it.
// An error of the transaction does.
func (m StateMarker) mark(ctx context.Context, c *change, w *selfservice.StateWrite) error {
	applied := selfservice.RecordApplied(c.home, selfservice.AppliedFacts{
		Version: w.Version, Subject: w.Subject, PrincipalKind: identity.Kind(w.PrincipalKind),
		Credential: w.Credential, TokenID: w.TokenID, Bootstrap: w.Bootstrap, Job: w.Job, NoWrite: false,
	})

	was := c.rev.State

	_, err := c.apply(ctx, m.tx, &selfservice.RevisionChange{
		Ref: c.ref(), To: selfservice.StateApplied, Job: "", JobVersion: 0, Reason: "", Failures: nil,
		Applied: applied, Provision: nil, Unit: identity.Object{}, Number: c.rev.Number, Version: c.req.Version,
	})
	if err != nil {
		return err
	}

	e := []audit.Entry{revisionEntry(c.now, c, was, markWriter(c.rev.Number, applied))}
	if err := checkRequired(m.fence, e); err != nil {
		return err
	}

	return m.tx.Append(ctx, e)
}

// markWriter returns who applied the revision number, from the facts that the
// record keeps and not from the state write: so no text of it can fail the
// entry. With a cause, the entry has the server as its subject, the cause, and
// the state version and the job that the record keeps.
func markWriter(number int, a *selfservice.Applied) writer {
	reason := fmt.Sprintf("the job of revision %d wrote the final state of its unit", number)
	f := a.Facts()

	if cause := a.Cause(); cause != "" {
		return writer{
			subject: history.ServerSubject, kind: "", token: "", action: selfservice.ActionStateApply,
			version: f.Version, job: string(f.Job),
			reason: fmt.Sprintf("%s; its origin could not be recorded: %s", reason, cause),
		}
	}

	return writer{
		subject: f.Subject, kind: string(f.PrincipalKind), token: f.TokenID, action: selfservice.ActionStateApply,
		version: f.Version, job: string(f.Job), reason: reason,
	}
}
