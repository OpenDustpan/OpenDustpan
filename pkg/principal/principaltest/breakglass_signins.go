package principaltest

import (
	"crypto/sha256"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// breakGlassSignInStore is every port that the suite of the break-glass
// sign-in read seeds or reads: the principals, the namespaces of a namespace
// account and the sessions that record a sign-in.
type breakGlassSignInStore interface {
	principal.Store
	principal.BreakGlassSignInReader
	namespace.Store
	session.Store
}

// signInNamespace holds the namespace account of the suite.
const signInNamespace = namespace.Name("sign-in-team")

// RunBreakGlassSignIns runs the conformance suite of
// principal.BreakGlassSignInReader against the stores that newStore returns.
// Each store must also keep namespaces and sessions: a store without them
// fails the suite.
func RunBreakGlassSignIns(t *testing.T, newStore func(t *testing.T) principal.Store) {
	t.Helper()

	cases := []struct {
		test func(t *testing.T, s breakGlassSignInStore)
		name string
	}{
		{name: "an account that never signed in has no key", test: testSignInNeverSignedIn},
		{name: "a sign-in of a break-glass account is its last sign-in", test: testSignInRecorded},
		{name: "an earlier sign-in does not move the last sign-in back", test: testSignInNeverMovesBack},
		{name: "a person that is not a break-glass account has no key", test: testSignInNotBreakGlass},
		{name: "a break-glass account of a namespace has no key", test: testSignInNamespaceAccount},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st, ok := newStore(t).(breakGlassSignInStore)
			if !ok {
				t.Fatal("the store does not read the break-glass sign-ins, or keeps no namespaces or sessions")
			}

			tc.test(t, st)
		})
	}
}

func testSignInNeverSignedIn(t *testing.T, s breakGlassSignInStore) {
	t.Helper()

	breakGlassPerson(t, s, "prn-glass-1", "glass-1")

	got := mustSignIns(t, s)
	if len(got) != 0 {
		t.Fatalf("sign-ins = %v, want none: the account never signed in", got)
	}
}

func testSignInRecorded(t *testing.T, s breakGlassSignInStore) {
	t.Helper()

	breakGlassPerson(t, s, "prn-glass-1", "glass-1")
	breakGlassPerson(t, s, "prn-glass-2", "glass-2")
	mustSignIn(t, s, "ses-1", "prn-glass-1", at(10))
	mustSignIn(t, s, "ses-2", "prn-glass-1", at(20))

	got := mustSignIns(t, s)
	if len(got) != 1 || !got["prn-glass-1"].Equal(at(20)) {
		t.Fatalf("sign-ins = %v, want only prn-glass-1 at %s", got, at(20))
	}
}

func testSignInNeverMovesBack(t *testing.T, s breakGlassSignInStore) {
	t.Helper()

	breakGlassPerson(t, s, "prn-glass-1", "glass-1")
	mustSignIn(t, s, "ses-1", "prn-glass-1", at(20))
	mustSignIn(t, s, "ses-2", "prn-glass-1", at(10))

	got := mustSignIns(t, s)
	if !got["prn-glass-1"].Equal(at(20)) {
		t.Fatalf("last sign-in = %s, want %s: an earlier sign-in moved it back", got["prn-glass-1"], at(20))
	}
}

func testSignInNotBreakGlass(t *testing.T, s breakGlassSignInStore) {
	t.Helper()

	mustCreatePrincipal(t, s, newPrincipal("prn-person", "alice", principal.KindPerson))
	mustSignIn(t, s, "ses-1", "prn-person", at(10))

	got := mustSignIns(t, s)
	if _, ok := got["prn-person"]; ok {
		t.Fatalf("sign-ins = %v, want no key for a person that is not a break-glass account", got)
	}
}

func testSignInNamespaceAccount(t *testing.T, s breakGlassSignInStore) {
	t.Helper()

	err := s.CreateNamespace(t.Context(), namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: at(0), Name: signInNamespace, PrimaryInstallation: "",
		Overrides: namespace.Overrides{Forced: false, Unlocked: false}, FailoverVersion: 1,
	})
	if err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	p := newPrincipal("prn-team-glass", "team-glass@example.com", principal.KindPerson)
	p.BreakGlass = true
	p.Namespace = signInNamespace

	fence := namespace.Fence{Namespace: signInNamespace, FailoverVersion: 1}
	if err := s.CreateNamespacePrincipal(t.Context(), p, fence, nsEntry(signInNamespace)); err != nil {
		t.Fatalf("create namespace principal: %v", err)
	}

	mustSignIn(t, s, "ses-1", "prn-team-glass", at(10))

	got := mustSignIns(t, s)
	if _, ok := got["prn-team-glass"]; ok {
		t.Fatalf("sign-ins = %v, want no key for an account of a namespace", got)
	}
}

// mustSignIns reads the sign-ins of the break-glass accounts.
func mustSignIns(t *testing.T, s breakGlassSignInStore) map[string]time.Time {
	t.Helper()

	got, err := s.LastBreakGlassSignIns(t.Context())
	if err != nil {
		t.Fatalf("read the break-glass sign-ins: %v", err)
	}

	return got
}

// mustSignIn stores the session id of the principal made at created: the
// store records the sign-in in the same write.
func mustSignIn(t *testing.T, s breakGlassSignInStore, id, principalID string, created time.Time) {
	t.Helper()

	ss := session.Session{
		CreatedAt: created, LastSeenAt: created, AuthTime: created.Add(-time.Minute), EndedAt: time.Time{},
		ID: id, PrincipalID: principalID, Provider: session.LocalProviderID, EndReason: "", SignInReason: "",
		SourceIP: "192.0.2.10", UserAgent: "principaltest", Generation: 0,
	}

	e := entry()
	e.At = created
	e.Action = "server:sign-in"
	e.Object = session.FullRef(principalID, id)

	digest := session.Digest(sha256.Sum256([]byte(id)))
	if _, err := s.CreateSession(t.Context(), ss, digest, e); err != nil {
		t.Fatalf("create session %q: %v", id, err)
	}
}
