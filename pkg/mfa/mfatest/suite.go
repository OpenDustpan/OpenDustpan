// Package mfatest is the conformance suite of the mfa ports. A store adapter
// runs it:
//
//	func TestPasskeyConformance(t *testing.T) {
//		t.Parallel()
//		mfatest.RunPasskeys(t, func(t *testing.T) mfatest.PasskeyStore { return newMyStore(t) })
//	}
//
//	func TestMFAConformance(t *testing.T) {
//		t.Parallel()
//		mfatest.Run(t, func(t *testing.T) mfatest.Store { return newMyStore(t) })
//	}
//
// RunPasskeys runs the cases of PasskeyStore. Run holds the cases of the
// other ports: each of them skips until an adapter implements its port,
// except the cases of the person-only rule, which have a body. The names are
// the contract that the first adapter meets.
package mfatest

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// Store is every persistence port the suite of Run exercises.
type Store interface {
	mfa.PasskeyStore
	mfa.RecoveryCodeStore
	mfa.PendingStore
	audit.Store
	principal.RecordStore
	SessionReader
}

// SessionReader reads back the session that CompletePending makes. The
// adapter of the session store gives it.
type SessionReader interface {
	// GetSession returns the session with the ID id, or session.ErrNotFound.
	GetSession(ctx context.Context, id string) (session.Session, error)
}

// PasskeyStore is every persistence port the suite of RunPasskeys
// exercises: the passkey port, and the ports that make the persons, the
// local users and the installation kind of the cases and read the audit log.
type PasskeyStore interface {
	mfa.PasskeyStore
	audit.Store
	principal.RecordStore
	localuser.Store
	localuser.PasswordStore
	installation.KindStore
}

// Factory returns a fresh, empty store for one subtest.
type Factory func(t *testing.T) Store

// PasskeyFactory returns a fresh, empty store for one subtest of
// RunPasskeys.
type PasskeyFactory func(t *testing.T) PasskeyStore

// CaseNames returns the names of the cases of Run, in the order of the run.
func CaseNames() []string {
	return append(append([]string(nil), recoveryCaseNames()...), pendingCaseNames()...)
}

// PasskeyCaseNames returns the names of the cases of RunPasskeys, in the
// order of the run.
func PasskeyCaseNames() []string {
	cases := passkeyCases()
	names := make([]string, 0, len(cases))

	for _, c := range cases {
		names = append(names, c.name)
	}

	return names
}

// Run runs every case of the suite against the stores that newStore returns.
func Run(t *testing.T, newStore Factory) {
	t.Helper()

	for _, c := range append(append([]pendingCase{}, recoveryCases()...), pendingCases()...) {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			if newStore == nil {
				t.Fatal("mfatest.Run needs a store factory")
			}

			c.test(t, newStore(t))
		})
	}
}

// RunPasskeys runs every case of the PasskeyStore suite against the stores
// that newStore returns.
func RunPasskeys(t *testing.T, newStore PasskeyFactory) {
	t.Helper()

	if newStore == nil {
		t.Fatal("mfatest.RunPasskeys needs a store factory")
	}

	for _, c := range passkeyCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.test(t, newStore(t))
		})
	}
}
