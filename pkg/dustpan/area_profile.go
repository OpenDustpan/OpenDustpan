package dustpan

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/api/idempotent"
	profileapi "opendustpan.org/opendustpan/internal/api/profile"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/expr"
	"opendustpan.org/opendustpan/internal/profileattachsvc"
	"opendustpan.org/opendustpan/internal/profilediff"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/session"
)

// profileSettings holds the stores of profiles.
type profileSettings struct {
	// store keeps the profiles, or is nil. Without it the server serves no
	// profile route.
	store profile.Store
	// sessions keeps the open sessions. It is set with the store: without
	// it the server serves no profile route.
	sessions profile.Sessions
	// attachments keeps the profile attachments. It is set with the store:
	// without it the server does not start.
	attachments profile.Attachments
	// service is the one profile service of the server. sharedProfileService
	// makes it at the first call of the assembly.
	service *profile.Service
}

// defaultProfileSettings returns the profile settings before any option
// runs: no store.
func defaultProfileSettings() profileSettings {
	return profileSettings{store: nil, sessions: nil, attachments: nil, service: nil}
}

// WithProfileStore sets the store of profiles. It is optional: without it the
// server serves no profile route.
func WithProfileStore(st profile.Store) Option {
	return func(o *settings) { o.profiles.store = st }
}

// WithProfileSessions sets the store of open sessions. It is optional with
// the store: without it the server serves no profile route.
func WithProfileSessions(st profile.Sessions) Option {
	return func(o *settings) { o.profiles.sessions = st }
}

// WithProfileAttachments sets the store of profile attachments. A server with
// a profile store needs it: without it New returns ErrMissingOption.
func WithProfileAttachments(st profile.Attachments) Option {
	return func(o *settings) { o.profiles.attachments = st }
}

// profileInputs holds the values that newProfileHandler reads. The
// assembly fills each field; the profile area reads no other value.
type profileInputs struct {
	// store keeps the profiles, or is nil: then the server serves no
	// profile route.
	store profile.Store
	// openSessions keeps the open sessions, or is nil: then the server
	// serves no profile route.
	openSessions profile.Sessions
	// attachments keeps the profile attachments.
	attachments profile.Attachments
	// profiles is the profile service, or nil: then the server serves no
	// profile route.
	profiles *profile.Service
	// entries is the namespace store. It must keep audit entries too.
	entries    namespace.Store
	namespaces *namespace.Service
	sealer     profile.Sealer

	authenticator identity.Authenticator
	authorizer    identity.Authorizer
	// addressGate checks the client address against the IP allowlist of the
	// namespace in the path, with no policy, or is nil with no allowlist store.
	addressGate interface {
		CheckAddress(ctx context.Context, ns namespace.Name) error
	}
	// sessions checks the console session cookie, or is nil with no
	// console sign-in. policies is the session policy service, or nil.
	sessions    *sessionauth.Checker
	policies    *session.Policies
	idempotency *idempotent.Middleware

	denialLimiter *denylimit.Limiter
	onFailure     func()
	logger        *slog.Logger
	now           func() time.Time
	// retention is the recovery window of a deleted profile: the
	// soft-delete retention of the units. Zero means the default of 30 days.
	retention time.Duration
	// fresh decides whether a change asks for a fresh authentication.
	fresh freshstep.Policy
	// notifier receives the notifications of profile changes, or is nil:
	// then the service sends none and logs each one.
	notifier notify.Outbox
	// units finds the stacks and workspaces that a block names, or is nil:
	// then a save of such a block fails.
	units job.UnitResolver
	// deletedUnits finds the deleted ones, or is nil: then a rollback to a
	// source that is not live fails.
	deletedUnits inventory.DeletedReader
}

// newProfileHandler builds the profile API, or returns nil when no profile
// store is set.
func newProfileHandler(in profileInputs) (http.Handler, error) {
	if in.store == nil {
		return nil, nil //nolint:nilnil // No profile API: no profile store is set.
	}

	if in.openSessions == nil {
		return nil, fmt.Errorf("%w: profile sessions", ErrMissingOption)
	}

	if in.attachments == nil {
		return nil, fmt.Errorf("%w: profile attachments", ErrMissingOption)
	}

	if in.profiles == nil {
		return nil, fmt.Errorf("%w: profile service", ErrMissingOption)
	}

	profiles := in.profiles

	entries, ok := in.entries.(audit.Store)
	if !ok {
		return nil, fmt.Errorf("namespace store keeps no audit entries: %w", ErrMissingOption)
	}

	// A nil *session.Policies must not become a non-nil interface.
	var sessionPolicy profileapi.SessionPolicy
	if in.policies != nil {
		sessionPolicy = in.policies
	}

	diffs, err := profilediff.New(profiles, in.sealer)
	if err != nil {
		return nil, fmt.Errorf("profile diff service: %w", err)
	}

	attachments, err := newProfileAttachments(in, profiles, entries)
	if err != nil {
		return nil, err
	}

	handler, err := profileapi.NewHandler(profileapi.Config{
		Attachments:   attachments,
		Diffs:         diffs,
		AddressGate:   in.addressGate,
		Idempotency:   in.idempotency,
		SessionPolicy: sessionPolicy,
		Profiles:      profiles,
		Opens:         nil,
		Authenticator: in.authenticator,
		Authorizer:    in.authorizer,
		Sessions:      in.sessions,
		Logger:        in.logger,
		Now:           in.now,

		Namespaces:     in.namespaces,
		Audit:          entries,
		OnAuditFailure: in.onFailure,
		DenialLimiter:  in.denialLimiter,
	})
	if err != nil {
		return nil, fmt.Errorf("profile api: %w", err)
	}

	handler.SetFreshPolicy(in.fresh)

	return handler, nil
}

// attachmentStores is what the attachments read from the namespace store: the
// stable IDs of the units, the collections and the principals.
type attachmentStores interface {
	access.Units
	collection.Store
	principal.Store
}

// newProfileAttachments builds the service that attaches profiles to objects.
func newProfileAttachments(
	in profileInputs, profiles *profile.Service, entries audit.Store,
) (*profileattachsvc.Service, error) {
	stores, ok := in.entries.(attachmentStores)
	if !ok {
		return nil, fmt.Errorf(
			"profile attachments need a namespace store with unit IDs, collections and principals: %w",
			ErrMissingOption,
		)
	}

	objects, err := profileattachsvc.NewStoreObjects(stores, stores)
	if err != nil {
		return nil, fmt.Errorf("profile attachment objects: %w", err)
	}

	svc, err := profileattachsvc.New(profileattachsvc.Config{
		Attachments: in.attachments, Profiles: in.store, Reads: profiles, Objects: objects,
		Principals: jobGroups{principals: stores}, Namespaces: in.entries, Audit: entries,
		Authorizer: in.authorizer, Now: in.now,
	})
	if err != nil {
		return nil, fmt.Errorf("profile attachment service: %w", err)
	}

	return svc, nil
}

// newProfileService builds the profile service of the inputs in. The store and
// the sessions are set.
func newProfileService(in profileInputs, opts ...profile.Option) (*profile.Service, error) {
	entries, ok := in.entries.(audit.Store)
	if !ok {
		return nil, fmt.Errorf("namespace store keeps no audit entries: %w", ErrMissingOption)
	}

	// The Expr engine takes its run slots from one limiter, which the
	// server makes for the profile API: it computes the expressions of
	// each open with it.
	evaluator, err := expr.New(expr.NewLimiter())
	if err != nil {
		return nil, fmt.Errorf("profile expression engine: %w", err)
	}

	opts = append(opts, profile.WithFreshPolicy(in.fresh), profile.WithLostRefusalCount(in.onFailure))
	if in.units != nil {
		opts = append(opts, profile.WithUnits(profileUnits{units: in.units, deleted: in.deletedUnits}))
	}

	profiles, err := profile.NewService(profile.Config{
		Store:      in.store,
		Namespaces: in.entries,
		Sealer:     in.sealer,
		Audit:      entries,
		Authorizer: in.authorizer,
		Sessions:   in.openSessions,
		Evaluator:  evaluator,
		Now:        in.now,
		Retention:  in.retention,
		Notifier:   in.notifier,
		Logger:     in.logger,
	}, opts...)
	if err != nil {
		return nil, fmt.Errorf("profile service: %w", err)
	}

	return profiles, nil
}
