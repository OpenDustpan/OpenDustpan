package profiletest_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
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
		answer = "permission denied: the reads of revision 1 do not pass the checks of a save: " +
			"you need profile:read to see the cause"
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

			p, _, err := f.svc.Create(t.Context(), actor("admin"), f.ns, newProfileInput("app", plain, ""))
			if err != nil {
				t.Fatal(err)
			}

			target := f.target(profile.RefByID(p.ID))

			change := profile.Change{Base: 1, Document: []byte(plain + "description: new\n"), Reason: ""}
			if _, _, err = f.svc.Save(t.Context(), actor("admin"), target, change); err != nil {
				t.Fatal(err)
			}

			if tc.base != "" {
				if _, _, err = f.svc.Create(t.Context(), actor("admin"), f.ns,
					newProfileInput("hidden-base", tc.base, "")); err != nil {
					t.Fatal(err)
				}
			}

			f.m.profiles[p.ID].revisions[0].Document = []byte(tc.doc)

			for subject, want := range map[string]string{"writeonly": answer, "writer": tc.cause} {
				before := len(f.m.entries[f.ns])

				_, _, err = f.svc.Rollback(t.Context(), actor(subject), target, 2, 1)
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("rollback by %s = %v, want %q", subject, err, want)
				}

				if subject == "writeonly" && err != nil && err.Error() != answer {
					t.Errorf("rollback by %s = %v, want only %q", subject, err, answer)
				}

				entries := f.m.entries[f.ns]
				if len(entries) != before+1 || entries[len(entries)-1].Outcome != tc.outcome {
					t.Errorf("%s: %d new audit entries, want one with the outcome %s", subject, len(entries)-before, tc.outcome)
				}
			}
		})
	}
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

		p, _, err := f.svc.Create(t.Context(), actor("admin"), f.ns, newProfileInput(name, doc, ""))
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}

		return f.target(profile.RefByID(p.ID))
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
	if !errors.Is(err, identity.ErrDenied) || errors.Is(err, profile.ErrLimit) || strings.Contains(err.Error(), "level-") {
		t.Errorf("rollback with no profile:read = %v, want a denial with no name of the chain", err)
	}
}
