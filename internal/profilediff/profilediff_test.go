package profilediff_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/expr"
	"opendustpan.org/opendustpan/internal/profilediff"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/secret"
)

// grants authorizes each subject for its actions. The key of a grant on
// every object is the subject. The key of a grant on one object is the
// subject, a space and the wire form of the object.
type grants map[string][]identity.Action

// errAuthorizerDown is the error of the authorizer for the subject "broken":
// an error that is not a denial.
var errAuthorizerDown = errors.New("the authorizer is not available")

func (g grants) Authorize(_ context.Context, p identity.Principal, a identity.Action, o identity.Object) error {
	if p.Subject == "broken" && a == identity.ActionProfileOpen {
		return errAuthorizerDown
	}

	if slices.Contains(g[p.Subject], a) || slices.Contains(g[p.Subject+" "+o.String()], a) {
		return nil
	}

	return fmt.Errorf("%w: %s may not %s on %s", identity.ErrDenied, p.Subject, a, o)
}

func (grants) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{Namespaces: nil, Collections: nil, Units: nil, Principals: nil}, nil
}

// fixture is a profile service on a SQLite store with real sealing, and the
// diff service on it.
type fixture struct {
	store *sqlite.Store
	svc   *profile.Service
	diffs *profilediff.Service
	// grants is the map of the authorizer: a test adds a grant to it before
	// it calls the services.
	grants grants
}

func newFixture(t *testing.T) fixture {
	t.Helper()

	store, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := store.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	namespaces, err := namespace.NewService(namespace.Config{Store: store, Now: nil, Installation: "test-region"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	for _, ns := range []namespace.Name{"acme", "globex"} {
		if _, err = namespaces.Create(t.Context(), ns); err != nil {
			t.Fatalf("create namespace %s: %v", ns, err)
		}
	}

	wrapper, err := secret.NewBuiltinWrapper([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("wrapper: %v", err)
	}

	sealer, err := secret.NewService(secret.Config{
		Keys: store, Wrapper: wrapper, Namespaces: namespaces, Now: nil, MaxBatchBytes: 0,
	})
	if err != nil {
		t.Fatalf("secret service: %v", err)
	}

	eval, err := expr.NewWithTimeout(expr.NewLimiter(), time.Minute)
	if err != nil {
		t.Fatalf("expr evaluator: %v", err)
	}

	g := grants{
		"admin":  {identity.ActionProfileRead, identity.ActionProfileWrite, identity.ActionProfileOpen},
		"reader": {identity.ActionProfileRead},
		"writer": {identity.ActionProfileRead, identity.ActionProfileWrite},
		"broken": {identity.ActionProfileRead},
	}

	svc, err := profile.NewService(profile.Config{
		Store: store.Profiles(), Namespaces: store, Sealer: sealer, Audit: store,
		Authorizer: g,
		Sessions:   store.ProfileSessions(), Evaluator: eval, Notifier: nil, Now: nil, Retention: 0, Logger: nil,
	})
	if err != nil {
		t.Fatalf("profile service: %v", err)
	}

	diffs, err := profilediff.New(svc, sealer)
	if err != nil {
		t.Fatalf("diff service: %v", err)
	}

	return fixture{store: store, svc: svc, diffs: diffs, grants: g}
}

func actor(subject string) *profile.Actor {
	return &profile.Actor{
		Principal: identity.Principal{
			Subject: subject, DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
			TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
		},
		By: audit.Entry{
			At: time.Time{}, Namespace: "", Subject: "", IDPSubject: "", TokenID: "", Action: "", Object: "",
			Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "",
			Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "",
			ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, Reason: "", PrincipalKind: "",
			JobID: "", Origin: nil,
		},
	}
}

// docWith is a document with a region and a db.password secret of value
// pass.
func docWith(region, pass string) string {
	return "schemaVersion: 1\nvalues:\n  region: " + region + "\n  db:\n    password: { $secret: " + pass + " }\n"
}

// docWithKey is docWith with an api.key secret too.
func docWithKey(region, pass string) string {
	return docWith(region, pass) + "  api:\n    key: { $secret: k1 }\n"
}

func target(ns namespace.Name, name string) profile.Target {
	return profile.Target{Namespace: ns, Ref: profile.RefByName(profile.Name(name))}
}

// createWith creates the profile name in ns with the document first, and one
// more revision for each document of more. A document sets each secret again with $secret, so a value
// that stays the same has a new sealed text.
func (f fixture) createWith(t *testing.T, ns namespace.Name, name, first string, more ...string) {
	t.Helper()

	_, _, err := f.svc.Create(t.Context(), actor("admin"), ns, profile.NewProfile{
		Name: profile.Name(name), Document: []byte(first), Reason: "",
	})
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}

	for i, d := range more {
		_, _, err = f.svc.Save(t.Context(), actor("admin"), target(ns, name), profile.Change{
			Base: i + 1, Document: []byte(d), Reason: "",
		})
		if err != nil {
			t.Fatalf("save %s: %v", name, err)
		}
	}
}

func side(name string, rev int) profilediff.Side {
	return profilediff.Side{Target: target("acme", name), Revision: rev, Tag: ""}
}

func changes(r *profilediff.Result) string {
	parts := make([]string, 0, len(r.Secrets))
	for _, c := range r.Secrets {
		parts = append(parts, c.Path+"="+string(c.Change))
	}

	return strings.Join(parts, " ")
}

// TestDiffSecretChanges compares revisions with no reveal: each secret path
// answers its change and no value, also across two profiles whose sealed
// texts differ. A caller with profile:open on both sides gets changed or
// unchanged. A caller without it gets present for a path on both sides.
func TestDiffSecretChanges(t *testing.T) {
	t.Parallel()

	// The secrets hold a hyphen, which the base64 alphabet of a sealed text
	// does not have. A short value such as "p1" can occur in a random sealed
	// text by chance and fail the plain-text check below.
	const one, two = "plain-one", "plain-two"

	f := newFixture(t)
	f.createWith(t, "acme", "app", docWith("eu", one), docWithKey("us", two), docWith("us", two))
	f.createWith(t, "acme", "copy", docWith("eu", one))

	tests := []struct {
		name     string
		subject  string
		from, to profilediff.Side
		want     string
	}{
		{
			"a changed value and a new path",
			"admin",
			side("app", 1),
			side("app", 2),
			"api.key=added db.password=changed",
		},
		{"a removed path", "admin", side("app", 2), side("app", 3), "api.key=removed db.password=unchanged"},
		{"the same value in two profiles", "admin", side("app", 1), side("copy", 0), "db.password=unchanged"},
		{
			"a changed value, no profile:open",
			"reader",
			side("app", 1),
			side("app", 2),
			"api.key=added db.password=present",
		},
		{
			"a removed path, no profile:open",
			"reader",
			side("app", 2),
			side("app", 3),
			"api.key=removed db.password=present",
		},
		{"two profiles, no profile:open", "reader", side("app", 1), side("copy", 0), "db.password=present"},
	}

	for _, tc := range tests {
		got, err := f.diffs.Diff(t.Context(), actor(tc.subject), profilediff.Request{
			From: tc.from, To: tc.to, Reveal: false, Fresh: nil,
		})
		if err != nil {
			t.Fatalf("%s: Diff: %v", tc.name, err)
		}

		if changes(&got) != tc.want {
			t.Errorf("%s: changes = %q, want %q", tc.name, changes(&got), tc.want)
		}

		for _, c := range got.Secrets {
			if c.From != nil || c.To != nil {
				t.Errorf("%s: %s holds a value with no reveal", tc.name, c.Path)
			}
		}

		if strings.Contains(got.Text, one) || strings.Contains(got.Text, two) {
			t.Errorf("%s: the text holds a plain secret: %s", tc.name, got.Text)
		}
	}
}

// TestDiffGivesAWriterNoGuessTest is the attack of a caller who may write a
// profile but not open it: it saves a guess of a secret and compares the two
// revisions. A right guess and a wrong guess give the same answer.
func TestDiffGivesAWriterNoGuessTest(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.createWith(t, "acme", "app", docWith("eu", "p1"))

	answers := map[string]string{}

	for i, guess := range []string{"p1", "wrong"} {
		_, _, err := f.svc.Save(t.Context(), actor("writer"), target("acme", "app"), profile.Change{
			Base: i + 1, Document: []byte(docWith("eu", guess)), Reason: "",
		})
		if err != nil {
			t.Fatalf("save the guess %s: %v", guess, err)
		}

		got, err := f.diffs.Diff(t.Context(), actor("writer"), profilediff.Request{
			From: side("app", 1), To: side("app", i+2), Reveal: false, Fresh: nil,
		})
		if err != nil {
			t.Fatalf("Diff of the guess %s: %v", guess, err)
		}

		answers[guess] = changes(&got)
	}

	if answers["p1"] != "db.password=present" || answers["wrong"] != "db.password=present" {
		t.Errorf("answers = %v, want db.password=present for both guesses", answers)
	}
}

// TestDiffFailsClosedWhenTheOpenCheckFails proves that an error of the check
// of profile:open, which is not a denial, fails the diff and answers no
// comparison.
func TestDiffFailsClosedWhenTheOpenCheckFails(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.createWith(t, "acme", "app", docWith("eu", "p1"), docWith("us", "p1"))

	_, err := f.diffs.Diff(t.Context(), actor("broken"), profilediff.Request{
		From: side("app", 1), To: side("app", 2), Reveal: false, Fresh: nil,
	})
	if !errors.Is(err, errAuthorizerDown) {
		t.Errorf("Diff = %v, want the error of the authorizer", err)
	}
}

// TestDiffText answers the lines that changed.
func TestDiffText(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.createWith(t, "acme", "app", docWith("eu", "p1"), docWith("us", "p1"))

	got, err := f.diffs.Diff(t.Context(), actor("reader"), profilediff.Request{
		From: side("app", 1), To: side("app", 2), Reveal: false, Fresh: nil,
	})
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}

	if !strings.Contains(got.Text, "-  region: eu\n") || !strings.Contains(got.Text, "+  region: us\n") {
		t.Errorf("text = %q, want the region line removed and added", got.Text)
	}
}

// TestDiffRefusals is the hostile table of the diff service: each refusal
// answers no value.
func TestDiffRefusals(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.createWith(t, "acme", "app", docWith("eu", "p1"), docWith("us", "p2"))
	f.createWith(t, "globex", "app", docWith("eu", "p1"))

	tests := []struct {
		name    string
		subject string
		req     profilediff.Request
		want    error
	}{
		{"two namespaces", "admin", profilediff.Request{
			From: side("app", 1), To: profilediff.Side{Target: target("globex", "app"), Revision: 0, Tag: ""},
			Reveal: false, Fresh: nil,
		}, profile.ErrInvalid},
		{"a caller with no profile:read", "nobody", profilediff.Request{
			From: side("app", 1), To: side("app", 2), Reveal: false, Fresh: nil,
		}, identity.ErrDenied},
		{"a reveal with no profile:open", "reader", profilediff.Request{
			From: side("app", 1), To: side("app", 2), Reveal: true, Fresh: func() error { return nil },
		}, identity.ErrDenied},
		{"a reveal with no fresh check", "admin", profilediff.Request{
			From: side("app", 1), To: side("app", 2), Reveal: true, Fresh: nil,
		}, profile.ErrFreshRequired},
		{"a revision that does not exist", "reader", profilediff.Request{
			From: side("app", 9), To: side("app", 2), Reveal: false, Fresh: nil,
		}, profile.ErrNotFound},
	}

	for _, tc := range tests {
		got, err := f.diffs.Diff(t.Context(), actor(tc.subject), tc.req)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: Diff error = %v, want %v", tc.name, err, tc.want)
		}

		if len(got.Secrets) != 0 || got.Text != "" {
			t.Errorf("%s: a refused diff answered %+v", tc.name, got)
		}
	}

	l, err := f.store.List(t.Context(), "acme", audit.Page{Size: 50, Before: 0})
	if err != nil {
		t.Fatalf("audit List: %v", err)
	}

	denied := 0

	for i := range l.Entries {
		if l.Entries[i].Kind == audit.KindReveal && l.Entries[i].Outcome == audit.OutcomeDenied {
			denied++
		}
	}

	if denied == 0 {
		t.Error("the refused reveal wrote no denied audit entry")
	}
}

// TestDiffReveal answers the values of each side with profile:open and a
// fresh check.
func TestDiffReveal(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.createWith(t, "acme", "app", docWith("eu", "p1"), docWith("us", "p2"))

	got, err := f.diffs.Diff(t.Context(), actor("admin"), profilediff.Request{
		From: side("app", 1), To: side("app", 2), Reveal: true, Fresh: func() error { return nil },
	})
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}

	if len(got.Secrets) != 1 || got.Secrets[0].Change != profilediff.Changed || got.Secrets[0].From == nil ||
		*got.Secrets[0].From != "p1" || got.Secrets[0].To == nil || *got.Secrets[0].To != "p2" {
		t.Errorf("secrets = %+v, want db.password changed from p1 to p2", got.Secrets)
	}
}

func TestNewRefusesMissingDependencies(t *testing.T) {
	t.Parallel()

	if _, err := profilediff.New(nil, nil); !errors.Is(err, profilediff.ErrMissingDependency) {
		t.Errorf("New(nil, nil) = %v, want ErrMissingDependency", err)
	}
}

// TestDiffComparesOnlyWithOpenOnBothSides gives the caller profile:read on
// every profile and profile:open on app only. A diff of app with itself
// compares the secrets. A diff of app with copy, in each order, answers
// present: the open check of each side stays, so a grant on one side gives
// no comparison with the other.
func TestDiffComparesOnlyWithOpenOnBothSides(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.createWith(t, "acme", "app", docWith("eu", "p1"), docWith("us", "p1"))
	f.createWith(t, "acme", "copy", docWith("eu", "p1"))

	app, err := f.store.Profiles().Get(t.Context(), "acme", profile.RefByName("app"))
	if err != nil {
		t.Fatalf("get app: %v", err)
	}

	obj, err := profile.ObjectOf("acme", app.ID)
	if err != nil {
		t.Fatalf("ObjectOf: %v", err)
	}

	f.grants["half"] = []identity.Action{identity.ActionProfileRead}
	f.grants["half "+obj.String()] = []identity.Action{identity.ActionProfileOpen}

	tests := []struct {
		name     string
		from, to profilediff.Side
		want     string
	}{
		{name: "app with itself", from: side("app", 1), to: side("app", 2), want: "db.password=unchanged"},
		{name: "app with copy", from: side("app", 1), to: side("copy", 1), want: "db.password=present"},
		{name: "copy with app", from: side("copy", 1), to: side("app", 1), want: "db.password=present"},
	}

	for _, tc := range tests {
		got, err := f.diffs.Diff(t.Context(), actor("half"), profilediff.Request{
			From: tc.from, To: tc.to, Reveal: false, Fresh: nil,
		})
		if err != nil {
			t.Fatalf("%s: Diff: %v", tc.name, err)
		}

		if c := changes(&got); c != tc.want {
			t.Errorf("%s: changes = %q, want %q", tc.name, c, tc.want)
		}
	}
}
