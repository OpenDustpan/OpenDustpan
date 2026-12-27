package profiletest_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/profile"
)

// TestNamesStayHiddenWithoutTheCheck refuses a routing change while the check of
// profile:read has a fault. The refusal stays, and it has no name.
func TestNamesStayHiddenWithoutTheCheck(t *testing.T) {
	t.Parallel()

	f, checks := newFaultyFixture(t)
	p := f.createDoc(t, "app", "schemaVersion: 1\nproviders:\n  hidden-login: { use: login/x }\n")
	checks.fail = read

	_, _, err := f.svc.SetTag(t.Context(), actor("writeonly"), f.target(profile.RefByID(p.ID)), "stable", 1)
	if _, ok := errors.AsType[*profile.RoutingError](err); !ok || strings.Contains(err.Error(), "hidden") {
		t.Errorf("error = %v, want a routing refusal with no name", err)
	}
}

// TestRollbackChecksReadsFirst rolls back to a revision with a refused read and a
// refused source. The answer is that of the read, for a caller with profile:read and
// for one without it, and only one audit entry is written.
func TestRollbackChecksReadsFirst(t *testing.T) {
	t.Parallel()

	for name, actions := range map[string][]identity.Action{
		"with profile:read": {read, write}, "without profile:read": {write},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newSourceFixture(t)
			f.grants["author"] = actions
			doc := strings.Replace(unitsOf(bothSources), "schemaVersion: 1\n",
				"schemaVersion: 1\nimports: [hidden-gone]\n", 1)
			old := f.storeRevision(t, doc)
			newest := f.storeRevision(t, "schemaVersion: 1\n")
			before := len(f.m.entries[f.ns])

			_, _, err := f.svc.Rollback(t.Context(), actor("author"),
				profile.Target{Namespace: f.ns, Ref: profile.RefByName("app")}, newest, old)

			_, source := errors.AsType[*profile.SourceError](err)
			if err == nil || source || errors.Is(err, profile.ErrInvalid) != (len(actions) > 1) {
				t.Errorf("rollback = %v, want the refusal of the read", err)
			}

			if n := len(f.m.entries[f.ns]) - before; n != 1 {
				t.Errorf("new audit entries = %d, want 1", n)
			}
		})
	}
}
