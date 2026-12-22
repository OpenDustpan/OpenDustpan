package writebacksvc

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/audit"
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
	case errors.Is(err, runner.ErrPoolRequired):
		e = r.s.entry(spec.Unit.Namespace(), spec, r.job.ID, "write-back stopped: runner.pool-required")
	default:
		return nil
	}

	if _, err := r.s.cfg.Audit.Append(ctx, r.claim.Fence, e); err != nil {
		return fmt.Errorf("write the audit entry of the job %s: %w", r.job.ID, err)
	}

	return nil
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
