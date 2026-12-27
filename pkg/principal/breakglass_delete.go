package principal

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// DeleteBreakGlass deletes the break-glass account id with its notice. It has
// the checks of DisableBreakGlass. It calls DeleteBreakGlassWithNotice for an
// account of the installation, and DeleteNamespaceBreakGlassWithNotice with
// the fence of the namespace for an account of a namespace.
func (s *Service) DeleteBreakGlass(ctx context.Context, e audit.Entry, caller identity.Principal, id string) error {
	if err := identity.RefuseJobChange(e.JobID, &caller); err != nil {
		return err
	}

	if err := checkBreakGlassDelete(e, caller, id); err != nil {
		return err
	}
	st, ok := s.store.(BreakGlassNoticeStore)
	if !ok {
		return ErrBreakGlassNoticeUnavailable
	}
	p, err := s.loadGuardedPrincipal(ctx, caller, id, "delete break-glass account")
	if err != nil {
		return err
	}
	return s.removeBreakGlass(ctx, st, &breakGlassDelete{e: e, caller: caller, id: id}, p)
}

// DeleteNamespaceBreakGlass deletes the break-glass account id of the
// namespace ns with its notice. It returns ErrNotFound for an account of
// another namespace and stores nothing. It has the input checks, the actor
// rules and the break-glass object check of DeleteBreakGlass. The namespace
// route authorizes the caller on ns, so it checks the guard of the caller as
// the delete of a namespace principal does, with no installation reach check.
func (s *Service) DeleteNamespaceBreakGlass(
	ctx context.Context, e audit.Entry, caller identity.Principal, ns namespace.Name, id string,
) error {
	if err := identity.RefuseJobChange(e.JobID, &caller); err != nil {
		return err
	}

	if err := checkBreakGlassDelete(e, caller, id); err != nil {
		return err
	}
	st, ok := s.store.(BreakGlassNoticeStore)
	if !ok {
		return ErrBreakGlassNoticeUnavailable
	}
	if err := s.checkInNamespace(ctx, ns, id); err != nil {
		return err
	}
	if err := s.checkPrincipal(ctx, caller, id); err != nil {
		return fmt.Errorf("delete break-glass account %q: %w", id, err)
	}
	p, err := s.store.GetPrincipal(ctx, id)
	if err != nil {
		return fmt.Errorf("delete break-glass account %q: %w", id, err)
	}
	// Defense in depth: checkInNamespace reads the account in ns, and the
	// store checks the fence of ns in the transaction of the delete. This
	// check stays so that a record of another namespace that a later read
	// returns is refused here too. It does not rely on those layers.
	if p.Namespace != ns {
		return ErrNotFound
	}
	return s.removeBreakGlass(ctx, st, &breakGlassDelete{e: e, caller: caller, id: id}, p)
}

// checkBreakGlassDelete checks the input of a break-glass delete: the ID, the
// caller and the entry of the caller.
func checkBreakGlassDelete(e audit.Entry, caller identity.Principal, id string) error {
	if !ValidID(id) || !validNoticeCaller(caller) {
		return ErrInvalid
	}
	return checkDisableCaller(e, caller)
}

// breakGlassDelete is one delete of a break-glass account: the entry of the
// caller, the caller and the ID of the account.
type breakGlassDelete struct {
	caller identity.Principal
	e      audit.Entry
	id     string
}

// removeBreakGlass checks that p is the break-glass account of d, builds the
// notice and calls the port with the fence of the namespace of p, if any.
func (s *Service) removeBreakGlass(
	ctx context.Context,
	st BreakGlassNoticeStore,
	d *breakGlassDelete,
	p Principal,
) error {
	id := d.id
	if p.ID != id || !p.BreakGlass || p.Kind != KindPerson {
		return ErrNotBreakGlass
	}
	if err := refuseNamespaceServiceSubject(p.Subject); err != nil {
		return err
	}
	if err := refuseBuiltinPrincipal(p); err != nil {
		return err
	}
	actor, err := s.disableActor(ctx, d.caller)
	if err != nil {
		return err
	}
	at := s.Now()
	n, err := BreakGlassDeleteNotice(id, actor.kind, actor.id, at)
	if err != nil {
		return err
	}
	if p.Namespace == "" {
		return st.DeleteBreakGlassWithNotice(ctx, id, change(d.e, at, Ref(id)), n)
	}
	fence, err := s.fenceOf(ctx, p.Namespace)
	if err != nil {
		return err
	}
	return st.DeleteNamespaceBreakGlassWithNotice(ctx, id, fence, namespaceChange(d.e, at, p.Namespace, Ref(id)), n)
}
