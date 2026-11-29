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
// RunPasskeys runs the cases of PasskeyStore. Run holds the names of the
// cases of the other ports. Each of them skips until an adapter implements
// its port, so that the names are the contract that the first adapter meets.
package mfatest

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// Store is every persistence port the suite of Run exercises: the passkey
// port, the recovery code port and the pending sign-in port, the port that
// makes the persons of the cases, the session port that reads back the session
// of a complete, and the audit log. The new tables reference the principals,
// so a case creates each person first.
type Store interface {
	mfa.PasskeyStore
	mfa.RecoveryCodeStore
	mfa.PendingStore
	principal.RecordStore
	session.Store
	audit.Store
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
	cases := storeCases()
	names := make([]string, 0, len(cases))

	for _, c := range cases {
		names = append(names, c.name)
	}

	return names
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

	if newStore == nil {
		t.Fatal("mfatest.Run needs a store factory")
	}

	for _, c := range storeCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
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
