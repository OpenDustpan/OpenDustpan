package notifystore

import (
	"fmt"
	"maps"
	"slices"
	"strconv"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

// CheckDisable refuses a forged target, actor or payload before the write.
// Defense in depth: the service constructs the notice too. A direct store
// caller cannot choose free text, recipients, time or scope.
func CheckDisable(id string, e audit.Entry, n notify.Notification) error {
	const maxNoticeID = 64
	if n.Validate() != nil || !n.Scope.IsServer() || !ident.Valid(n.ID, maxNoticeID) {
		return notify.ErrInvalid
	}
	if !validDisableEntry(e, id) {
		return notify.ErrInvalid
	}
	kind, actor := n.Attributes[principal.NoticeAttrActorKind], n.Attributes[principal.NoticeAttrActorID]
	if kind == principal.NoticeActorRestoreReplay {
		return principal.ErrBreakGlassActorRefused
	}
	want, err := principal.BreakGlassDisableNotice(id, kind, actor, e.At)
	if err != nil || !sameDisable(n, want) {
		return notify.ErrInvalid
	}
	return nil
}

func sameDisable(n, want notify.Notification) bool {
	return n.Type == want.Type && n.Object == want.Object && n.ObjectID == want.ObjectID &&
		plainDisable(n) && n.Severity == want.Severity &&
		n.Summary == want.Summary && n.DedupeKey == want.DedupeKey && n.At.Equal(want.At) &&
		maps.Equal(n.Attributes, want.Attributes) && slices.Equal(n.Recipients, want.Recipients)
}

// CheckActor binds the notice to the account that owns the audit subject
// in the write transaction. A missing row is valid only for bootstrap.
func CheckActor(e audit.Entry, n notify.Notification, p *principal.Principal) error {
	kind, actor := n.Attributes[principal.NoticeAttrActorKind], n.Attributes[principal.NoticeAttrActorID]
	if p == nil {
		if kind == principal.NoticeActorBootstrap && principal.IsBootstrapSubject(e.Subject) && e.TokenID == "" &&
			e.JobID == "" &&
			e.PrincipalKind == "" {
			return nil
		}
		return principal.ErrBreakGlassActorRefused
	}
	if p.Subject != e.Subject || p.ID != actor || string(p.Kind) != kind || !p.DisabledAt.IsZero() {
		return principal.ErrBreakGlassActorRefused
	}
	return nil
}

// ReplayDisable uses the journal time for deduplication. Never use the
// subject of a journal entry as the actor ID.
func ReplayDisable(r maintenance.Revocation, restore backup.RestoreID) (notify.Notification, error) {
	// Defense in depth: the swap can be called without a durable operation.
	// Refuse an absent or malformed ID even if the caller checked the claim.
	_, parseErr := backup.ParseRestoreID(string(restore))
	if parseErr != nil || r.ID <= 0 || r.Object != principal.Ref(r.Target) {
		return notify.Notification{}, principal.ErrBreakGlassNoticeFailed
	}
	const actor = principal.NoticeActorRestoreReplay
	n, err := principal.BreakGlassDisableNotice(r.Target, actor, actor, r.At)
	if err != nil {
		return notify.Notification{}, fmt.Errorf("%w: %w", principal.ErrBreakGlassNoticeFailed, err)
	}
	n.Attributes[principal.NoticeAttrRestoreID] = string(restore)
	n.Attributes[principal.NoticeAttrJournalID] = strconv.FormatInt(r.ID, 10)
	return n, nil
}

// CompleteDisable sets only facts read in the transaction. The caller owns
// the input map, so the two scope copies start from a private copy.
func CompleteDisable(e *audit.Entry, n notify.Notification, ns namespace.ID, count int64) notify.Notification {
	n.Attributes = maps.Clone(n.Attributes)
	n.Attributes[principal.NoticeAttrWorkingRemaining] = strconv.FormatInt(count, 10)
	if ns != "" {
		n.Attributes[principal.NoticeAttrNamespaceID] = ns.String()
	}
	add := func(key, value string) {
		e.Changes = append(e.Changes, audit.Change{Key: key, New: value, Old: nil, Layer: "", TakesEffect: ""})
	}
	add(principal.ChangeNoticeType, string(n.Type))
	add(principal.ChangeNoticeDedupeKey, n.DedupeKey)
	for _, key := range []string{principal.NoticeAttrWorkingRemaining, principal.NoticeAttrNamespaceID, principal.NoticeAttrRestoreID, principal.NoticeAttrJournalID} {
		if v, ok := n.Attributes[key]; ok {
			add(key, v)
		}
	}
	return n
}

func validDisableEntry(e audit.Entry, id string) bool {
	if e.Object != principal.Ref(id) || e.Action != string(identity.ActionServerManagePrincipals) || e.Subject == "" ||
		e.Outcome != audit.OutcomeSuccess || e.Kind != audit.KindChange || len(e.Changes) != 0 {
		return false
	}
	return true
}

func plainDisable(n notify.Notification) bool {
	return n.Subject == "" && n.Agent == "" && n.Sequence == 0 && len(n.Links) == 0
}
