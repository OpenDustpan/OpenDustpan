package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// Reason classes of a refused state change. The entry holds the class and no
// text of the request.
const (
	reasonUnauthenticated = "unauthenticated"
	reasonManageDenied    = "manage-denied"
	reasonVersionRevoked  = "version revoked"
	reasonReverseMove     = "reverse move"
	reasonYankUnsupported = "yank unsupported for this kind"
)

// ChangeState changes one version in the namespace of the checked address.
//
// Each refusal writes one audit entry. A refusal before the namespace record
// is read (no caller, no grant, a request that is not valid, an unknown
// namespace) goes to the installation scope through the denial limiter. A
// refusal of the store (a reverse move, a move out of revoked, an unknown
// version) goes to the namespace. A repeat of the current state is not a
// refusal and writes no entry.
func (s *Service) ChangeState(
	ctx context.Context,
	c *Caller,
	move registry.Move,
	reason string,
) error {
	addr, version := move.Address, move.Version
	if err := c.check(); err != nil {
		s.denyServerLimited(ctx, c, identity.ActionRegistryManage, reasonUnauthenticated)

		return err
	}

	// Defense in depth: the route authorizes registry:manage before it calls
	// the service. This check stays so that a new caller of the service, or a
	// route that lost its check, cannot change a state without the action. It
	// does not rely on the route.
	if err := s.authorizeManage(ctx, c, addr.Namespace); err != nil {
		return err
	}

	// Defense in depth: the HTTP adapter parses the address, the version and
	// the target, and the store checks the move again. This check stays so
	// that no request that is not valid reaches the store. It does not rely on
	// the adapter or on the store.
	if err := move.Validate(); err != nil {
		s.denyInNamespace(ctx, c, addr.Namespace, serverDenial{
			action:  identity.ActionRegistryManage,
			outcome: audit.OutcomeDenied,
			reason:  reasonInvalidRequest,
			changes: nil,
		})

		return fmt.Errorf("validate move: %w", err)
	}

	// Defense in depth: the HTTP adapter checks the length of the reason, and
	// State.Transition checks it again in the store. This check stays so that
	// no move without a valid reason reaches the store. It does not rely on
	// the adapter or on the store.
	if strings.TrimSpace(reason) == "" || audit.ValidateReason(reason) != nil {
		s.denyInNamespace(ctx, c, addr.Namespace, serverDenial{
			action:  identity.ActionRegistryManage,
			outcome: audit.OutcomeDenied,
			reason:  reasonInvalidRequest,
			changes: nil,
		})

		return fmt.Errorf("%w: release reason", registry.ErrInvalid)
	}

	rec, err := s.namespaces.GetNamespace(ctx, addr.Namespace)
	if err != nil {
		s.refuseNamespace(ctx, c, identity.ActionRegistryManage, err)

		return notFound(err)
	}

	// Defense in depth: the HTTP handler refuses a target that the kind does
	// not allow, for example a yank of a provider, and the store checks it
	// again. This check stays so that a new caller of the service gets the
	// refusal and its audit entry. It does not rely on the handler or on the
	// store.
	if err = move.CheckTarget(); err != nil {
		s.refuseMove(ctx, c, rec, move, err)

		return fmt.Errorf("check move target: %w", err)
	}

	e := s.entry(c, rec.Name, identity.ActionRegistryManage, addr.Label()+"@"+version)
	e.Reason = reason

	if err = s.store.Move(ctx, move, rec.Fence(), e); err != nil {
		s.refuseMove(ctx, c, rec, move, err)

		return fmt.Errorf("change release state: %w", err)
	}

	return nil
}

// authorizeManage checks the registry manage action of c in ns. A denial
// writes a denied entry, and a failure of the authorizer a failure entry, in
// the log that denyInNamespace selects.
func (s *Service) authorizeManage(ctx context.Context, c *Caller, ns namespace.Name) error {
	err := s.authorizer.Authorize(ctx, c.Principal, identity.ActionRegistryManage, identity.NamespaceObject(ns))
	if err == nil {
		return nil
	}

	s.refuseAuthorize(ctx, c, ns, authorizeRefusal{
		action: identity.ActionRegistryManage, denied: reasonManageDenied, err: err,
	})

	return fmt.Errorf("authorize release change: %w", err)
}

// authorizeRefusal is an authorization that failed: the action, the reason
// class of a denial and the error of the authorizer.
type authorizeRefusal struct {
	action identity.Action
	denied string
	err    error
}

// refuseAuthorize writes the entry of the authorization refusal f of c in ns,
// in the log that denyInNamespace selects. A denial writes a
// denied entry with the reason class denied. Every other error of the
// authorizer writes a failure entry, and its cause goes to the log only.
func (s *Service) refuseAuthorize(ctx context.Context, c *Caller, ns namespace.Name, f authorizeRefusal) {
	d := serverDenial{action: f.action, outcome: audit.OutcomeDenied, reason: f.denied, changes: nil}

	if !errors.Is(f.err, identity.ErrDenied) {
		// The cause goes to the log only: the error of the authorizer can hold the
		// name of a store or a host.
		s.logger.ErrorContext(ctx, "authorizer failed for a registry request",
			slog.String("action", string(f.action)), slog.Any("cause", f.err))

		d.outcome, d.reason = audit.OutcomeFailure, reasonAuthorizeError
	}

	s.denyInNamespace(ctx, c, ns, d)
}

// refuseNamespace writes the entry of a request whose namespace record cannot
// be read, in the installation scope through the denial limiter. An unknown
// namespace writes a denied entry. A store error writes a failure entry.
func (s *Service) refuseNamespace(ctx context.Context, c *Caller, action identity.Action, err error) {
	d := serverDenial{action: action, outcome: audit.OutcomeDenied, reason: reasonNotFound, changes: nil}

	if !errors.Is(err, namespace.ErrNotFound) {
		d.outcome, d.reason = audit.OutcomeFailure, reasonStoreRead
	}

	s.denyServerLimitedWith(ctx, c, d)
}

// moveRefusal returns the outcome and the reason class of a refused move. It
// never returns an empty class, so no refusal of the store writes no entry
// (fail closed).
func moveRefusal(err error) (audit.Outcome, string) {
	switch {
	case errors.Is(err, registry.ErrRevoked):
		return audit.OutcomeDenied, reasonVersionRevoked
	case errors.Is(err, registry.ErrReverseMove):
		return audit.OutcomeDenied, reasonReverseMove
	case errors.Is(err, registry.ErrYankUnsupported):
		return audit.OutcomeDenied, reasonYankUnsupported
	case errors.Is(err, registry.ErrNotFound):
		return audit.OutcomeDenied, reasonNotFound
	case errors.Is(err, registry.ErrInvalid):
		return audit.OutcomeDenied, reasonInvalidRequest
	case errors.Is(err, namespace.ErrFenced):
		return audit.OutcomeFailure, reasonFenced
	}

	return audit.OutcomeFailure, reasonStoreError
}

// refuseMove writes the entry of a move that the store refused, in the
// namespace rec. The entry names the release, the version, the requested
// state and the reason class. It holds no text of the reason of the request.
// A failed append is logged with a fixed text and counted; the refusal stays
// the answer.
func (s *Service) refuseMove(ctx context.Context, c *Caller, rec namespace.Namespace, move registry.Move, err error) {
	outcome, reason := moveRefusal(err)

	e := s.entry(c, rec.Name, identity.ActionRegistryManage, move.Address.Label()+"@"+move.Version)
	e.Version = move.Version
	e.Outcome = outcome
	e.Reason = reason
	e.Changes = []audit.Change{{Key: "registry.state", Old: nil, New: move.Target.String(), Layer: "", TakesEffect: ""}}

	if _, appendErr := s.auditor.Append(context.WithoutCancel(ctx), rec.Fence(), e); appendErr != nil {
		// The cause is a fixed text: the error of the audit store can hold a host,
		// a user or a statement, and the log must not carry it.
		s.logger.ErrorContext(ctx, "audit append failed for a refused release state change",
			slog.String("namespace", rec.Name.String()), slog.String("reason", reason),
			slog.String("cause", "audit store append failed"))
		s.onAudit()
	}
}

// fileURLSubject is the subject of the entry of a refused file download. The
// file route of the registry protocol takes a signed URL and no sign-in, so
// the request names no principal. The entry of the download document, which
// the HTTP adapter writes, names the principal that got the URL.
const fileURLSubject = "registry-file-url"

// refuseSignedFile writes the entry of a refused signed download of a file of
// the version at addr, with outcome and reason. The entry goes to the namespace through the denial
// limiter: the holder of a signed URL can repeat the request, and the limiter
// bounds the entries of one window to one, with the count of the others.
// When the namespace cannot be read, the entry goes to the installation
// scope. A failed append is logged with a fixed text and counted; the refusal
// stays the answer.
func (s *Service) refuseSignedFile(
	ctx context.Context, addr registry.Address, version string, outcome audit.Outcome, reason string,
) {
	e := s.serverEntry(nil, serverDenial{
		action: identity.ActionRegistryRead, outcome: outcome, reason: reason, changes: nil,
	})
	e.Subject = fileURLSubject

	rec, err := s.namespaces.GetNamespace(ctx, addr.Namespace)
	if err != nil {
		s.denyServerLimitedWith(ctx, nil, serverDenial{
			action:  identity.ActionRegistryRead,
			outcome: outcome,
			reason:  reason,
			changes: nil,
		})

		return
	}

	e.Namespace = rec.Name
	e.Object = addr.Label() + "@" + version
	e.Version = version

	key := denylimit.Key{
		Principal: e.Subject,
		Action:    e.Action,
		Kind:      limiterKind + reason,
		Scope:     rec.Name.String(),
	}.ForJob(e.JobID)

	decision := s.limiter.Allow(key)

	// The counts of earlier windows go out after the entry of this refusal.
	defer s.flushDenials(ctx, decision.Flush)

	if !decision.Write {
		return
	}

	if decision.Overflow {
		s.appendServer(ctx, s.overflowEntry(decision.Suppressed))

		return
	}

	if decision.Suppressed > 0 {
		e.Reason = fmt.Sprintf(
			"%s; %d further refusals since the last entry",
			reason,
			decision.Suppressed,
		)
	}

	if _, appendErr := s.auditor.Append(context.WithoutCancel(ctx), rec.Fence(), e); appendErr != nil {
		// The cause is a fixed text: the error of the audit store can hold a host,
		// a user or a statement, and the log must not carry it.
		s.logger.ErrorContext(ctx, "audit append failed for a refused signed download",
			slog.String("namespace", rec.Name.String()), slog.String("cause", "audit store append failed"))
		s.onAudit()
		// The count stays in the limiter, so the next refusal of the key writes it.
		s.limiter.Release(key, decision)
	}
}
