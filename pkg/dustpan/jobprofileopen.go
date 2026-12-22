package dustpan

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/profile"
)

// jobProfileOpener opens the profiles of a job for its steps. The checks of the
// start are in the past: the settings of the unit, the protected branches and
// the gates can change while a job runs, so it makes them again at each open.
type jobProfileOpener struct {
	jobProfiles

	// ref tells whether a ref is protected now. Nil protects no ref.
	ref job.RefProtected
}

var _ runnerapi.JobProfiles = jobProfileOpener{jobProfiles: jobProfiles{
	attachments: nil, profiles: nil, settings: nil, gates: nil, log: nil,
}, ref: nil}

// OpenJobProfiles implements runnerapi.JobProfiles.
func (o jobProfileOpener) OpenJobProfiles(
	ctx context.Context, by audit.Entry, j *job.Job, phase job.PhaseKind, step string,
) (profile.JobValues, error) {
	var none profile.JobValues

	if o.profiles == nil {
		return none, fmt.Errorf("%w: profiles", ErrMissingOption)
	}

	unit := j.Spec.Unit

	if err := o.checkRef(ctx, j); err != nil {
		return none, err
	}

	if err := o.CheckLocation(ctx, unit, j.Spec.Location); err != nil {
		return none, err
	}

	if err := o.refuseGates(ctx, unit); err != nil {
		return none, err
	}

	// The subject is that of the entry: the job session of the launcher. The
	// authority of each attachment decides, and not this principal.
	var who identity.Principal

	who.Subject = by.Subject
	who.JobID = string(j.ID)

	got, err := o.profiles.OpenForJob(ctx, &profile.Actor{Principal: who, By: by}, profile.JobOpen{
		Job: string(j.ID), Phase: phase, Step: step, Unit: unit, Profiles: j.Spec.Profiles,
	})
	if err != nil {
		return none, fmt.Errorf("open the profiles of job %s: %w", j.ID, err)
	}

	return got, nil
}

// checkRef refuses a job whose ref was not protected at the start, or is not
// protected now.
func (o jobProfileOpener) checkRef(ctx context.Context, j *job.Job) error {
	loc := j.Spec.Location
	if !j.Spec.RefProtected || o.ref == nil {
		return fmt.Errorf("%w: ref %q was not a protected branch at the start of the job",
			job.ErrSecretsWithheld, loc.Ref)
	}

	protected, err := o.ref.RefProtected(ctx, j.Spec.Unit.Namespace(), loc.Ref)
	if err != nil {
		return fmt.Errorf("read the protected branches: %w", err)
	}

	if !protected {
		return fmt.Errorf("%w: ref %q is no longer a protected branch: protect it again, or start a new job "+
			"from a protected branch", job.ErrSecretsWithheld, loc.Ref)
	}

	return nil
}

// newJobProfileOpener returns the opener of the runner protocol, or nil for a
// server that keeps no profiles or cannot read the gates.
func newJobProfileOpener(svc services, cfg *settings) (runnerapi.JobProfiles, error) {
	// The nil interface tells the API that no job of this server has a profile.
	var none runnerapi.JobProfiles

	gates, ok := cfg.namespaceStore.(gate.Store)
	if !ok || cfg.profiles.store == nil {
		return none, nil
	}

	port, err := newJobProfiles(svc, cfg, newJobPlanner(cfg), jobGates{snapshots: gates, members: newInventoryFacts(cfg)})
	if err != nil {
		return none, err
	}

	out := jobProfileOpener{jobProfiles: port, ref: nil}
	if cfg.sourceFilters != nil {
		out.ref = jobRefProtected{filters: cfg.sourceFilters}
	}

	return out, nil
}
