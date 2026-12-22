package mfasvc

import (
	"context"
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

// factorCounter adds the attempts of a person to the count of wrong factors.
// The sign-in and the enrollment code share the count, so that a person gets
// one limit for all of them.
type factorCounter struct {
	locks FactorLocks
	now   func() time.Time
}

// add counts one attempt of the person before the check of the factor. It
// returns authgate.ErrNameLocked when the factors of the person are locked.
func (c factorCounter) add(ctx context.Context, base audit.Entry, person string) error {
	_, err := c.locks.AddNameFailure(ctx, authgate.NameFailure{
		Events: c.events(base, person), Scope: authgate.ScopeFactor, Name: person, Sub: "",
		Rule: authgate.FactorRule(),
	})

	return err
}

// events returns the records of a lock: the entries, and the alert to the
// administrators and to the person. The person needs it, because each attempt
// comes after a correct password or from a session. The server cannot deliver a notification to
// one person yet, so the administrators get it.
func (c factorCounter) events(base audit.Entry, person string) *authgate.LockEvents {
	const cause = "too many wrong factors"

	entry := func(action string, outcome audit.Outcome) audit.Entry {
		e := base
		e.At, e.Namespace, e.Kind, e.Outcome = c.now(), audit.ServerScope, audit.KindSecurity, outcome
		e.Action, e.Object = action, principal.Ref(person)
		e.Changes = []audit.Change{{Key: causeKey, Old: nil, New: cause, Layer: "", TakesEffect: ""}}

		return e
	}

	return &authgate.LockEvents{
		Locked: entry(authgate.ActionNameLocked, audit.OutcomeDenied),
		Ended:  entry(authgate.ActionNameLockEnded, audit.OutcomeSuccess),
		Alert: notify.Notification{
			ID: ident.NewID(notify.IDPrefix), Type: notify.SignInLocked, Scope: notify.ServerScope(),
			Object: notify.NotificationsObject(notify.ServerScope()), ObjectID: "", Subject: history.ServerSubject,
			Agent: "", Severity: notify.SeverityWarning, Summary: "", Links: nil, Attributes: nil,
			Recipients: []notify.Recipient{
				{Principal: person, Group: "", Admins: false}, {Principal: "", Group: "", Admins: true},
			},
			DedupeKey: "", At: c.now(), Sequence: 0,
		},
	}
}
