package principal

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// Errors of a disable or a delete with a transactional notice.
var (
	// ErrNotBreakGlass reports a notice write for a principal that is not a
	// break-glass account.
	ErrNotBreakGlass = errors.New("the principal is not a break-glass account")
	// ErrBreakGlassNeedsNotice reports a plain disable or delete of a
	// break-glass account. Only DisableBreakGlassWithNotice,
	// DeleteBreakGlassWithNotice and DeleteNamespaceBreakGlassWithNotice
	// disable or delete one.
	ErrBreakGlassNeedsNotice = errors.New("a break-glass account is disabled or deleted only with its notice")
	// ErrBreakGlassActorRefused reports an actor that the notice cannot name.
	ErrBreakGlassActorRefused = errors.New("the actor of the break-glass change is not known")
	// ErrBreakGlassNoticeFailed reports a notice that the store could not append.
	ErrBreakGlassNoticeFailed = errors.New("the break-glass notice could not be stored")
	// ErrBreakGlassNoticeUnavailable reports a store that cannot write the
	// disable or the delete and its notice in one transaction.
	ErrBreakGlassNoticeUnavailable = errors.New("the store cannot write the break-glass notice")
)

// BreakGlassNoticeStore commits the disable or the delete of a break-glass
// account, its audit entry and its scope notices together. A failed write or
// a duplicate key returns ErrBreakGlassNoticeFailed. The transaction checks
// the actor, the target and the last enabled account again.
type BreakGlassNoticeStore interface {
	DisableBreakGlassWithNotice(ctx context.Context, id string, e audit.Entry, n notify.Notification) error
	// DeleteBreakGlassWithNotice deletes the break-glass account id of the
	// installation, writes the audit entry e and appends the notice n, in one
	// transaction. It returns the errors of DisableBreakGlassWithNotice. It
	// returns maintenance.ErrInMaintenance in maintenance mode, and ErrInvalid
	// for an account of a namespace. Each error changes nothing.
	DeleteBreakGlassWithNotice(ctx context.Context, id string, e audit.Entry, n notify.Notification) error
	// DeleteNamespaceBreakGlassWithNotice deletes the break-glass account id
	// of the namespace of fence, writes the audit entry e and appends the
	// notice n, in one transaction. It checks fence in that transaction. It
	// returns the errors of DeleteBreakGlassWithNotice, ErrInvalid when fence
	// does not name the namespace of the account, and namespace.ErrFenced on
	// a stale fence. Each error changes nothing.
	DeleteNamespaceBreakGlassWithNotice(
		ctx context.Context, id string, fence namespace.Fence, e audit.Entry, n notify.Notification,
	) error
}

// WritesBreakGlassNotice reports support for the atomic disable.
func (s *Service) WritesBreakGlassNotice() bool {
	_, ok := s.store.(BreakGlassNoticeStore)
	return ok
}

// Fixed actors and keys of the disable notice and audit entry.
const (
	NoticeActorBootstrap       = "bootstrap-token"
	NoticeActorRestoreReplay   = "restore-replay"
	NoticeAttrPrincipalID      = "principal.id"
	NoticeAttrActorKind        = "actor.kind"
	NoticeAttrActorID          = "actor.id"
	NoticeAttrDisabledAt       = "disabled.at"
	NoticeAttrDeletedAt        = "deleted.at"
	NoticeAttrNamespaceID      = "namespace.id"
	NoticeAttrWorkingRemaining = "working.remaining"
	NoticeAttrRestoreID        = "restore.id"
	NoticeAttrJournalID        = "journal.id"
	ChangeNoticeType           = "notice.type"
	ChangeNoticeDedupeKey      = "notice.dedupe-key"
)

// BreakGlassDisableNotice builds the server notice. The store supplies the
// count and the namespace ID from the write transaction.
func BreakGlassDisableNotice(id, kind, actor string, at time.Time) (notify.Notification, error) {
	return breakGlassNotice(notify.BreakGlassDisabled, id, kind, actor, at)
}

// BreakGlassDeleteNotice builds the server notice of a delete. It has the
// shape of BreakGlassDisableNotice, with the type break-glass.deleted and the
// attribute deleted.at.
func BreakGlassDeleteNotice(id, kind, actor string, at time.Time) (notify.Notification, error) {
	return breakGlassNotice(notify.BreakGlassDeleted, id, kind, actor, at)
}

// breakGlassNotice builds the server notice of type t. The type is fixed by
// the two callers: it selects the verb of the summary and the time attribute.
func breakGlassNotice(t notify.Type, id, kind, actor string, at time.Time) (notify.Notification, error) {
	verb, atKey := "disabled", NoticeAttrDisabledAt
	if t == notify.BreakGlassDeleted {
		verb, atKey = "deleted", NoticeAttrDeletedAt
	} else if t != notify.BreakGlassDisabled {
		return notify.Notification{}, ErrInvalid
	}
	if !ValidID(id) || at.IsZero() {
		return notify.Notification{}, ErrInvalid
	}
	switch kind {
	case NoticeActorBootstrap, NoticeActorRestoreReplay:
		if actor != kind {
			return notify.Notification{}, ErrBreakGlassActorRefused
		}
	default:
		if _, err := ParseKind(kind); err != nil || !ValidID(actor) {
			return notify.Notification{}, ErrBreakGlassActorRefused
		}
	}
	return notify.Notification{
		ID:       ident.NewID(notify.IDPrefix),
		Type:     t,
		Scope:    notify.ServerScope(),
		Object:   Ref(id),
		ObjectID: id,
		Subject:  "",
		Agent:    "",
		Severity: notify.SeverityWarning,
		Summary:  fmt.Sprintf("Break-glass account %s was %s by %s %s.", id, verb, kind, actor),
		Attributes: map[string]string{
			NoticeAttrPrincipalID: id, NoticeAttrActorKind: kind, NoticeAttrActorID: actor,
			atKey: at.UTC().Format(time.RFC3339Nano),
		},
		Recipients: []notify.Recipient{{Admins: true, Principal: "", Group: ""}},
		DedupeKey: fmt.Sprintf(
			"%s/%s/%d",
			t,
			id,
			at.UnixMilli(),
		),
		At:       at,
		Sequence: 0,
		Links:    nil,
	}, nil
}

// DisableBreakGlass checks the target before the store checks it again under
// the audit lock. There is no separate outbox write to retry after commit.
func (s *Service) DisableBreakGlass(ctx context.Context, e audit.Entry, caller identity.Principal, id string) error {
	if err := checkDisableRequest(e, caller, id); err != nil {
		return err
	}
	st, ok := s.store.(BreakGlassNoticeStore)
	if !ok {
		return ErrBreakGlassNoticeUnavailable
	}
	if err := checkDisableCaller(e, caller); err != nil {
		return err
	}
	p, err := s.loadGuardedPrincipal(ctx, caller, id, "disable break-glass account")
	if err != nil {
		return err
	}
	if p.ID != id || !p.BreakGlass || p.Kind != KindPerson {
		return ErrNotBreakGlass
	}
	if subjectErr := refuseNamespaceServiceSubject(p.Subject); subjectErr != nil {
		return subjectErr
	}
	actor, err := s.disableActor(ctx, caller)
	if err != nil {
		return err
	}
	e = change(e, s.Now(), Ref(id))
	n, err := BreakGlassDisableNotice(id, actor.kind, actor.id, e.At)
	if err != nil {
		return err
	}
	return st.DisableBreakGlassWithNotice(ctx, id, e, n)
}

// checkDisableRequest refuses a job, an ID that is not valid and a caller that a
// notice cannot name.
func checkDisableRequest(e audit.Entry, caller identity.Principal, id string) error {
	if err := identity.RefuseJobChange(e.JobID, &caller); err != nil {
		return fmt.Errorf("%w: %w", ErrBreakGlassActorRefused, err)
	}
	if !ValidID(id) || !validNoticeCaller(caller) {
		return ErrInvalid
	}
	return nil
}

func validNoticeCaller(p identity.Principal) bool {
	if p.Subject == "" || len(p.Subject) > 256 || !utf8.ValidString(p.Subject) ||
		strings.IndexFunc(p.Subject, ident.IsControlRune) >= 0 {
		return false
	}
	_, err := ParseKind(string(p.Kind))
	return p.Kind == "" || err == nil
}

type noticeActor struct{ kind, id string }

func (s *Service) disableActor(ctx context.Context, p identity.Principal) (noticeActor, error) {
	a, err := s.store.GetPrincipalBySubject(ctx, p.Subject)
	if errors.Is(err, ErrNotFound) {
		if p.Kind == "" {
			return noticeActor{kind: NoticeActorBootstrap, id: NoticeActorBootstrap}, nil
		}
		return noticeActor{}, ErrBreakGlassActorRefused
	}
	if err != nil {
		return noticeActor{}, fmt.Errorf("%w: %w", ErrBreakGlassActorRefused, err)
	}
	if p.Kind == "" || a.Subject != p.Subject || string(a.Kind) != string(p.Kind) || !a.DisabledAt.IsZero() {
		return noticeActor{}, ErrBreakGlassActorRefused
	}
	return noticeActor{kind: string(a.Kind), id: a.ID}, nil
}

// IsBootstrapIdentity reports whether p is the static bootstrap
// administrator. It relies on the mark of the static token first
// (identity.Principal.IsBootstrap): an administrator of another authenticator
// that leaves the kind and the credential empty does not have it. It is the
// one definition of the bootstrap identity, so that two checks cannot
// disagree.
//
// Defense in depth: the other conditions stay. The mark shows only where the
// principal came from. They refuse a copy that got a stored token, a job, a
// session or a temporary administrator after the static token made it, and
// they do not rely on the mark.
//
// The conditions on Kind and Credential hold the present shape of the
// bootstrap principal. A change that makes the static token set a kind or a
// credential must change these two conditions, and the checks of an empty kind
// in checkDisableCaller and disableActor. The mark does not change.
func IsBootstrapIdentity(p identity.Principal) bool {
	return p.IsBootstrap() &&
		p.Admin && p.Subject != "" && p.Kind == "" && p.TokenID == "" && p.Credential == "" && p.JobID == "" &&
		!p.TemporaryAdministrator && p.TemporaryExpiresAt.IsZero() && p.TokenExpiresAt.IsZero()
}

// DisableTarget checks the grants before the handler reads the target.
// The service repeats the check at the write, independently of dispatch.
func (s *Service) DisableTarget(ctx context.Context, caller identity.Principal, id string) (Principal, error) {
	if !ValidID(id) {
		return Principal{}, ErrInvalid
	}
	if err := s.checkPrincipal(ctx, caller, id); err != nil {
		return Principal{}, err
	}
	p, err := s.GetPrincipal(ctx, id)
	if err != nil {
		return Principal{}, err
	}
	if p.ID != id {
		return Principal{}, ErrInvalid
	}
	return p, nil
}

func checkDisableCaller(e audit.Entry, caller identity.Principal) error {
	if e.Subject != caller.Subject || e.TokenID != caller.TokenID {
		return ErrBreakGlassActorRefused
	}
	// Defense in depth: require the full bootstrap identity even when the
	// authenticator marked the caller as an administrator.
	if caller.Kind == "" && !IsBootstrapIdentity(caller) {
		return ErrBreakGlassActorRefused
	}
	return nil
}
