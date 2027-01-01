package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

// jobProfilePort is what the job service asks about the profiles of a unit. The
// field Profiles of job.ServiceConfig describes each method.
type jobProfilePort interface {
	HasProfiles(ctx context.Context, unit identity.Object) (bool, error)
	CheckLocation(ctx context.Context, unit identity.Object, l job.Location) error
	FixProfiles(ctx context.Context, unit identity.Object) ([]job.ProfilePin, error)
}

// jobProfiles is the port over the attachments, the profile service
// and the settings of the units. The zero value is the port of a server that
// keeps no profiles: no one can attach a profile there, so no profile covers a
// unit.
type jobProfiles struct {
	attachments profile.Attachments
	profiles    *profile.Service
	// settings reads the code location of a unit, or is nil when the server
	// keeps no unit settings: then no location is the location of the unit.
	settings *settingsPlanner
	// gates finds the gates at profile.open, which the server cannot evaluate
	// for a job yet.
	gates profileGates
	log   *slog.Logger
}

// profileGates reads the enforced gates of a unit at some decision points.
// jobGates implements it.
type profileGates interface {
	enforcedAt(ctx context.Context, unit identity.Object, points ...gate.DecisionPoint) ([]job.EnforcedGate, error)
}

var _ jobProfilePort = jobProfiles{attachments: nil, profiles: nil, settings: nil, gates: nil, log: nil}

// newJobProfiles returns the profile port of the job service. It reads the settings
// of the units from cfg, so the start and the open always compare with the same ones.
func newJobProfiles(svc services, cfg *settings, gates profileGates) (jobProfiles, error) {
	out := jobProfiles{attachments: nil, profiles: nil, settings: nil, gates: gates, log: cfg.logger}
	if out.log == nil {
		out.log = slog.Default()
	}

	if cfg.profiles.store == nil {
		return out, nil
	}

	profiles, err := sharedProfileService(svc, cfg)
	if err != nil {
		return out, err
	}

	out.attachments, out.profiles = cfg.profiles.attachments, profiles
	out.settings = unitSettingsPlanner(cfg)

	return out, nil
}

// HasProfiles implements jobProfilePort.
func (p jobProfiles) HasProfiles(ctx context.Context, unit identity.Object) (bool, error) {
	if p.attachments == nil {
		return false, nil
	}

	found, err := p.attachments.AttachmentsFor(ctx, unit)
	if err != nil {
		return false, fmt.Errorf("profile attachments of %s: %w", unit, err)
	}

	return len(found) > 0, nil
}

// CheckLocation implements jobProfilePort. It compares the stored values, and a
// repository name in other letter cases is another repository.
func (p jobProfiles) CheckLocation(ctx context.Context, unit identity.Object, l job.Location) error {
	if p.settings == nil {
		return fmt.Errorf("%w: this server keeps no settings of the unit", job.ErrSecretsWithheld)
	}

	// No location: the default connection of the namespace counts too.
	var none job.Location

	eff, err := p.settings.effectiveFor(ctx, unit, none)
	if err != nil {
		return err
	}

	approved, err := p.settings.approved(ctx, unit)
	if err != nil {
		return err
	}

	const fix = "start the job from the code location of the unit"

	switch {
	case eff.Repository.Value == "":
		return fmt.Errorf("%w: the setting repository of the unit is empty: set the code location of the unit",
			job.ErrSecretsWithheld)
	case l.Repository != eff.Repository.Value:
		return fmt.Errorf("%w: repository %q is not the setting repository of the unit: %s",
			job.ErrSecretsWithheld, l.Repository, fix)
	case l.Connection != eff.Connection.Value:
		return fmt.Errorf("%w: connection %q is not the setting connection of the unit: %s",
			job.ErrSecretsWithheld, l.Connection, fix)
	case approved != unitsettings.LocationOf(l.Connection, l.Repository):
		// Defense in depth: the settings API checks the actions of the person who
		// changes the location. This check stays so that a location from another
		// writer, a restore or a new default connection gets no profile, and it
		// does not rely on that API.
		return fmt.Errorf("%w: nobody approved this code location of the unit: a person with the actions "+
			"profile:attach and profile:open on the profiles of the unit must save the settings of the unit again "+
			"and name the connection in them", job.ErrSecretsWithheld)
	default:
		return nil
	}
}

// FixProfiles implements jobProfilePort.
func (p jobProfiles) FixProfiles(ctx context.Context, unit identity.Object) ([]job.ProfilePin, error) {
	if p.profiles == nil {
		return nil, fmt.Errorf("%w: profiles", ErrMissingOption)
	}

	if err := p.refuseGates(ctx, unit); err != nil {
		return nil, err
	}

	pins, err := p.profiles.FixForUnit(ctx, unit)
	if err != nil {
		return nil, fmt.Errorf("profiles of %s: %w", unit, err)
	}

	return pins, nil
}

// refuseGates refuses a unit with an enforced gate at profile.open. This server
// cannot evaluate the gate for a job yet, so the job must not open the profile as
// if there were no gate.
func (p jobProfiles) refuseGates(ctx context.Context, unit identity.Object) error {
	if p.gates == nil {
		return fmt.Errorf("%w: the gates of the profiles", ErrMissingOption)
	}

	enforced, err := p.gates.enforcedAt(ctx, unit, gate.PointProfileOpen)
	if err != nil {
		// The text of the cause may hold detail of a driver. The log keeps it and
		// the caller reads a fixed text.
		p.log.ErrorContext(ctx, "read the gates of a unit at profile.open", slog.String("unit", unit.String()),
			slog.String("error", err.Error()))

		return fmt.Errorf("%w: the gates of the unit cannot be read, so the job gets no profile", job.ErrGateEnforced)
	}

	if len(enforced) > 0 {
		return &job.GateError{Gates: enforced}
	}

	return nil
}

// sharedProfileService returns the one profile service of the server, for the
// profile API and for the jobs. One service has one limit on the expressions
// that run at the same time. It answers ErrMissingOption when the server lacks
// a store that the jobs need.
func sharedProfileService(svc services, cfg *settings) (*profile.Service, error) {
	if cfg.profiles.service != nil {
		return cfg.profiles.service, nil
	}

	records := principalStoreOf(cfg)
	if cfg.profiles.store == nil || cfg.profiles.sessions == nil || cfg.profiles.attachments == nil || records == nil {
		return nil, fmt.Errorf(
			"%w: the sessions and the attachments of the profiles, and the principals", ErrMissingOption,
		)
	}

	var in profileInputs

	in.store, in.openSessions, in.attachments = cfg.profiles.store, cfg.profiles.sessions, cfg.profiles.attachments
	in.entries, in.namespaces, in.sealer, in.authorizer = cfg.namespaceStore, svc.namespaces, svc.secrets, cfg.authorizer
	in.logger, in.now, in.retention = cfg.logger, cfg.now, cfg.softDeleteRetention
	if cfg.observed != nil {
		in.onFailure = cfg.observed.IncAuditAppendFailure
	}

	in.fresh = freshPolicyOf(cfg)
	in.takeOutbox(cfg)
	in.takeUnits(cfg)

	service, err := newProfileService(in, profile.WithJobs(cfg.profiles.attachments, profileAuthority(records)))
	if err != nil {
		return nil, err
	}

	cfg.profiles.service = service

	return service, nil
}

// takeOutbox sets the outbox of the sink store, which receives the notifications
// of profile changes. A sink store with no outbox leaves it nil.
func (in *profileInputs) takeOutbox(cfg *settings) {
	if outbox, ok := cfg.sinks.store.(notify.Outbox); ok {
		in.notifier = outbox
	}
}

// takeUnits sets the finders of the live and the deleted stacks and workspaces. The
// save of a profile reads them for a block of outputs/opendustpan.
func (in *profileInputs) takeUnits(cfg *settings) {
	in.units = jobUnits{facts: newInventoryFacts(cfg)}

	if deleted, ok := cfg.inventoryReader.(inventory.DeletedReader); ok {
		in.deletedUnits = deleted
	}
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
