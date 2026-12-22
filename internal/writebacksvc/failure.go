package writebacksvc

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

// auditFailure writes the audit entry of a run that a security rule stopped. An
// other failure has only the entry of the job itself.
func (r *run) auditFailure(ctx context.Context, err error) error {
	spec := &r.job.Spec

	var e audit.Entry

	switch {
	case errors.Is(err, forge.ErrUntrustedCommit):
		e = r.s.entry(spec.Unit.Namespace(), spec, r.job.ID,
			"write-back stopped: a commit with the trailer of the job is not from the connection")
		e.Kind = audit.KindSecurity
		e.Changes = append(e.Changes, untrustedChanges(err)...)
	case errors.Is(err, runner.ErrPoolRequired):
		e = r.s.entry(spec.Unit.Namespace(), spec, r.job.ID, "write-back stopped: runner.pool-required")
	default:
		return nil
	}

	// The entry comes before the end of the job, so no job ends without it. When
	// the end then fails, the next claim writes the entry again.
	err = limited(ctx, func(ctx context.Context) error {
		_, appendErr := r.s.cfg.Audit.Append(ctx, r.claim.Fence, e)

		return appendErr
	})
	if err != nil {
		return fmt.Errorf("write the audit entry of the job %s: %w", r.job.ID, err)
	}

	return nil
}

// untrustedChanges names the commit and the failed check of err for the audit
// log. The adapter puts no text of the Git host in them.
func untrustedChanges(err error) []audit.Change {
	u, ok := errors.AsType[*forge.UntrustedCommitError](err)

	// Defense in depth: the adapter checks the ID too. This check stays so that
	// a different adapter cannot put a text into the audit log.
	if !ok || forge.ValidateCommitID(u.Commit) != nil {
		return nil
	}

	return []audit.Change{changeOf("commit", u.Commit), changeOf("check", short(u.Check))}
}

// entry returns the audit entry of the server for the unit of spec. It is a
// denied write-back until the caller changes it.
func (s *Service) entry(ns namespace.Name, spec *job.Spec, id job.ID, reason string) audit.Entry {
	return audit.Entry{
		At:         s.cfg.Now().UTC(),
		Namespace:  ns,
		Subject:    history.ServerSubject,
		IDPSubject: "",
		TokenID:    "",
		Action:     string(job.ActionUnitWriteBack),
		Object:     spec.Unit.String(),
		Version:    "",
		ValuePath:  "",
		ValueCount: nil,
		Changes: []audit.Change{
			changeOf("repository", spec.Location.Repository), changeOf("connectionId", spec.Location.Connection),
		},
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeDenied,
		RequestID:     "",
		ObjectID:      spec.Unit.UnitID(),
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: audit.PrincipalKindService,
		JobID:         string(id),
		Reason:        reason,
		Origin:        nil,
	}
}

// errorClass names the class of err for a log line, with no text of the Git host.
func errorClass(err error) string {
	for _, known := range []struct {
		is   error
		name string
	}{
		{errPanic, "panic"},
		{forge.ErrUntrustedCommit, "githost_untrusted_commit"},
		{forge.ErrAuth, "githost_auth"},
		{forge.ErrConnectionNotFound, "githost_connection_not_found"},
		{forge.ErrRefused, "githost_refused"},
		{forge.ErrConflict, "githost_conflict"},
		{forge.ErrNotFound, "githost_not_found"},
		{forge.ErrTooLarge, "githost_too_large"},
		{forge.ErrUnsupported, "githost_unsupported"},
		{forge.ErrInvalid, "githost_invalid"},
		{forge.ErrUnavailable, "githost_unavailable"},
	} {
		if errors.Is(err, known.is) {
			return known.name
		}
	}

	return durable.ErrorClass(err)
}
