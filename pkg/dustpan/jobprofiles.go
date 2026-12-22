package dustpan

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/profile"
)

// jobProfilePort is what the job service asks about the profiles of a unit. The
// field Profiles of job.ServiceConfig describes each method.
type jobProfilePort interface {
	HasProfiles(ctx context.Context, unit identity.Object) (bool, error)
	OwnLocation(ctx context.Context, unit identity.Object, l job.Location) (bool, error)
	FixProfiles(ctx context.Context, unit identity.Object) ([]job.ProfilePin, error)
}

// noJobProfiles is the port of a server that keeps no profiles. No
// one can attach a profile there, so no profile covers a unit.
type noJobProfiles struct{}

var _ jobProfilePort = noJobProfiles{}

// HasProfiles implements jobProfilePort.
func (noJobProfiles) HasProfiles(context.Context, identity.Object) (bool, error) { return false, nil }

// OwnLocation implements jobProfilePort. It fails closed.
func (noJobProfiles) OwnLocation(context.Context, identity.Object, job.Location) (bool, error) {
	return false, nil
}

// FixProfiles implements jobProfilePort. It fails closed.
func (noJobProfiles) FixProfiles(context.Context, identity.Object) ([]job.ProfilePin, error) {
	return nil, fmt.Errorf("%w: profiles", ErrMissingOption)
}

// jobProfiles is the port over the attachments, the profile service
// and the settings of the units.
type jobProfiles struct {
	attachments profile.Attachments
	profiles    *profile.Service
	// settings reads the code location of a unit, or is nil when the server
	// keeps no unit settings: then no location is the location of the unit.
	settings *settingsPlanner
}

var _ jobProfilePort = jobProfiles{attachments: nil, profiles: nil, settings: nil}

// newJobProfiles returns the profile port of the job service.
//
//nolint:ireturn // The port is the contract of the result.
func newJobProfiles(svc services, cfg *settings, planner job.Planner) (jobProfilePort, error) {
	if cfg.profiles.store == nil {
		return noJobProfiles{}, nil
	}

	profiles, err := sharedProfileService(svc, cfg)
	if err != nil {
		return nil, err
	}

	if profiles == nil {
		return nil, fmt.Errorf("%w: the sessions and the attachments of the profiles", ErrMissingOption)
	}

	out := jobProfiles{attachments: cfg.profiles.attachments, profiles: profiles, settings: nil}
	if p, ok := planner.(settingsPlanner); ok {
		out.settings = &p
	}

	return out, nil
}

// HasProfiles implements jobProfilePort.
func (p jobProfiles) HasProfiles(ctx context.Context, unit identity.Object) (bool, error) {
	found, err := p.attachments.AttachmentsFor(ctx, unit)
	if err != nil {
		return false, fmt.Errorf("profile attachments of %s: %w", unit, err)
	}

	return len(found) > 0, nil
}

// OwnLocation implements jobProfilePort. It compares the stored values, and a
// name in other letter cases is another repository.
func (p jobProfiles) OwnLocation(ctx context.Context, unit identity.Object, l job.Location) (bool, error) {
	if p.settings == nil {
		return false, nil
	}

	// No location: the default connection of the namespace counts too.
	var none job.Location

	eff, err := p.settings.effectiveFor(ctx, unit, none)
	if err != nil {
		return false, err
	}

	return eff.Repository.Value != "" && l.Repository == eff.Repository.Value &&
		l.Connection == eff.Connection.Value, nil
}

// FixProfiles implements jobProfilePort.
func (p jobProfiles) FixProfiles(ctx context.Context, unit identity.Object) ([]job.ProfilePin, error) {
	pins, err := p.profiles.FixForUnit(ctx, unit)
	if err != nil {
		return nil, fmt.Errorf("profiles of %s: %w", unit, err)
	}

	return pins, nil
}

// sharedProfileService returns the one profile service of the server, for the
// profile API and for the jobs, or nil when the server keeps no profiles or
// lacks a store of them. One service has one limit on the expressions that run
// at the same time.
func sharedProfileService(svc services, cfg *settings) (*profile.Service, error) {
	if cfg.profiles.service != nil {
		return cfg.profiles.service, nil
	}

	records := principalStoreOf(cfg)
	if cfg.profiles.store == nil || cfg.profiles.sessions == nil || cfg.profiles.attachments == nil || records == nil {
		return nil, nil //nolint:nilnil // No profile service: the callers name the option that is missing.
	}

	var in profileInputs

	in.store, in.openSessions, in.attachments = cfg.profiles.store, cfg.profiles.sessions, cfg.profiles.attachments
	in.entries, in.namespaces, in.sealer, in.authorizer = cfg.namespaceStore, svc.namespaces, svc.secrets, cfg.authorizer
	in.logger, in.now, in.retention = cfg.logger, cfg.now, cfg.softDeleteRetention
	in.fresh, in.notifier = freshPolicyOf(cfg), profileOutboxOf(cfg)

	service, err := newProfileService(in, profile.WithJobs(cfg.profiles.attachments, profileAuthority(records)))
	if err != nil {
		return nil, err
	}

	cfg.profiles.service = service

	return service, nil
}

// profileOutboxOf returns the outbox of the sink store, which receives the
// notifications of profile changes, or nil for a sink store with no outbox.
//
//nolint:ireturn // The port is the contract of the result.
func profileOutboxOf(cfg *settings) notify.Outbox {
	outbox, ok := cfg.sinks.store.(notify.Outbox)
	if !ok {
		return nil
	}

	return outbox
}

// profileAuthority returns the reader of the attachment authorities over the
// principal records. The answer never carries the administrator flag, a token
// or a session: the grants of the record decide.
func profileAuthority(
	records principal.Store,
) func(ctx context.Context, ns namespace.Name, id string) (identity.Principal, error) {
	return func(ctx context.Context, ns namespace.Name, id string) (identity.Principal, error) {
		var none identity.Principal

		p, err := records.GetPrincipal(ctx, id)

		switch {
		case errors.Is(err, principal.ErrNotFound):
			return none, fmt.Errorf("%w: no principal %s exists", profile.ErrAttachmentAuthority, id)
		case err != nil:
			return none, fmt.Errorf("principal %s: %w", id, err)
		case !p.DisabledAt.IsZero():
			return none, fmt.Errorf("%w: principal %s is disabled", profile.ErrAttachmentAuthority, id)
		case p.ID != id, p.Namespace != "" && p.Namespace != ns, identity.IsNamespaceServiceSubject(p.Subject):
			// Defense in depth: the store reads by the ID, and an attach
			// takes only the principal of a caller in its namespace. This
			// check stays so that a restored attachment never opens a
			// profile as a principal of another namespace or of the server.
			return none, fmt.Errorf("%w: principal %s cannot be an authority", profile.ErrAttachmentAuthority, id)
		default:
		}

		return identity.Principal{
			Subject: p.Subject, DisplayName: p.DisplayName, Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
			TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: identity.Kind(p.Kind),
			Credential: identity.CredentialAccessToken, JobID: "",
		}, nil
	}
}
