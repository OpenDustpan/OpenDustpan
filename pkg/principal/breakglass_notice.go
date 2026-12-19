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
	"opendustpan.org/opendustpan/pkg/notify"
)

// Errors of a disable with a transactional notice.
var (
	ErrNotBreakGlass               = errors.New("the principal is not a break-glass account")
	ErrBreakGlassNeedsNotice       = errors.New("a break-glass account needs a disable notice")
	ErrBreakGlassActorRefused      = errors.New("the actor of the break-glass disable is not known")
	ErrBreakGlassNoticeFailed      = errors.New("the break-glass disable notice could not be stored")
	ErrBreakGlassNoticeUnavailable = errors.New("the store cannot write the break-glass disable notice")
)

// BreakGlassNoticeStore commits the disable, audit and scope notices together.
// A failed write or a duplicate key returns ErrBreakGlassNoticeFailed.
// The transaction checks the actor, target and last enabled account again.
type BreakGlassNoticeStore interface {
	DisableBreakGlassWithNotice(ctx context.Context, id string, e audit.Entry, n notify.Notification) error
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
		Type:     notify.BreakGlassDisabled,
		Scope:    notify.ServerScope(),
		Object:   Ref(id),
		ObjectID: id,
		Subject:  "",
		Agent:    "",
		Severity: notify.SeverityWarning,
		Summary:  fmt.Sprintf("Break-glass account %s was disabled by %s %s.", id, kind, actor),
		Attributes: map[string]string{
			NoticeAttrPrincipalID: id, NoticeAttrActorKind: kind, NoticeAttrActorID: actor,
			NoticeAttrDisabledAt: at.UTC().Format(time.RFC3339Nano),
		},
		Recipients: []notify.Recipient{{Admins: true, Principal: "", Group: ""}},
		DedupeKey: fmt.Sprintf(
			"%s/%s/%d",
			notify.BreakGlassDisabled,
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
	if !ValidID(id) || !validNoticeCaller(caller) {
		return ErrInvalid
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
// administrator token: the administrator flag, a subject, no kind, no stored
// token, no credential kind, no job and no temporary administrator. A
// personal token with Admin, a console session, a job token and a temporary
// administrator each fail one of these facts. It is the one definition of
// the bootstrap identity, so that two checks cannot disagree.
func IsBootstrapIdentity(p identity.Principal) bool {
	return p.Admin && p.Subject != "" && p.Kind == "" && p.TokenID == "" && p.Credential == "" && p.JobID == "" &&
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
