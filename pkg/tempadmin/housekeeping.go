package tempadmin

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// ExpiryAction is the action that the principal of an expiry on the schedule
// of the server, or at the use of an ended record, must hold on the
// installation.
const ExpiryAction = identity.ActionServerExpireTemporaryAdministrators

// housekeeper is the service principal that ends the temporary
// administrators on the schedule of the server and at the use of an ended
// record, with the Authorizer that decides its stored grants and the audit
// store of the installation that takes the entry of a denial.
type housekeeper struct {
	principal  identity.Principal
	authorizer identity.Authorizer
	audit      audit.ServerStore
}

// check returns an error that wraps ErrMissingDependency when h names no
// principal, no Authorizer or no audit store. A housekeeper has no default
// principal and no fallback.
func (h housekeeper) check() error {
	switch {
	case h.principal.Subject == "":
		return fmt.Errorf("%w: housekeeping principal", ErrMissingDependency)
	case h.authorizer == nil:
		return fmt.Errorf("%w: housekeeping authorizer", ErrMissingDependency)
	case h.audit == nil:
		return fmt.Errorf("%w: housekeeping audit store", ErrMissingDependency)
	}

	return nil
}

// authorize asks the Authorizer whether the principal of h may end the
// temporary administrators. On a denial, and on an authorizer that cannot
// decide, it writes one audit entry with the outcome denied that names the
// principal and the action, and returns an error that wraps
// identity.ErrDenied. req holds the client address and the request ID of a
// use, or empty values for the schedule.
func (h housekeeper) authorize(ctx context.Context, at time.Time, object string, req Request) error {
	if err := h.check(); err != nil {
		return fmt.Errorf("%w: %w", identity.ErrDenied, err)
	}

	p := h.principal

	err := h.authorizer.Authorize(ctx, p, ExpiryAction, identity.ServerObject())
	if err == nil {
		return nil
	}

	reason := fmt.Sprintf("denied: %s may not %s", p.Subject, ExpiryAction)
	if !errors.Is(err, identity.ErrDenied) {
		reason = fmt.Sprintf("denied: the authorizer could not decide for %s and %s", p.Subject, ExpiryAction)
	}

	e := h.entry(req)
	e.At = at
	e.Namespace = audit.ServerScope
	e.Kind = audit.KindChange
	e.Outcome = audit.OutcomeDenied
	e.Object = object
	e.Action = string(ExpiryAction)
	e.Reason = reason

	refusal := fmt.Errorf("expire temporary administrators: %s may not %s: %w", p.Subject, ExpiryAction,
		identity.ErrDenied)

	if _, appendErr := h.audit.AppendServer(ctx, e); appendErr != nil {
		return fmt.Errorf("%w: write denial entry: %w", refusal, appendErr)
	}

	return refusal
}

// entry returns the entry of an expiry that the principal of h runs: its
// subject and the kind of principal service, with the client address and the
// request ID of req.
func (h housekeeper) entry(req Request) audit.Entry {
	return audit.Entry{
		FenceVersion:  0,
		At:            time.Time{},
		Namespace:     "",
		Subject:       h.principal.Subject,
		IDPSubject:    "",
		TokenID:       "",
		Action:        "",
		Object:        "",
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      req.SourceIP,
		UserAgent:     "",
		Channel:       audit.ChannelAPI,
		Kind:          "",
		Outcome:       "",
		RequestID:     req.RequestID,
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		Reason:        "",
		PrincipalKind: audit.PrincipalKindService,
		JobID:         "",
		Origin:        nil,
	}
}

// SweepScheduled ends the temporary administrators on the schedule of the
// server, as the service principal p. It asks authz whether p may do
// ExpiryAction on the installation before it reads or changes a record, and
// each expiry entry names p. A denial, an authorizer that cannot decide, and a
// missing principal, authorizer or audit store change nothing and return an
// error that wraps identity.ErrDenied. A denial and an authorizer that cannot
// decide write one denied entry to entries. Otherwise it works as Sweep.
func (s *Service) SweepScheduled(
	ctx context.Context, p identity.Principal, authz identity.Authorizer, entries audit.ServerStore,
) ([]string, error) {
	h := housekeeper{principal: p, authorizer: authz, audit: entries}
	schedule := Request{SourceIP: "", RequestID: ""}

	err := h.authorize(ctx, s.Now(), identity.ServerObject().String(), schedule)
	if err != nil {
		return nil, err
	}

	return s.Sweep(ctx, h.entry(schedule))
}
