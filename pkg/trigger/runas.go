package trigger

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// ErrRunAs conceals whether the selected ID exists, its kind and its grants.
var ErrRunAs = fmt.Errorf("%w: the run-as service principal is unavailable", identity.ErrDenied)

// runAsRecords reads a service principal by stable ID.
type runAsRecords interface {
	GetPrincipal(ctx context.Context, id string) (principal.Principal, error)
}

// Binding carries the decision for one save. Only the manager makes one.
type Binding struct {
	row   Trigger
	check accesstoken.IssueCheck
}

// Check repeats the token decision and reads both identities under the write lock.
// Defense in depth: a successful preflight cannot authorize a different row or
// a principal that another transaction disabled or replaced.
func (b Binding) Check(ctx context.Context, r access.ReachReads, t Trigger) error {
	if b.row != t || b.check == nil || r == nil || b.check(ctx, r) != nil {
		return ErrRunAs
	}
	author, err := r.GetPrincipal(ctx, t.LastSaverID)
	if err != nil || author.ID != t.LastSaverID || author.Subject != t.LastSaver || !author.DisabledAt.IsZero() {
		return ErrRunAs
	}
	if _, err = serviceActor(ctx, r, t.Unit.Namespace, t.RunAsID); err != nil {
		return ErrRunAs
	}
	return nil
}

// serviceActor resolves only an enabled, stored service of this namespace.
// Built-in housekeeping identities cannot be selected by a configurer.
// It returns ErrRunAs for a principal that cannot run the trigger, and the
// error of the store when the record cannot be read. Each error denies.
func serviceActor(ctx context.Context, r runAsRecords, ns namespace.Name, id string) (identity.Principal, error) {
	var actor identity.Principal
	if _, err := identity.ParsePrincipalObject(id); err != nil || r == nil {
		return actor, ErrRunAs
	}
	p, err := r.GetPrincipal(ctx, id)
	if errors.Is(err, principal.ErrNotFound) {
		return actor, ErrRunAs
	}
	if err != nil {
		// The record is unknown, not wrong: a caller can name the difference.
		return actor, fmt.Errorf("read the run-as principal: %w", err)
	}
	if !runsAs(&p, ns, id) {
		return actor, ErrRunAs
	}
	actor.Subject, actor.DisplayName = p.Subject, p.DisplayName
	actor.Kind, actor.Credential = identity.KindService, identity.CredentialServer
	return actor, nil
}

// runsAs reports whether p is the enabled service id of namespace ns.
func runsAs(p *principal.Principal, ns namespace.Name, id string) bool {
	return p.ID == id && p.Namespace == ns && ns != "" && p.Kind == principal.KindService &&
		p.Source != principal.SourceBuiltin && p.DisabledAt.IsZero() && p.Validate() == nil
}

// MayBind checks the action before any lookup of the target principal. The
// handler uses it before reading source and limit information.
func (m *Manager) MayBind(ctx context.Context, caller identity.Principal, id string) bool {
	return m.mayBindBy(ctx, m.authorizer.Authorize, caller, id)
}

// ShowsBinding gives the answer of MayBind for the service ID in an answer. It
// refuses nothing, so a "no" gets no record.
func (m *Manager) ShowsBinding(ctx context.Context, caller identity.Principal, id string) bool {
	return m.mayBindBy(ctx, m.probe, caller, id)
}

func (m *Manager) mayBindBy(ctx context.Context, may ask, caller identity.Principal, id string) bool {
	obj, err := identity.ParsePrincipalObject(id)

	return err == nil && checkCaller(caller) == nil &&
		may(ctx, caller, identity.ActionPrincipalManageTokens, obj) == nil
}

// CheckBinding checks a selection before a save can probe its source.
func (m *Manager) CheckBinding(ctx context.Context, caller identity.Principal, in *SaveInput) error {
	if in == nil {
		return ErrRunAs
	}
	if err := checkCaller(caller); err != nil {
		return err
	}
	if in.RunAsID == "" {
		return nil
	}
	if !in.Kind.allowsBinding() || !m.MayBind(ctx, caller, in.RunAsID) || m.tokens == nil {
		return ErrRunAs
	}
	if _, err := serviceActor(ctx, m.records, in.Namespace, in.RunAsID); err != nil {
		return ErrRunAs
	}
	if m.tokens.CheckReach(ctx, caller, in.RunAsID) != nil {
		return ErrRunAs
	}
	return nil
}

func (m *Manager) put(ctx context.Context, c *saveCall, t Trigger, f namespace.Fence, obj identity.Object) error {
	e := m.entry(c.caller, c.info, &t, obj, c.reason)
	if t.RunAsID == "" {
		return m.store.PutWithPool(ctx, t, f, e)
	}
	// Defense in depth: repeat the save actions after the limit and fence
	// reads. The transaction checks the actor and act-as grants again.
	ctx = access.WithoutRequestCache(ctx)
	if m.CheckBinding(ctx, c.caller, &c.in) != nil || m.savers.CheckSave(ctx, t) != nil {
		return ErrRunAs
	}
	binding := Binding{row: t, check: m.tokens.RuleIssueCheck(ctx, c.caller, t.RunAsID)}
	e.Changes = append(e.Changes, audit.Change{Key: "run-as-id", New: t.RunAsID, Old: nil, Layer: "", TakesEffect: ""})
	return m.store.PutBound(ctx, t, f, e, binding)
}

// Defense in depth: the HTTP response checks the action too. Other
// readers of the manager must not learn a protected service ID.
func (m *Manager) hideSelection(ctx context.Context, caller identity.Principal, row *Trigger) {
	if row.RunAsID != "" && !m.ShowsBinding(ctx, caller, row.RunAsID) {
		row.RunAsID = ""
	}
}
