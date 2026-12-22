package profiletest_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/profile"
)

// importDoc is a document that imports each name of imports.
func importDoc(imports ...string) string {
	if len(imports) == 0 {
		return "schemaVersion: 1\nvalues:\n  x: 1\n"
	}

	return "schemaVersion: 1\nimports: [" + strings.Join(imports, ", ") + "]\nvalues:\n  x: 1\n"
}

// saveAs saves doc on top of the newest revision of name as subject.
func saveAs(t *testing.T, fx openFixture, subject, name, doc string) (profile.Revision, error) {
	t.Helper()

	p, err := fx.m.Get(t.Context(), fx.ns, profile.RefByName(profile.Name(name)))
	if err != nil {
		t.Fatalf("get %q: %v", name, err)
	}

	_, r, err := fx.svc.Save(t.Context(), openActor(subject), profile.Target{
		Namespace: fx.ns, Ref: profile.RefByName(profile.Name(name)),
	}, profile.Change{Base: p.Latest, Document: []byte(doc), Reason: ""})

	return r, err
}

// lastEntry answers the newest audit entry of the namespace of fx.
func lastEntry(t *testing.T, fx openFixture) audit.Entry {
	t.Helper()

	fx.m.mu.Lock()
	defer fx.m.mu.Unlock()

	es := fx.m.entries[fx.ns]
	if len(es) == 0 {
		t.Fatal("no audit entry")
	}

	return es[len(es)-1]
}

// TestSaveReadChecks is the hostile table of the checks of the reads of a
// document at the save, on the service layer: each refusal fails the save,
// stores nothing and writes an audit entry with its outcome.
func TestSaveReadChecks(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		setup   func(t *testing.T, fx openFixture)
		subject string
		target  string
		doc     string
		want    error
		outcome audit.Outcome
		names   []string
	}{
		{
			name:    "a direct cycle",
			subject: "",
			setup:   func(t *testing.T, fx openFixture) { t.Helper(); chain(t, fx, "a", "b") },
			target:  "b", doc: importDoc("a"), want: profile.ErrImportCycle, outcome: audit.OutcomeFailure,
			names: []string{"b -> a -> b"},
		},
		{
			name:    "an indirect cycle",
			subject: "",
			setup:   func(t *testing.T, fx openFixture) { t.Helper(); chain(t, fx, "a", "b", "d") },
			target:  "d", doc: importDoc("a"), want: profile.ErrImportCycle, outcome: audit.OutcomeFailure,
			names: []string{"d -> a -> b -> d"},
		},
		{
			name:    "a cycle through profiles[...]",
			subject: "",
			setup:   func(t *testing.T, fx openFixture) { t.Helper(); chain(t, fx, "a", "b") },
			target:  "b", doc: "schemaVersion: 1\nvalues:\n  x: '${ profiles[\"a\"].values.x }'\n",
			want: profile.ErrImportCycle, outcome: audit.OutcomeFailure, names: []string{"b -> a -> b"},
		},
		{
			name:    "a cycle through a pinned revision",
			subject: "",
			setup:   func(t *testing.T, fx openFixture) { t.Helper(); chain(t, fx, "a", "b") },
			target:  "b", doc: importDoc("a@1"), want: profile.ErrImportCycle, outcome: audit.OutcomeFailure,
			names: []string{"b -> a -> b"},
		},
		{
			name:    "an import of itself",
			subject: "",
			setup:   func(t *testing.T, fx openFixture) { t.Helper(); chain(t, fx, "a") },
			target:  "a", doc: importDoc("a"), want: profile.ErrImportCycle, outcome: audit.OutcomeFailure,
			names: []string{"a -> a"},
		},
		{
			name:    "depth 17",
			subject: "",
			setup:   deepSetup(17), target: "top", doc: importDoc("deep-1"), want: profile.ErrLimit,
			outcome: audit.OutcomeFailure, names: []string{"16 levels", "top -> deep-1 -> deep-2", "deep-17"},
		},
		{
			name:    "an unknown profile",
			subject: "",
			setup:   func(t *testing.T, fx openFixture) { t.Helper(); chain(t, fx, "a") },
			target:  "a", doc: importDoc("missing"), want: profile.ErrInvalid, outcome: audit.OutcomeFailure,
			names: []string{"missing"},
		},
		{
			name:    "an unknown profile in profiles[...]",
			subject: "",
			setup:   func(t *testing.T, fx openFixture) { t.Helper(); chain(t, fx, "a") },
			target:  "a", doc: "schemaVersion: 1\nvalues:\n  x: '${ profiles[\"missing\"].values.x }'\n",
			want: profile.ErrInvalid, outcome: audit.OutcomeFailure, names: []string{"missing"},
		},
		{
			name:    "an unknown tag",
			subject: "",
			setup:   func(t *testing.T, fx openFixture) { t.Helper(); chain(t, fx, "a", "b") },
			target:  "b", doc: importDoc("c@stable"), want: profile.ErrInvalid, outcome: audit.OutcomeFailure,
			names: []string{"stable"},
		},
		{
			name:    "an unknown revision number",
			subject: "",
			setup:   func(t *testing.T, fx openFixture) { t.Helper(); chain(t, fx, "a", "b") },
			target:  "b", doc: importDoc("c@9"), want: profile.ErrInvalid, outcome: audit.OutcomeFailure,
			names: []string{"revision 9"},
		},
		{
			name: "an import without profile:open",
			setup: func(t *testing.T, fx openFixture) {
				t.Helper()
				chain(t, fx, "a", "b")
				fx.grants["writer"] = []identity.Action{read, write}
			},
			subject: "writer", target: "b", doc: importDoc("c"), want: identity.ErrDenied,
			outcome: audit.OutcomeDenied, names: []string{"profile:open", "c"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runReadCheck(t, readCheck{
				setup: tc.setup, subject: tc.subject, target: tc.target, doc: tc.doc, want: tc.want,
				outcome: tc.outcome, names: tc.names,
			})
		})
	}
}

// readCheck is one row of TestSaveReadChecks.
type readCheck struct {
	setup   func(t *testing.T, fx openFixture)
	subject string
	target  string
	doc     string
	want    error
	outcome audit.Outcome
	names   []string
}

// runReadCheck saves the row tc and checks the refusal, that the save
// stored nothing, and the audit entry of the refusal.
func runReadCheck(t *testing.T, tc readCheck) {
	t.Helper()

	fx := newOpenFixture(t)
	createOpenProfile(t, fx, "c", importDoc())
	tc.setup(t, fx)

	subject := tc.subject
	if subject == "" {
		subject = "admin"
	}

	before, err := fx.m.Get(t.Context(), fx.ns, profile.RefByName(profile.Name(tc.target)))
	if err != nil {
		t.Fatalf("get %q: %v", tc.target, err)
	}

	_, err = saveAs(t, fx, subject, tc.target, tc.doc)
	if !errors.Is(err, tc.want) {
		t.Fatalf("save error = %v, want %v", err, tc.want)
	}

	for _, n := range tc.names {
		if !strings.Contains(err.Error(), n) {
			t.Errorf("save error = %q, want it to name %q", err, n)
		}
	}

	after, err := fx.m.Get(t.Context(), fx.ns, profile.RefByID(before.ID))
	if err != nil || after.Latest != before.Latest {
		t.Errorf("a refused save stored a revision: %+v, %v", after, err)
	}

	e := lastEntry(t, fx)
	if e.Outcome != tc.outcome || e.ObjectID != string(before.ID) {
		t.Errorf("audit entry = %s on %s, want %s on %s", e.Outcome, e.ObjectID, tc.outcome, before.ID)
	}
}

// chain creates the profiles of names in reverse order: the first name
// imports the second, and so on. The last name imports nothing.
func chain(t *testing.T, fx openFixture, names ...string) {
	t.Helper()

	var imports []string

	for _, name := range slices.Backward(names) {
		createOpenProfile(t, fx, name, importDoc(imports...))
		imports = []string{name}
	}
}

// deepChain answers deep-1 to deep-<n>. With chain, deep-1 imports deep-2,
// and so on, so a profile that imports deep-1 is n levels above deep-<n>.
func deepChain(n int) []string {
	out := make([]string, 0, n)

	for i := 1; i <= n; i++ {
		out = append(out, fmt.Sprintf("deep-%d", i))
	}

	return out
}

// deepSetup makes deep-1 to deep-<n> and the profile top with no import.
func deepSetup(n int) func(t *testing.T, fx openFixture) {
	return func(t *testing.T, fx openFixture) {
		t.Helper()
		chain(t, fx, deepChain(n)...)
		createOpenProfile(t, fx, "top", importDoc())
	}
}

// TestSaveReadChecksAccepted shows the reads that a save accepts and the
// reads that the revision keeps.
func TestSaveReadChecksAccepted(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	createOpenProfile(t, fx, "shared/tags", importDoc())
	createOpenProfile(t, fx, "network/prod", importDoc())
	createOpenProfile(t, fx, "host", importDoc())

	sharedID, networkID := mustID(t, fx, "shared/tags"), mustID(t, fx, "network/prod")

	for _, doc := range []string{
		importDoc("shared/tags"),
		importDoc("shared/tags@latest"),
		importDoc("shared/tags@1"),
		"schemaVersion: 1\nimports:\n  - profile: shared/tags\n    at: latest\nvalues:\n  x: 1\n",
		"schemaVersion: 1\nimports: [shared/tags]\nvalues:\n  x: '${ profiles[\"network/prod\"].values.x }'\n",
	} {
		r, err := saveAs(t, fx, "admin", "host", doc)
		if err != nil {
			t.Fatalf("save %q: %v", doc, err)
		}

		if !slices.Contains(r.Reads, sharedID) {
			t.Errorf("reads of %q = %v, want %s", doc, r.Reads, sharedID)
		}
	}

	last, err := fx.m.Revision(t.Context(), fx.ns, mustID(t, fx, "host"), profile.At{Number: 0, Tag: ""})
	if err != nil || !slices.Equal(last.Reads, sortedPair(sharedID, networkID)) {
		t.Errorf("stored reads = %v, %v", last.Reads, err)
	}

	// A depth of 16 levels is allowed.
	deepSetup(16)(t, fx)

	if _, err := saveAs(t, fx, "admin", "top", importDoc("deep-1")); err != nil {
		t.Errorf("save at depth 16: %v", err)
	}
}

// TestSaveKeptImportNeedsNoOpen shows that a save that keeps an import needs
// no profile:open on the imported profile: only a new read does.
func TestSaveKeptImportNeedsNoOpen(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	chain(t, fx, "a", "b")
	fx.grants["writer"] = []identity.Action{read, write}

	if _, err := saveAs(t, fx, "writer", "a", "schemaVersion: 1\nimports: [b]\nvalues:\n  x: 2\n"); err != nil {
		t.Fatalf("save that keeps the import: %v", err)
	}
}

// TestSaveNewImportChecksTheImportedProfile shows that the profile:open
// check of a new import is on the object of the imported profile: a grant on
// that profile allows the import, and a grant on another profile does not.
// The writer may open a in both cases.
func TestSaveNewImportChecksTheImportedProfile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		openOn string
		want   error
	}{
		{name: "open on the imported profile", openOn: "b", want: nil},
		{name: "open on another profile", openOn: "c", want: identity.ErrDenied},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fx := newOpenFixture(t)
			chain(t, fx, "a")
			chain(t, fx, "b")
			chain(t, fx, "c")
			fx.grants["writer"] = []identity.Action{read, write}

			obj, err := profile.ObjectOf(fx.ns, mustID(t, fx, tc.openOn))
			if err != nil {
				t.Fatalf("ObjectOf: %v", err)
			}

			fx.grants["writer "+obj.String()] = []identity.Action{open}

			// The new import is a routing change of a, which needs
			// profile:open on a too.
			self, err := profile.ObjectOf(fx.ns, mustID(t, fx, "a"))
			if err != nil {
				t.Fatalf("ObjectOf: %v", err)
			}

			fx.grants["writer "+self.String()] = []identity.Action{open}

			_, err = saveAs(t, fx, "writer", "a", importDoc("b"))
			if !errors.Is(err, tc.want) {
				t.Fatalf("save with a new import of b: got %v, want %v", err, tc.want)
			}
		})
	}
}

// brokenOpenAuthz grants like grantsFunc, and fails each profile:open check
// with an error that is not a denial.
type brokenOpenAuthz struct{ grants grantsFunc }

var errAuthorizerDown = errors.New("authorizer down")

func (b brokenOpenAuthz) Authorize(
	ctx context.Context, p identity.Principal, act identity.Action, o identity.Object,
) error {
	if act == open {
		return errAuthorizerDown
	}

	return b.grants.Authorize(ctx, p, act, o)
}

func (b brokenOpenAuthz) ListObjects(
	ctx context.Context, p identity.Principal, act identity.Action,
) (identity.Scope, error) {
	return b.grants.ListObjects(ctx, p, act)
}

// TestSaveNewImportFailsClosedWhenTheCheckFails shows that an error of the
// profile:open check of a new read refuses the save, stores no revision and
// writes an audit entry with the outcome failure.
func TestSaveNewImportFailsClosedWhenTheCheckFails(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	chain(t, fx, "a")
	chain(t, fx, "b")

	fx.svc = rebuildOpenService(t, fx, func(cfg *profile.Config) {
		cfg.Authorizer = brokenOpenAuthz{grants: grantsFunc(fx.grants)}
	})

	// A new read of b in a document with no routing change of its own: the
	// read check is the first profile:open check of the save.
	_, err := saveAs(t, fx, "admin", "a", "schemaVersion: 1\nvalues:\n  x: '${ profiles[\"b\"].values.x }'\n")
	if !errors.Is(err, errAuthorizerDown) {
		t.Fatalf("save with a new read: got %v, want %v", err, errAuthorizerDown)
	}

	p, err := fx.m.Get(t.Context(), fx.ns, profile.RefByName("a"))
	if err != nil {
		t.Fatalf("get a: %v", err)
	}

	if p.Latest != 1 {
		t.Errorf("latest revision of a: got %d, want 1", p.Latest)
	}

	if e := lastEntry(t, fx); e.Outcome != audit.OutcomeFailure {
		t.Errorf("outcome of the last entry: got %q, want %q", e.Outcome, audit.OutcomeFailure)
	}
}

// TestSaveKeptNameOfANewProfileNeedsOpen shows that the check compares the
// IDs of the reads and not their names: a profile that is deleted and made
// again with the same name is a new read, so a save that keeps the name needs
// profile:open on the new profile.
func TestSaveKeptNameOfANewProfileNeedsOpen(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	chain(t, fx, "a", "b")

	// The service and the store refuse the delete of a profile that a live
	// profile reads. A restored backup can still hold that state, so the
	// test marks b deleted in the memory store.
	oldB := mustID(t, fx, "b")

	fx.m.mu.Lock()
	stored, ok := fx.m.profiles[oldB]

	if ok {
		stored.deleted = true
	}

	fx.m.mu.Unlock()

	if !ok {
		t.Fatalf("profile b %s is not in the memory store", oldB)
	}

	createOpenProfile(t, fx, "b", "schemaVersion: 1\nvalues:\n  x: 1\n")
	fx.grants["writer"] = []identity.Action{read, write}

	_, err := saveAs(t, fx, "writer", "a", "schemaVersion: 1\nimports: [b]\nvalues:\n  x: 2\n")
	if !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("save that keeps the name of a new profile: got %v, want %v", err, identity.ErrDenied)
	}
}

func mustID(t *testing.T, fx openFixture, name string) profile.ID {
	t.Helper()

	p, err := fx.m.Get(t.Context(), fx.ns, profile.RefByName(profile.Name(name)))
	if err != nil {
		t.Fatalf("get %q: %v", name, err)
	}

	return p.ID
}

func sortedPair(a, b profile.ID) []profile.ID {
	if a < b {
		return []profile.ID{a, b}
	}

	return []profile.ID{b, a}
}
