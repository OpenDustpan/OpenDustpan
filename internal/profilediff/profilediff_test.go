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

// grants authorizes each subject for its actions.
type grants map[string][]identity.Action

func (g grants) Authorize(_ context.Context, p identity.Principal, a identity.Action, o identity.Object) error {
	if slices.Contains(g[p.Subject], a) {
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

	svc, err := profile.NewService(profile.Config{
		Store: store.Profiles(), Namespaces: store, Sealer: sealer, Audit: store,
		Authorizer: grants{
			"admin":  {identity.ActionProfileRead, identity.ActionProfileWrite, identity.ActionProfileOpen},
			"reader": {identity.ActionProfileRead},
		},
		Sessions: store.ProfileSessions(), Evaluator: eval, Notifier: nil, Now: nil, Logger: nil,
	})
	if err != nil {
		t.Fatalf("profile service: %v", err)
	}

	diffs, err := profilediff.New(svc, sealer)
	if err != nil {
		t.Fatalf("diff service: %v", err)
	}

	return fixture{store: store, svc: svc, diffs: diffs}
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
// texts differ.
func TestDiffSecretChanges(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.createWith(t, "acme", "app", docWith("eu", "p1"), docWithKey("us", "p2"), docWith("us", "p2"))
	f.createWith(t, "acme", "copy", docWith("eu", "p1"))

	tests := []struct {
		name     string
		from, to profilediff.Side
		want     string
	}{
		{"a changed value and a new path", side("app", 1), side("app", 2), "api.key=added db.password=changed"},
		{"a removed path", side("app", 2), side("app", 3), "api.key=removed db.password=unchanged"},
		{"the same value in two profiles", side("app", 1), side("copy", 0), "db.password=unchanged"},
	}

	for _, tc := range tests {
		got, err := f.diffs.Diff(t.Context(), actor("reader"), profilediff.Request{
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

		if strings.Contains(got.Text, "p1") || strings.Contains(got.Text, "p2") {
			t.Errorf("%s: the text holds a plain secret: %s", tc.name, got.Text)
		}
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
