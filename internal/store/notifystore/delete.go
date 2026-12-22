package notifystore

import (
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

// CheckDelete refuses a forged target, actor or payload before the delete of
// a break-glass account. ns is the namespace of the fence of the delete, or
// audit.ServerScope for an account of the installation. Defense in depth: the
// service constructs the notice too. A direct store caller cannot choose free
// text, recipients, time or scope.
func CheckDelete(id string, ns namespace.Name, e audit.Entry, n notify.Notification) error {
	const maxNoticeID = 64
	if n.Validate() != nil || !n.Scope.IsServer() || !ident.Valid(n.ID, maxNoticeID) {
		return notify.ErrInvalid
	}
	if !validDeleteEntry(e, id, ns) {
		return notify.ErrInvalid
	}
	kind, actor := n.Attributes[principal.NoticeAttrActorKind], n.Attributes[principal.NoticeAttrActorID]
	// A restore never replays a delete: maintenance mode refuses it.
	if kind == principal.NoticeActorRestoreReplay {
		return principal.ErrBreakGlassActorRefused
	}
	want, err := principal.BreakGlassDeleteNotice(id, kind, actor, e.At)
	if err != nil || !sameDisable(n, want) {
		return notify.ErrInvalid
	}
	return nil
}

// validDeleteEntry is true for the success entry of the delete of id in the
// scope ns. The installation route writes the action server:manage-principals.
// A namespace account can also come through the namespace route, with the
// action namespace:manage-principals.
func validDeleteEntry(e audit.Entry, id string, ns namespace.Name) bool {
	if e.Object != principal.Ref(id) || e.Subject == "" || e.Namespace != ns ||
		e.Outcome != audit.OutcomeSuccess || e.Kind != audit.KindChange || len(e.Changes) != 0 {
		return false
	}
	if identity.Action(e.Action) == identity.ActionServerManagePrincipals {
		return true
	}

	return identity.Action(e.Action) == identity.ActionNamespaceManagePrincipals && ns != audit.ServerScope
}
