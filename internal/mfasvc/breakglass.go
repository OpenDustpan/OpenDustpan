package mfasvc

import (
	"context"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

// PrincipalReader reads a principal record. The record store meets it.
type PrincipalReader interface {
	// GetPrincipal returns the principal id, or principal.ErrNotFound.
	GetPrincipal(ctx context.Context, id string) (principal.Principal, error)
}

// PrincipalRecords reads the principal records of the installation. The record
// store meets it.
type PrincipalRecords interface {
	PrincipalReader
	// ListPrincipals returns the principals that exist, ordered by subject: the
	// rows of q, with the subject as the key. The service reads the break-glass
	// accounts from it.
	ListPrincipals(
		ctx context.Context, q principal.Query, kind principal.Kind, source principal.Source,
	) ([]principal.Principal, int64, error)
}

// breakGlassWatch counts the failed assertions for the passkeys of
// break-glass accounts. It raises an alert and locks nothing.
type breakGlassWatch struct {
	principals PrincipalReader
	counter    authgate.NameLockCounter
}

// WatchBreakGlass makes the service count each failed assertion for the
// passkey of a break-glass account. At each authgate.BreakGlassAlertLimit
// failures the counter appends an alert to the site administrators, at most
// once for each account in each hour, in the transaction of the count. The
// count is an alert and never a lock: no sign-in reads it, so a failed
// assertion for a credential cannot lock out the owner. RunGlassFailures and
// CountGlassFailures write the count. Without a watch, the service counts nothing.
func (s *Service) WatchBreakGlass(principals PrincipalReader, counter authgate.NameLockCounter) {
	s.watch = &breakGlassWatch{principals: principals, counter: counter}
}

// breakGlassEvents returns the records of the count of one account: the entry
// of the alert, the entry of its end, and the alert to the administrators.
func (s *Service) breakGlassEvents(base audit.Entry, object string) *authgate.LockEvents {
	at := s.now()

	entry := func(action string) audit.Entry {
		e := s.entry(base, action, object, audit.KindSecurity, audit.OutcomeDenied)
		e.Reason = "failed passkey assertions for a break-glass account"

		return e
	}

	return &authgate.LockEvents{
		Locked: entry(authgate.ActionNameLocked),
		Ended:  entry(authgate.ActionNameLockEnded),
		Alert: notify.Notification{
			ID: ident.NewID(notify.IDPrefix), Type: notify.SignInLocked, Scope: notify.ServerScope(),
			Object: notify.NotificationsObject(notify.ServerScope()), ObjectID: "", Subject: history.ServerSubject,
			Agent: "", Severity: notify.SeverityWarning, Summary: "", Links: nil, Attributes: nil,
			Recipients: []notify.Recipient{{Principal: "", Group: "", Admins: true}},
			DedupeKey:  "", At: at, Sequence: 0,
		},
	}
}
