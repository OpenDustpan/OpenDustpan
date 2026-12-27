package profiletest_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// TestRollbackHidesTheReads rolls back to a revision with a read that the
// checks refuse. A caller with no profile:read gets the same answer for each
// cause, so it cannot tell a profile that is gone from one that exists. A caller
// with profile:read gets the cause. The audit entry has the outcome of the cause
// for both.
func TestRollbackHidesTheReads(t *testing.T) {
	t.Parallel()

	const (
		plain  = "schemaVersion: 1\n"
		back   = "schemaVersion: 1\nimports: [app]\n"
		hidden = "schemaVersion: 1\nimports: [hidden-base]\n"
		answer = "the reads of revision 1 do not pass the checks of a save: " +
			"authorize profile:read: permission denied: profile:read on profile/acme/"
	)

	for name, tc := range map[string]struct {
		// base is the document of hidden-base, or "" when no such profile exists.
		base, doc, cause string
		outcome          audit.Outcome
	}{
		"gone":            {"", hidden, "no profile hidden-base exists", audit.OutcomeFailure},
		"exists":          {plain, hidden, "needs profile:open on hidden-base", audit.OutcomeDenied},
		"no revision":     {plain, "schemaVersion: 1\nimports: [hidden-base@7]\n", "has no revision 7", audit.OutcomeFailure},
		"no tag":          {plain, "schemaVersion: 1\nimports: [hidden-base@old]\n", "has no tag old", audit.OutcomeFailure},
		"imports it back": {back, hidden, "needs profile:open on hidden-base", audit.OutcomeDenied},
		"imports itself":  {plain, back, "app -> app", audit.OutcomeFailure},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			target := f.appWithOldText(t, tc.doc)

			if tc.base != "" {
				f.createDoc(t, "hidden-base", tc.base)
			}

			want := answer + string(target.Ref.ID)
			if got := f.refusedRollback(t, target, "writeonly", tc.outcome); got != want {
				t.Errorf("rollback with no profile:read = %q, want %q", got, want)
			}

			if got := f.refusedRollback(t, target, "writer", tc.outcome); !strings.Contains(got, tc.cause) {
				t.Errorf("rollback by a writer = %q, want %q", got, tc.cause)
			}
		})
	}
}

// createDoc creates the profile name with the document doc as the administrator.
func (f fixture) createDoc(t *testing.T, name, doc string) profile.Profile {
	t.Helper()

	p, _, err := f.svc.Create(t.Context(), actor("admin"), f.ns, newProfileInput(name, doc, ""))
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}

	return p
}

// stored returns the row of the profile id in the store.
func (f fixture) stored(t *testing.T, id profile.ID) *memProfile {
	t.Helper()

	p := f.m.profiles[id]
	if p == nil {
		t.Fatalf("no profile %s in the store", id)
	}

	return p
}

// appWithOldText creates the profile app with two revisions, and puts doc into
// revision 1, as a save of an earlier time stored it.
func (f fixture) appWithOldText(t *testing.T, doc string) profile.Target {
	t.Helper()

	p := f.createDoc(t, "app", "schemaVersion: 1\n")
	target := f.target(profile.RefByID(p.ID))

	change := profile.Change{Base: 1, Document: []byte("schemaVersion: 1\ndescription: new\n"), Reason: ""}
	if _, _, err := f.svc.Save(t.Context(), actor("admin"), target, change); err != nil {
		t.Fatalf("save app: %v", err)
	}

	f.stored(t, p.ID).revisions[0].Document = []byte(doc)

	return target
}

// refusedRollback rolls target back to revision 1 as subject. It checks that the
// refusal writes one audit entry with outcome, and answers the text of the error.
func (f fixture) refusedRollback(t *testing.T, target profile.Target, subject string, outcome audit.Outcome) string {
	t.Helper()

	before := len(f.m.entries[f.ns])

	_, _, err := f.svc.Rollback(t.Context(), actor(subject), target, 2, 1)
	if err == nil {
		t.Fatalf("rollback by %s passes, want a refusal", subject)
	}

	entries := f.m.entries[f.ns]
	if len(entries) != before+1 || entries[len(entries)-1].Outcome != outcome {
		t.Errorf("%s: %d new audit entries, want one with the outcome %s", subject, len(entries)-before, outcome)
	}

	return err.Error()
}

// TestRollbackHidesADeepImport rolls back to a revision whose chain of imports
// became too deep after the save. The newest revision imports the same profile,
// so no check of profile:open comes first. The cause names each profile of the
// chain, and a caller with no profile:read does not get it.
func TestRollbackHidesADeepImport(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	imports := func(level int) string {
		return fmt.Sprintf("schemaVersion: 1\nimports: [level-%d]\n", level)
	}
	create := func(name, doc string) profile.Target {
		t.Helper()

		return f.target(profile.RefByID(f.createDoc(t, name, doc).ID))
	}
	save := func(target profile.Target, doc string) {
		t.Helper()

		change := profile.Change{Base: 1, Document: []byte(doc), Reason: ""}
		if _, _, err := f.svc.Save(t.Context(), actor("admin"), target, change); err != nil {
			t.Fatalf("save: %v", err)
		}
	}

	const plain = "schemaVersion: 1\n"

	create("level-0", plain)

	last := create("level-1", plain)
	for level := 2; level <= profile.MaxOpenDepth; level++ {
		create(fmt.Sprintf("level-%d", level), imports(level-1))
	}

	app := create("app", imports(profile.MaxOpenDepth))
	save(app, imports(profile.MaxOpenDepth)+"description: new\n")
	save(last, imports(0))

	if _, _, err := f.svc.Rollback(t.Context(), actor("writer"), app, 2, 1); !errors.Is(err, profile.ErrLimit) {
		t.Errorf("rollback by a writer = %v, want ErrLimit", err)
	}

	_, _, err := f.svc.Rollback(t.Context(), actor("writeonly"), app, 2, 1)
	if !errors.Is(err, identity.ErrDenied) || errors.Is(err, profile.ErrLimit) ||
		strings.Contains(err.Error(), "level-") {
		t.Errorf("rollback with no profile:read = %v, want a denial with no name of the chain", err)
	}
}

// TestRollbackFaults rolls back to a revision that imports a profile that is
// gone, while a part of the server has a fault. The fault stays a fault: it is
// no refusal, and it does not carry the refusal as an error.
func TestRollbackFaults(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		breakIt func(f fixture, checks *faultyChecks)
		want    error
		entries int
	}{
		"the check of profile:read": {
			func(_ fixture, checks *faultyChecks) { checks.fail = read }, errCheck, 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f, checks := newFaultyFixture(t)
			target := f.appWithOldText(t, "schemaVersion: 1\nimports: [hidden-base]\n")
			before := len(f.m.entries[f.ns])
			tc.breakIt(f, checks)

			_, _, err := f.svc.Rollback(t.Context(), actor("writeonly"), target, 2, 1)
			if !errors.Is(err, tc.want) || errors.Is(err, profile.ErrInvalid) || errors.Is(err, identity.ErrDenied) {
				t.Errorf("rollback = %v, want only the fault %v", err, tc.want)
			}

			if got := len(f.m.entries[f.ns]) - before; got != tc.entries {
				t.Errorf("%d new audit entries, want %d", got, tc.entries)
			}
		})
	}
}

// TestRollbackRefusalHidesTheFaultOfItsEntry rolls back to a revision that imports a
// profile that is gone, as a caller with no profile:read, while the audit store is
// down. The answer is the same denial as with a working store.
func TestRollbackRefusalHidesTheFaultOfItsEntry(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	target := f.appWithOldText(t, "schemaVersion: 1\nimports: [hidden-base]\n")

	_, _, want := f.svc.Rollback(t.Context(), actor("writeonly"), target, 2, 1)
	if !errors.Is(want, identity.ErrDenied) {
		t.Fatalf("rollback = %v, want a denial", want)
	}

	f.m.failAppend = true

	_, _, got := f.svc.Rollback(t.Context(), actor("writeonly"), target, 2, 1)
	if got == nil || got.Error() != want.Error() || errors.Is(got, errAppend) {
		t.Errorf("rollback = %v, want only %v", got, want)
	}
}

// TestSaveRefusalHidesTheFaultOfItsEntry proves that a create and a save with a read
// that the checks refuse answer the refusal when the audit entry cannot be written.
// The write of the entry has a fault, or the read of the namespace before it.
func TestSaveRefusalHidesTheFaultOfItsEntry(t *testing.T) {
	t.Parallel()

	const hidden = "schemaVersion: 1\nimports: [hidden-base]\n"

	for name, tc := range map[string]struct {
		breakIt func(m *mem)
		fault   error
	}{
		"the entry":     {func(m *mem) { m.failAppend = true }, errAppend},
		"the namespace": {func(m *mem) { delete(m.namespaces, "acme") }, namespace.ErrNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			p := f.create(t)
			tc.breakIt(f.m)

			_, _, createErr := f.svc.Create(t.Context(), actor("admin"), f.ns, newProfileInput("app", hidden, ""))
			_, _, saveErr := f.svc.Save(t.Context(), actor("admin"), f.target(profile.RefByID(p.ID)),
				profile.Change{Base: 1, Document: []byte(hidden), Reason: ""})

			for call, err := range map[string]error{"create": createErr, "save": saveErr} {
				if !errors.Is(err, profile.ErrInvalid) || errors.Is(err, tc.fault) {
					t.Errorf("%s = %v, want the refusal with no fault %v", call, err, tc.fault)
				}
			}
		})
	}
}

// brokenRevisions is a store whose read of a revision of the profile id has a
// fault.
type brokenRevisions struct {
	*mem

	id profile.ID
}

func (b *brokenRevisions) Revision(
	ctx context.Context, ns namespace.Name, id profile.ID, at profile.At,
) (profile.Revision, error) {
	if id == b.id {
		return profile.Revision{}, errCheck
	}

	return b.mem.Revision(ctx, ns, id, at)
}

// TestSaveNeedsTheWholeWalk saves an import of a profile whose own import the
// store cannot read. The walk is not complete, so the save fails.
func TestSaveNeedsTheWholeWalk(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	deep := f.createDoc(t, "deep", "schemaVersion: 1\n")
	f.createDoc(t, "base", "schemaVersion: 1\nimports: [deep]\n")

	broken, _ := newServiceOf(t, &brokenRevisions{mem: f.m, id: deep.ID}, f.m)

	_, _, err := broken.Create(t.Context(), actor("admin"), f.ns,
		newProfileInput("app", "schemaVersion: 1\nimports: [base]\n", ""))
	if !errors.Is(err, errCheck) {
		t.Errorf("create = %v, want the fault of the store", err)
	}
}

// TestSaveReadsAPurgedProfile saves an import of a profile whose own import
// lost its revisions, as a purge between two reads of the walk does. The walk
// goes on, as for a deleted profile.
func TestSaveReadsAPurgedProfile(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	deep := f.createDoc(t, "hidden-deep", "schemaVersion: 1\n")
	f.createDoc(t, "base", "schemaVersion: 1\nimports: [hidden-deep]\n")

	f.stored(t, deep.ID).revisions = nil

	_, _, err := f.svc.Create(t.Context(), actor("admin"), f.ns,
		newProfileInput("app", "schemaVersion: 1\nimports: [base]\n", ""))
	if err != nil {
		t.Errorf("create = %v, want no error", err)
	}
}

// errCheck is the fault of faultyChecks.
var errCheck = errors.New("the check cannot answer")

// faultyChecks is an authorizer whose check of the action fail has a fault.
type faultyChecks struct {
	grants

	fail identity.Action
}

func (c *faultyChecks) Authorize(
	ctx context.Context, p identity.Principal, a identity.Action, o identity.Object,
) error {
	if a == c.fail {
		return errCheck
	}

	return c.grants.Authorize(ctx, p, a, o)
}

// newFaultyFixture is newFixture with an authorizer that a test can break.
func newFaultyFixture(t *testing.T) (fixture, *faultyChecks) {
	t.Helper()

	f := newFixture(t)
	svc, checks := newServiceOf(t, f.m, f.m)
	f.svc = svc

	return f, checks
}

// newServiceOf returns a service on store, with the other ports of m and an
// authorizer that a test can break.
func newServiceOf(t *testing.T, store profile.Store, m *mem) (*profile.Service, *faultyChecks) {
	t.Helper()

	checks := &faultyChecks{grants: grants{"admin": {read, write, open, manage}, "writeonly": {write}}, fail: ""}

	svc, err := profile.NewService(profile.Config{
		Store: store, Namespaces: memNamespaces{m: m}, Sealer: scopedSealer{}, Audit: memAudit{m: m},
		Authorizer: checks, Sessions: memSessions{m: m}, Evaluator: stubEvaluator{}, Notifier: nil, Now: nil,
		Retention: 0, Logger: nil,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	return svc, checks
}
